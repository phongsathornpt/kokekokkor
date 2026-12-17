package middleware

// request.go holds the protocol-agnostic request helpers the middleware needs:
// correlation-ID sanitising and bearer-token parsing. They live here rather
// than in a separate pkg/utils package because middleware is the only consumer;
// a single-consumer package is indirection, not reuse.
import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"
)

// maxRequestIDLength caps how much of a client-supplied correlation ID is
// echoed into responses and structured logs.
const maxRequestIDLength = 128

// SanitizeRequestID returns the client-supplied correlation ID when it is a
// sane token, and a freshly generated one otherwise. Only hex characters are
// accepted: a client value is echoed into the response and into slog, so
// arbitrary printable text (spaces, quotes, control characters) has no reason
// to travel any further.
func SanitizeRequestID(header string) string {
	header = strings.TrimSpace(header)
	if header != "" && len(header) <= maxRequestIDLength && isHexToken(header) {
		return header
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(raw[:])
}

func isHexToken(value string) bool {
	for index := 0; index < len(value); index++ {
		switch c := value[index]; {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// BearerToken extracts the credentials from an "Authorization: Bearer <token>"
// header. RFC 7235 allows optional whitespace between the scheme and the
// credentials, so a run of spaces after "Bearer" is trimmed rather than being
// treated as part of the token.
func BearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}
	return token, true
}

// APIKeyEqual compares a presented key against the configured one in constant
// time, and rejects empty or length-mismatched candidates up front. Comparing
// lengths first is not a leak: the expected length is fixed by configuration,
// and it prevents ConstantTimeCompare from returning early on unequal slices.
func APIKeyEqual(got, expected string) bool {
	if got == "" || len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}
