package utils

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

func RequestID(header string) string {
	header = strings.TrimSpace(header)
	if header != "" && len(header) <= 128 {
		return header
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return header
	}
	return hex.EncodeToString(raw[:])
}

func BearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}
