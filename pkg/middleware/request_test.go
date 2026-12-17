package middleware_test

import (
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

func TestRequestIDKeepsHexTokens(t *testing.T) {
	for _, value := range []string{"abc123", "DEADBEEF", "0123456789abcdef"} {
		if got := middleware.SanitizeRequestID(value); got != value {
			t.Errorf("RequestID(%q) = %q, want the supplied token", value, got)
		}
	}
}

func TestRequestIDReplacesUnsafeTokens(t *testing.T) {
	unsafe := []string{
		"abc def",
		"id; drop table",
		"abc\"def",
		"равно",
		strings.Repeat("a", 129),
	}
	for _, value := range unsafe {
		got := middleware.SanitizeRequestID(value)
		if got == value {
			t.Errorf("RequestID(%q) echoed the unsafe token", value)
			continue
		}
		if got == "" {
			t.Errorf("RequestID(%q) returned an empty ID", value)
			continue
		}
		if len(got) != 24 {
			t.Errorf("RequestID(%q) = %q, want 24 hex characters", value, got)
		}
	}
}

func TestRequestIDGeneratesForEmptyHeader(t *testing.T) {
	first := middleware.SanitizeRequestID("")
	if len(first) != 24 {
		t.Fatalf("RequestID(%q) = %q, want 24 hex characters", "", first)
	}
	second := middleware.SanitizeRequestID("")
	if first == second {
		t.Fatalf("two generated IDs collided: %q", first)
	}
}

func TestBearerToken(t *testing.T) {
	cases := []struct {
		header string
		token  string
		ok     bool
	}{
		{"Bearer secret", "secret", true},
		{"bearer secret", "secret", true},
		{"  Bearer   secret  ", "secret", true},
		{"Bearer", "", false},
		{"Bearer ", "", false},
		{"Basic secret", "", false},
		{"", "", false},
	}
	for _, testCase := range cases {
		token, ok := middleware.BearerToken(testCase.header)
		if token != testCase.token || ok != testCase.ok {
			t.Errorf("BearerToken(%q) = (%q,%v), want (%q,%v)", testCase.header, token, ok, testCase.token, testCase.ok)
		}
	}
}

func TestAPIKeyEqual(t *testing.T) {
	cases := []struct {
		name     string
		got      string
		expected string
		want     bool
	}{
		{"match", "secret", "secret", true},
		{"mismatch", "secreu", "secret", false},
		{"shorter presentation", "sec", "secret", false},
		{"empty presentation", "", "secret", false},
		{"both empty", "", "", false},
		{"case sensitive", "SECRET", "secret", false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := middleware.APIKeyEqual(testCase.got, testCase.expected); got != testCase.want {
				t.Fatalf("APIKeyEqual(%q,%q) = %v, want %v", testCase.got, testCase.expected, got, testCase.want)
			}
		})
	}
}
