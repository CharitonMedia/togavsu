package identity

import (
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// CheckCredential refuses a short or weak password or backup passphrase.
// The 12-character minimum stays the established rule; this adds a warning-quality
// floor so a repeated character, a common guess, or the account email is not accepted.
func CheckCredential(secret, email string) error {
	if len([]rune(secret)) < minPassword() {
		return domain.Invalid("password", "the password needs at least 12 characters")
	}
	if weakCredential(secret, email) {
		return domain.Invalid("password", "that password is too weak; choose at least 12 characters that are not a common guess, a repeated character, or your email")
	}
	return nil
}

func weakCredential(secret, email string) bool {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	if repeatedCredential(lower) || commonCredential(lower) {
		return true
	}
	email = normalizeEmail(email)
	if email == "" {
		return false
	}
	return lower == email || strings.Contains(lower, email)
}

func repeatedCredential(secret string) bool {
	if secret == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(secret)
	if first == utf8.RuneError {
		return true
	}
	for _, r := range secret {
		if r != first {
			return false
		}
	}
	return true
}

func commonCredential(secret string) bool {
	switch secret {
	case "password1234", "password12345", "123456789012", "qwertyuiopas", "letmein12345", "abcdefghijkl", "111111111111", "000000000000":
		return true
	}
	return false
}
