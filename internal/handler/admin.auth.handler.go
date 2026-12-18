package handler

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/web"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
	"github.com/phongsathornpt/kokekokkor/pkg/middleware"
)

const adminSessionCookie = "kokekokkor_admin_session"
const maxAdminFormBodyBytes = 1 << 20
const maxAdminSessions = 64
const adminContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"

type sessionContextKey struct{}
type sessionIDContextKey struct{}

type adminSession struct {
	CSRF      string
	ExpiresAt time.Time
}

// loginFailure tracks failed admin password attempts for one client address.
// The counter resets once resetAt passes, so a bounded burst of typo-ridden
// logins never locks an operator out for longer than the window.
type loginFailure struct {
	count   int
	resetAt time.Time
}

// AdminPasswordStore backs first-run admin password setup when no static
// password was configured through the environment.
type AdminPasswordStore interface {
	HasPassword() bool
	Verify(password string) bool
	Set(password string) error
}

type SessionAuth struct {
	password      string
	passwordStore AdminPasswordStore
	ttl           time.Duration
	next          http.Handler
	now           func() time.Time
	mu            sync.Mutex
	mutationMu    sync.Mutex
	sessions      map[string]adminSession
	// loginsSinceSweep amortizes the O(n) expiry scan across logins.
	loginsSinceSweep int
	// failures throttles password guessing per client address; the map is
	// bounded so a spoofed-address flood cannot grow it without limit.
	failures          map[string]loginFailure
	failuresSinceScan int
}

const (
	adminSessionSweepInterval = 16
	// adminLoginFailureLimit is the number of failed passwords tolerated per
	// client address inside adminLoginFailureWindow before responses become
	// 429 with a Retry-After, so brute-force guessing cannot proceed at full
	// request rate.
	adminLoginFailureLimit  = 5
	adminLoginFailureWindow = 15 * time.Minute
	// maxAdminLoginFailures bounds throttle bookkeeping memory; one entry is a
	// single address string plus two small values.
	maxAdminLoginFailures = 4096
	// adminFailureScanInterval amortizes the O(n) throttle pruning pass.
	adminFailureScanInterval = 32
)

func NewSessionAuth(password string, ttl time.Duration, next http.Handler, passwordStores ...AdminPasswordStore) *SessionAuth {
	var store AdminPasswordStore
	if len(passwordStores) > 0 {
		store = passwordStores[0]
	}
	return &SessionAuth{
		password:      password,
		passwordStore: store,
		ttl:           ttl,
		next:          next,
		now:           time.Now,
		sessions:      make(map[string]adminSession),
		failures:      make(map[string]loginFailure),
	}
}

func (a *SessionAuth) setupRequired() bool {
	if a.password != "" {
		return false
	}
	if a.passwordStore == nil {
		return false
	}
	return !a.passwordStore.HasPassword()
}

func (a *SessionAuth) verifyPassword(password string) bool {
	if a.password != "" {
		return secretEqual(password, a.password)
	}
	if a.passwordStore != nil {
		return a.passwordStore.Verify(password)
	}
	return false
}

func (a *SessionAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setAdminSecurityHeaders(w.Header())

	// The login page needs the vendored Tailwind runtime before a session exists.
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/admin/assets/") {
		w.Header().Set("Cache-Control", "private, max-age=86400")
		web.AssetsHandler().ServeHTTP(w, r)
		return
	}

	if r.URL.Path == "/admin/login" {
		switch r.Method {
		case http.MethodGet:
			a.renderLogin(w, http.StatusOK, "")
		case http.MethodPost:
			a.login(w, r)
		default:
			writeMethodNotAllowed(w, "GET, HEAD, POST")
		}
		return
	}

	if r.URL.Path == "/admin/setup" {
		switch r.Method {
		case http.MethodGet:
			if !a.setupRequired() {
				http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
				return
			}
			a.renderLogin(w, http.StatusOK, "")
		case http.MethodPost:
			a.setupPassword(w, r)
		default:
			writeMethodNotAllowed(w, "GET, HEAD, POST")
		}
		return
	}

	token, session, ok := a.session(r)
	if !ok {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		} else {
			http.Error(w, "admin authentication required", http.StatusUnauthorized)
		}
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !parseAdminForm(w, r) {
			return
		}
	}

	if r.URL.Path == "/admin/logout" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, "POST")
			return
		}
		if !csrfEqual(r, session.CSRF) {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		a.mu.Lock()
		delete(a.sessions, token)
		a.mu.Unlock()
		a.clearCookie(w, r)
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead && !csrfEqual(r, session.CSRF) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}

	ctx := context.WithValue(r.Context(), sessionContextKey{}, session.CSRF)
	ctx = context.WithValue(ctx, sessionIDContextKey{}, token)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		a.mutationMu.Lock()
		defer a.mutationMu.Unlock()
	}
	a.next.ServeHTTP(w, r.WithContext(ctx))
}

func AdminCSRFToken(ctx context.Context) string {
	value, _ := ctx.Value(sessionContextKey{}).(string)
	return value
}

func AdminSessionID(ctx context.Context) string {
	value, _ := ctx.Value(sessionIDContextKey{}).(string)
	return value
}

func (a *SessionAuth) login(w http.ResponseWriter, r *http.Request) {
	if !parseAdminForm(w, r) {
		return
	}
	now := a.now().UTC()
	address := clientAddress(r)
	if retryAfter, throttled := a.throttle(address, now); throttled {
		a.renderThrottled(w, retryAfter)
		return
	}
	if a.setupRequired() {
		a.renderLogin(w, http.StatusConflict, "create an admin password first")
		return
	}
	password := r.Form.Get("password")
	if !a.verifyPassword(password) {
		if retryAfter, blocked := a.recordFailure(address, now); blocked {
			a.renderThrottled(w, retryAfter)
			return
		}
		a.renderLogin(w, http.StatusUnauthorized, "invalid password")
		return
	}
	a.clearFailures(address)
	a.issueSession(w, r)
}

func (a *SessionAuth) setupPassword(w http.ResponseWriter, r *http.Request) {
	if !a.setupRequired() {
		http.Error(w, "admin password is already configured", http.StatusConflict)
		return
	}
	if !parseAdminForm(w, r) {
		return
	}
	password := r.Form.Get("password")
	confirm := r.Form.Get("confirm_password")
	if len(password) < 8 {
		a.renderLogin(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	if password != confirm {
		a.renderLogin(w, http.StatusBadRequest, "passwords do not match")
		return
	}
	if err := a.passwordStore.Set(password); err != nil {
		a.renderLogin(w, http.StatusInternalServerError, "unable to save password")
		return
	}
	a.issueSession(w, r)
}

func (a *SessionAuth) issueSession(w http.ResponseWriter, r *http.Request) {
	now := a.now().UTC()
	token, err := randomToken(32)
	if err != nil {
		http.Error(w, "session unavailable", http.StatusInternalServerError)
		return
	}
	csrf, err := randomToken(24)
	if err != nil {
		http.Error(w, "session unavailable", http.StatusInternalServerError)
		return
	}
	expires := now.Add(a.ttl)
	a.mu.Lock()
	a.loginsSinceSweep++
	if a.loginsSinceSweep >= adminSessionSweepInterval || len(a.sessions) >= maxAdminSessions {
		a.pruneLocked(now)
		a.loginsSinceSweep = 0
	}
	if len(a.sessions) >= maxAdminSessions {
		a.evictOldestLocked()
	}
	a.sessions[token] = adminSession{CSRF: csrf, ExpiresAt: expires}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookie,
		Value:    token,
		Path:     "/admin",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		Expires:  expires,
		MaxAge:   int(a.ttl.Seconds()),
	})
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (a *SessionAuth) session(r *http.Request) (string, adminSession, bool) {
	cookie, err := r.Cookie(adminSessionCookie)
	if err != nil || cookie.Value == "" {
		return "", adminSession{}, false
	}
	now := a.now().UTC()
	a.mu.Lock()
	defer a.mu.Unlock()
	session, ok := a.sessions[cookie.Value]
	if !ok || !session.ExpiresAt.After(now) {
		delete(a.sessions, cookie.Value)
		return "", adminSession{}, false
	}
	return cookie.Value, session, true
}

// throttle reports whether address is currently barred from attempting a
// password and, if so, how long the caller should wait before retrying.
func (a *SessionAuth) throttle(address string, now time.Time) (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	failure, ok := a.failures[address]
	if !ok || failure.count < adminLoginFailureLimit {
		return 0, false
	}
	if !failure.resetAt.After(now) {
		delete(a.failures, address)
		return 0, false
	}
	return failure.resetAt.Sub(now), true
}

// recordFailure counts one wrong password and reports whether the caller has
// now exhausted the allowance inside the current window.
func (a *SessionAuth) recordFailure(address string, now time.Time) (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failuresSinceScan++
	if a.failuresSinceScan >= adminFailureScanInterval || len(a.failures) >= maxAdminLoginFailures {
		a.pruneFailuresLocked(now)
		a.failuresSinceScan = 0
	}
	failure, ok := a.failures[address]
	if !ok || !failure.resetAt.After(now) {
		failure = loginFailure{resetAt: now.Add(adminLoginFailureWindow)}
	}
	failure.count++
	if len(a.failures) < maxAdminLoginFailures || ok {
		a.failures[address] = failure
	}
	if failure.count < adminLoginFailureLimit {
		return 0, false
	}
	return failure.resetAt.Sub(now), true
}

// clearFailures drops the counter for a successful login so a legitimate
// operator is never penalised for earlier typos.
func (a *SessionAuth) clearFailures(address string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failures, address)
}

func (a *SessionAuth) pruneFailuresLocked(now time.Time) {
	for address, failure := range a.failures {
		if !failure.resetAt.After(now) {
			delete(a.failures, address)
		}
	}
	// Still at the cap after dropping expired entries: evict arbitrary
	// survivors rather than grow without bound. Expired-then-oldest ordering is
	// not worth an O(n log n) sort on the login path.
	for address := range a.failures {
		if len(a.failures) < maxAdminLoginFailures {
			break
		}
		delete(a.failures, address)
	}
}

func (a *SessionAuth) renderThrottled(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(retryAfter.Seconds())
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	wait := fmt.Sprintf("%d seconds", seconds)
	switch {
	case seconds == 1:
		wait = "1 second"
	case seconds >= 120:
		wait = fmt.Sprintf("%d minutes", (seconds+59)/60)
	}
	a.renderLogin(w, http.StatusTooManyRequests, fmt.Sprintf("too many failed sign-in attempts; try again in %s", wait))
}

// clientAddress keys the login throttle. RemoteAddr is used as-is (host part
// only): trusting X-Forwarded-For would let a client choose its own bucket and
// bypass the throttle entirely.
func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *SessionAuth) pruneLocked(now time.Time) {
	for token, session := range a.sessions {
		if !session.ExpiresAt.After(now) {
			delete(a.sessions, token)
		}
	}
}

func (a *SessionAuth) evictOldestLocked() {
	oldestToken := ""
	var oldest adminSession
	for token, session := range a.sessions {
		if oldestToken == "" || session.ExpiresAt.Before(oldest.ExpiresAt) || (session.ExpiresAt.Equal(oldest.ExpiresAt) && token < oldestToken) {
			oldestToken = token
			oldest = session
		}
	}
	if oldestToken != "" {
		delete(a.sessions, oldestToken)
	}
}

func (a *SessionAuth) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookie,
		Value:    "",
		Path:     "/admin",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}

func (a *SessionAuth) renderLogin(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = web.AdminLogin(model.LoginData{Message: message, Setup: a.setupRequired()}).Render(context.Background(), w)
}

func setAdminSecurityHeaders(header http.Header) {
	header.Set("Content-Security-Policy", adminContentSecurityPolicy)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
}

func parseAdminForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "admin request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid admin form", http.StatusBadRequest)
		}
		return false
	}
	return true
}

func csrfEqual(r *http.Request, expected string) bool {
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		got = r.FormValue("csrf_token")
	}
	return secretEqual(got, expected)
}

func secretEqual(got, expected string) bool {
	if got == "" || expected == "" || len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func randomToken(size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// Authenticator scopes already-wired protocol handlers behind gateway auth.
type Authenticator interface {
	WrapBearer(http.Handler) http.Handler
	WrapAnthropic(http.Handler) http.Handler
	WrapGemini(http.Handler) http.Handler
}

// StdAuthenticator is the gateway-key authenticator used by the flat router.
type StdAuthenticator struct {
	Key string
}

func (a StdAuthenticator) WrapBearer(next http.Handler) http.Handler {
	return middleware.BearerAuth(a.Key, next)
}

func (a StdAuthenticator) WrapAnthropic(next http.Handler) http.Handler {
	return middleware.AnthropicKeyAuth(a.Key, next)
}

func (a StdAuthenticator) WrapGemini(next http.Handler) http.Handler {
	return middleware.GeminiKeyAuth(a.Key, next)
}
