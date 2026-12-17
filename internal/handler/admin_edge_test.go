package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testAdminPassword = "correct-horse-battery"

func newEdgeTestAuth() *SessionAuth {
	return NewSessionAuth(testAdminPassword, time.Hour, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
}

// loginThroughSubject drives the real login path so the returned cookie is one
// SessionAuth actually issued.
func loginThroughSubject(t *testing.T, auth *SessionAuth) *http.Cookie {
	t.Helper()
	form := url.Values{"password": {testAdminPassword}}
	request := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = "203.0.113.9:4000"
	recorder := httptest.NewRecorder()
	auth.ServeHTTP(recorder, request)
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == adminSessionCookie {
			return cookie
		}
	}
	t.Fatalf("login did not issue a session cookie (status %d)", recorder.Code)
	return nil
}

func TestAdminLoginRejectsOtherMethodsWithAllow(t *testing.T) {
	auth := newEdgeTestAuth()
	recorder := httptest.NewRecorder()
	auth.ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/admin/login", nil))

	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
	}
	// RFC 9110 §15.5.10 requires Allow on a 405.
	if got := recorder.Header().Get("Allow"); got != "GET, HEAD, POST" {
		t.Fatalf("Allow = %q, want %q", got, "GET, HEAD, POST")
	}
}

func TestAdminLogoutRejectsOtherMethodsWithAllow(t *testing.T) {
	auth := newEdgeTestAuth()
	cookie := loginThroughSubject(t, auth)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/admin/logout", nil)
	request.AddCookie(cookie)
	auth.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
	}
	if got := recorder.Header().Get("Allow"); got != "POST" {
		t.Fatalf("Allow = %q, want POST", got)
	}
}

func TestWriteErrorNestsMessage(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeError(recorder, http.StatusBadRequest, "unknown OAuth provider")

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if envelope.Error.Message != "unknown OAuth provider" {
		t.Fatalf("message = %q", envelope.Error.Message)
	}
}

func TestMutationOKAndCreatedEncoding(t *testing.T) {
	mutationRecorder := httptest.NewRecorder()
	mutationOK(mutationRecorder)
	if mutationRecorder.Code != http.StatusNoContent {
		t.Fatalf("mutationOK status = %d, want 204", mutationRecorder.Code)
	}
	if got := mutationRecorder.Header().Get("HX-Refresh"); got != "true" {
		t.Fatalf("HX-Refresh = %q, want true", got)
	}

	htmxRecorder := httptest.NewRecorder()
	htmxRequest := httptest.NewRequest(http.MethodPost, "/admin/providers", nil)
	htmxRequest.Header.Set("HX-Request", "true")
	created(htmxRecorder, htmxRequest, "/admin#providers")
	if htmxRecorder.Code != http.StatusNoContent {
		t.Fatalf("htmx create status = %d, want 204", htmxRecorder.Code)
	}
	if got := htmxRecorder.Header().Get("Location"); got != "" {
		t.Fatalf("htmx create set Location = %q", got)
	}

	plainRecorder := httptest.NewRecorder()
	created(plainRecorder, httptest.NewRequest(http.MethodPost, "/admin/providers", nil), "/admin#providers")
	if plainRecorder.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201", plainRecorder.Code)
	}
	if got := plainRecorder.Header().Get("Location"); got != "/admin#providers" {
		t.Fatalf("Location = %q", got)
	}
}
