package google

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Google's fixed values for the service account sign-in. These are set by Google, not the firm.
const (
	// CalendarScope is the scope every calendar call signs in with.
	CalendarScope = "https://www.googleapis.com/auth/calendar"
	// ReportsScope is optional. On a Google Workspace connection with domain-wide
	// delegation, it lets Togavsu read the calendar audit log through the Admin SDK
	// Reports API to name who made a change in Google (PRD 6.5, CAL-05). Togavsu asks for
	// it only in its own sign-in for that lookup, so calendar sync works without it.
	ReportsScope = "https://www.googleapis.com/auth/admin.reports.audit.readonly"
	// TokenURL is Google's OAuth token endpoint and the JWT audience.
	TokenURL = "https://oauth2.googleapis.com/token"
	// BaseURL is the Calendar API v3 root.
	BaseURL = "https://www.googleapis.com/calendar/v3"
	// ReportsURL is the Admin SDK Reports API v1 root.
	ReportsURL = "https://admin.googleapis.com/admin/reports/v1"
	// jwtBearerGrant is the RFC 7523 grant type Google takes for service accounts.
	jwtBearerGrant = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	// assertionSeconds is the longest assertion Google accepts: one hour.
	assertionSeconds = 60 * 60
)

// serviceAccount is the parsed key. The private key never leaves this struct.
type serviceAccount struct {
	email, keyID, clientID, projectID string
	key                               *rsa.PrivateKey
}

// keyFile is the JSON Google Cloud downloads for a service account key.
type keyFile struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	ClientID     string `json:"client_id"`
}

// parseKey reads a service account key file. Errors never quote the file.
func parseKey(raw []byte) (*serviceAccount, error) {
	bad := &Error{Op: "key", Kind: KindKey}
	var kf keyFile
	if err := json.Unmarshal(raw, &kf); err != nil {
		return nil, bad
	}
	if kf.Type != "service_account" || kf.ClientEmail == "" || kf.PrivateKey == "" {
		return nil, bad
	}
	block, _ := pem.Decode([]byte(kf.PrivateKey))
	if block == nil {
		return nil, bad
	}
	var rsaKey *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, bad
		}
		rsaKey = rk
	} else if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		rsaKey = k
	} else {
		return nil, bad
	}
	return &serviceAccount{email: kf.ClientEmail, keyID: kf.PrivateKeyID, clientID: kf.ClientID, projectID: kf.ProjectID, key: rsaKey}, nil
}

// assertion signs the RS256 JWT for one token request. sub is the delegated user, or "".
func (sa *serviceAccount) assertion(now time.Time, sub, scope string) (string, error) {
	header := map[string]string{"alg": "RS256", "typ": "JWT"}
	if sa.keyID != "" {
		header["kid"] = sa.keyID
	}
	iat := now.Unix()
	claims := map[string]any{
		"iss":   sa.email,
		"scope": scope,
		"aud":   TokenURL,
		"iat":   iat,
		"exp":   iat + assertionSeconds,
	}
	if sub != "" {
		claims["sub"] = sub
	}
	h, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	c, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(h) + "." + enc.EncodeToString(c)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(nil, sa.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// token is one cached access token.
type token struct {
	value   string
	expires time.Time
}

// tokenCache holds one access token per subject ("" is the service account itself) and
// scope. Clients made with As share it, so delegation to many users signs in once per user.
type tokenCache struct {
	mu       sync.Mutex
	tokens   map[string]token
	inflight map[string]chan struct{} // a sign-in under way, by subject and scope
}

// cacheKey is the token cache's key for this client's subject and scope.
func (c *Client) cacheKey() string { return c.subject + " " + c.scope }

// accessToken returns a cached token, or signs in for a new one. A token is used until the
// expiry Google gave; a 401 from the Calendar API drops it and signs in again once. Only one
// sign-in per subject runs at a time, the lock is not held during it, and a caller waiting
// on someone else's sign-in gives up when its own context ends.
func (c *Client) accessToken(ctx context.Context) (string, error) {
	tc, key := c.tokens, c.cacheKey()
	for {
		tc.mu.Lock()
		if t, ok := tc.tokens[key]; ok && c.now().Before(t.expires) {
			tc.mu.Unlock()
			return t.value, nil
		}
		if wait, ok := tc.inflight[key]; ok {
			tc.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return "", c.networkError("token", ctx.Err())
			}
		}
		done := make(chan struct{})
		tc.inflight[key] = done
		tc.mu.Unlock()

		t, err := c.fetchToken(ctx)

		tc.mu.Lock()
		delete(tc.inflight, key)
		if err == nil {
			tc.tokens[key] = t
		}
		close(done)
		tc.mu.Unlock()
		if err != nil {
			return "", err
		}
		return t.value, nil
	}
}

// dropToken forgets the cached token if it is still the one that failed.
func (c *Client) dropToken(value string) {
	c.tokens.mu.Lock()
	defer c.tokens.mu.Unlock()
	if t, ok := c.tokens.tokens[c.cacheKey()]; ok && t.value == value {
		delete(c.tokens.tokens, c.cacheKey())
	}
}

// tokenError is Google's OAuth error body: {"error":"invalid_grant","error_description":"..."}.
type tokenError struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

func (c *Client) fetchToken(ctx context.Context) (token, error) {
	now := c.now()
	jwt, err := c.sa.assertion(now, c.subject, c.scope)
	if err != nil {
		return token{}, &Error{Op: "token", Kind: KindKey, Account: c.sa.email}
	}
	form := url.Values{"grant_type": {jwtBearerGrant}, "assertion": {jwt}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return token{}, c.networkError("token", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return token{}, c.networkError("token", scrub(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var te tokenError
		_ = json.NewDecoder(resp.Body).Decode(&te)
		e := &Error{Op: "token", HTTPStatus: resp.StatusCode, Reason: te.Error, Message: te.Description, Subject: c.subject, Account: c.sa.email}
		switch {
		case te.Error == "unauthorized_client" && c.subject != "":
			e.Kind = KindDelegation
		case te.Error == "invalid_grant" && c.subject != "" && strings.Contains(strings.ToLower(te.Description), "email"):
			e.Kind = KindDelegation
		case te.Error == "invalid_grant", te.Error == "invalid_client", te.Error == "unauthorized_client", resp.StatusCode == http.StatusUnauthorized:
			e.Kind = KindAuth
		default:
			e.Kind = kindFor(resp.StatusCode, "")
		}
		return token{}, e
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil || tr.AccessToken == "" {
		return token{}, &Error{Op: "token", Kind: KindServer, HTTPStatus: resp.StatusCode, Subject: c.subject, Account: c.sa.email}
	}
	return token{value: tr.AccessToken, expires: time.Unix(now.Unix()+tr.ExpiresIn, int64(now.Nanosecond()))}, nil
}

// scrub drops the request URL from a transport error. The token request carries nothing
// secret in its URL, but this keeps a transport error from echoing anything about it.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
