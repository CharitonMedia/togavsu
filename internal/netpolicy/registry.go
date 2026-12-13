package netpolicy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Resolver is implemented by net.Resolver; tests supply deterministic DNS answers.
type Resolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

var registryDNS = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]*[a-zA-Z0-9])?)*\.?$`)
var imageReference = regexp.MustCompile(`^[a-zA-Z0-9\[][a-zA-Z0-9.\[\]_:/-]*$`)

func registryAuthority(authority string) (string, error) {
	u, err := url.Parse("https://" + authority)
	if err != nil || u.Host != authority || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(authority, " /\\\t\r\n") {
		return "", errors.New("invalid registry host")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || (net.ParseIP(host) == nil && !registryDNS.MatchString(host)) {
		return "", errors.New("invalid registry host")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= int(0) || n > domain.ModuleNetworkMaxPort {
			return "", errors.New("invalid registry port")
		}
	}
	return host, nil
}

// ValidateInsecureRegistries accepts exact host[:port] entries only. This escape
// hatch is for isolated development and tests, never for a public marketplace.
func ValidateInsecureRegistries(allowed []string) error {
	for _, entry := range allowed {
		if _, err := registryAuthority(entry); err != nil {
			return fmt.Errorf("allowed_insecure_registries: %w", err)
		}
	}
	return nil
}

// ValidateRegistry requires an explicit registry and rejects the entire DNS
// answer if even one address could reach a private or special-use destination.
func ValidateRegistry(ctx context.Context, image string, allowed []string, resolver Resolver) error {
	authority, repo, ok := strings.Cut(image, "/")
	if !ok || repo == "" || !imageReference.MatchString(image) || strings.ContainsAny(image, " @\\\t\r\n") {
		return errors.New("image must name a registry host and repository")
	}
	host, err := registryAuthority(authority)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(allowed, func(entry string) bool { return strings.EqualFold(entry, authority) }) {
		return nil
	}
	if !strings.Contains(host, ".") || host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host) != nil {
		return errors.New("image registry must be a public DNS host, not a single-label name, localhost or IP literal")
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addresses, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("resolve image registry %s: %w", host, err)
	}
	if len(addresses) == 0 {
		return errors.New("image registry has no addresses")
	}
	for _, addr := range addresses {
		if !PublicIP(addr.IP) {
			return fmt.Errorf("image registry %s resolves to a non-public address", host)
		}
	}
	return nil
}
