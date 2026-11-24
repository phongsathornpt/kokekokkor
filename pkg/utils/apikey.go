package utils

import "crypto/subtle"

func APIKeyEqual(got, expected string) bool {
	if got == "" || len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}
