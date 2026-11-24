package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newThrottleTestAuth(now *time.Time) *SessionAuth {
	auth := NewSessionAuth("correct-horse", time.Hour, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	auth.now = func() time.Time { return *now }
	return auth
}

func loginRequest(remoteAddr, password string) *http.Request {
	form := url.Values{"password": {password}}
	request := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = remoteAddr
	return request
}

func TestLoginThrottleBlocksAfterLimit(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)
	const addr = "203.0.113.7:51234"

	for attempt := 1; attempt < adminLoginFailureLimit; attempt++ {
		recorder := httptest.NewRecorder()
		auth.login(recorder, loginRequest(addr, "wrong"))
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want %d", attempt, recorder.Code, http.StatusUnauthorized)
		}
		if got := recorder.Header().Get("Retry-After"); got != "" {
			t.Errorf("attempt %d set Retry-After = %q before the limit", attempt, got)
		}
	}

	recorder := httptest.NewRecorder()
	auth.login(recorder, loginRequest(addr, "wrong"))
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt %d status = %d, want %d", adminLoginFailureLimit, recorder.Code, http.StatusTooManyRequests)
	}
	retryAfter := recorder.Header().Get("Retry-After")
	if retryAfter == "" {
		t.Fatal("429 response is missing Retry-After")
	}
	seconds, err := strconv.Atoi(retryAfter)
	if err != nil || seconds <= 0 {
		t.Fatalf("Retry-After = %q, want a positive integer", retryAfter)
	}
	if seconds > int(adminLoginFailureWindow.Seconds()) {
		t.Errorf("Retry-After = %d, want at most the %s window", seconds, adminLoginFailureWindow)
	}
}

func TestLoginThrottleAlsoRejectsCorrectPasswordWhileBlocked(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)
	const addr = "203.0.113.7:51234"

	for i := 0; i < adminLoginFailureLimit; i++ {
		auth.login(httptest.NewRecorder(), loginRequest(addr, "wrong"))
	}
	recorder := httptest.NewRecorder()
	auth.login(recorder, loginRequest(addr, "correct-horse"))
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d; a blocked address must not get a session even with the right password", recorder.Code, http.StatusTooManyRequests)
	}
	if len(auth.sessions) != 0 {
		t.Errorf("sessions = %d, want 0", len(auth.sessions))
	}
}

func TestLoginThrottleWindowExpiry(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)
	const addr = "203.0.113.7:51234"

	for i := 0; i < adminLoginFailureLimit; i++ {
		auth.login(httptest.NewRecorder(), loginRequest(addr, "wrong"))
	}
	if recorder := httptest.NewRecorder(); func() int {
		auth.login(recorder, loginRequest(addr, "correct-horse"))
		return recorder.Code
	}() != http.StatusTooManyRequests {
		t.Fatal("expected the throttle to be active before the window elapses")
	}

	now = now.Add(adminLoginFailureWindow + time.Second)
	recorder := httptest.NewRecorder()
	auth.login(recorder, loginRequest(addr, "correct-horse"))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status after window = %d, want %d", recorder.Code, http.StatusSeeOther)
	}
	if len(auth.sessions) != 1 {
		t.Errorf("sessions = %d, want 1", len(auth.sessions))
	}
}

func TestLoginThrottleIsPerAddress(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)

	for i := 0; i < adminLoginFailureLimit; i++ {
		auth.login(httptest.NewRecorder(), loginRequest("203.0.113.7:51234", "wrong"))
	}
	recorder := httptest.NewRecorder()
	auth.login(recorder, loginRequest("198.51.100.9:40000", "correct-horse"))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status for an unrelated address = %d, want %d", recorder.Code, http.StatusSeeOther)
	}
}

func TestLoginSuccessResetsFailureCounter(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)
	const addr = "203.0.113.7:51234"

	for i := 0; i < adminLoginFailureLimit-1; i++ {
		auth.login(httptest.NewRecorder(), loginRequest(addr, "wrong"))
	}
	if recorder := httptest.NewRecorder(); func() int {
		auth.login(recorder, loginRequest(addr, "correct-horse"))
		return recorder.Code
	}() != http.StatusSeeOther {
		t.Fatal("expected the correct password below the limit to succeed")
	}
	// Counter reset means a fresh allowance rather than an immediate 429.
	for i := 0; i < adminLoginFailureLimit-1; i++ {
		recorder := httptest.NewRecorder()
		auth.login(recorder, loginRequest(addr, "wrong"))
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("post-reset attempt %d status = %d, want %d", i+1, recorder.Code, http.StatusUnauthorized)
		}
	}
}

func TestLoginFailureMapStaysBounded(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)

	for i := 0; i < maxAdminLoginFailures*2; i++ {
		auth.login(httptest.NewRecorder(), loginRequest("203.0.113."+strconv.Itoa(i%256)+":"+strconv.Itoa(1000+i), "wrong"))
	}
	auth.mu.Lock()
	size := len(auth.failures)
	auth.mu.Unlock()
	if size > maxAdminLoginFailures {
		t.Fatalf("failures map grew to %d entries, want at most %d", size, maxAdminLoginFailures)
	}
}

func TestClientAddressIgnoresForwardedFor(t *testing.T) {
	request := loginRequest("203.0.113.7:51234", "wrong")
	request.Header.Set("X-Forwarded-For", "198.51.100.9")
	if got := clientAddress(request); got != "203.0.113.7" {
		t.Errorf("clientAddress = %q, want the RemoteAddr host 203.0.113.7", got)
	}

	bare := httptest.NewRequest(http.MethodPost, "/admin/login", nil)
	bare.RemoteAddr = "192.0.2.5"
	if got := clientAddress(bare); got != "192.0.2.5" {
		t.Errorf("clientAddress = %q, want 192.0.2.5", got)
	}

	bare.RemoteAddr = ""
	if got := clientAddress(bare); got != "" {
		t.Errorf("clientAddress = %q, want empty", got)
	}
}

func TestLoginThrottlePreservesSecurityHeaders(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	auth := newThrottleTestAuth(&now)
	const addr = "203.0.113.7:51234"

	for i := 0; i < adminLoginFailureLimit; i++ {
		auth.login(httptest.NewRecorder(), loginRequest(addr, "wrong"))
	}
	recorder := httptest.NewRecorder()
	auth.ServeHTTP(recorder, loginRequest(addr, "wrong"))

	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusTooManyRequests)
	}
	for header, want := range map[string]string{
		"Content-Security-Policy": adminContentSecurityPolicy,
		"Referrer-Policy":         "no-referrer",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
	} {
		if got := recorder.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if recorder.Header().Get("Retry-After") == "" {
		t.Error("throttled response is missing Retry-After")
	}
}
