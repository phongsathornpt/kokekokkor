package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

var adminCSRFInputPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

type fakeDeviceOAuthService struct {
	startResult    domainoauth.DeviceAuthorization
	startErr       error
	pollResult     domainoauth.DevicePollResult
	pollErr        error
	startCalls     int
	startSession   string
	pollFlowID     string
	pollSession    string
	cancelFlowID   string
	cancelSession  string
	cancelProvider string
}

func (f *fakeDeviceOAuthService) Supports(providerID string) bool { return providerID == "opencode-go" }

func (f *fakeDeviceOAuthService) Start(_ context.Context, providerID, sessionID string) (domainoauth.DeviceAuthorization, error) {
	f.startCalls++
	f.startSession = sessionID
	if providerID != "opencode-go" {
		return domainoauth.DeviceAuthorization{}, errors.New("unexpected provider")
	}
	if f.startErr != nil {
		return domainoauth.DeviceAuthorization{}, f.startErr
	}
	return f.startResult, nil
}

func (f *fakeDeviceOAuthService) Poll(_ context.Context, providerID, sessionID, flowID string) (domainoauth.DevicePollResult, error) {
	f.pollSession = sessionID
	f.pollFlowID = flowID
	if providerID != "opencode-go" {
		return domainoauth.DevicePollResult{}, errors.New("unexpected provider")
	}
	if f.pollErr != nil {
		return domainoauth.DevicePollResult{}, f.pollErr
	}
	return f.pollResult, nil
}

func (f *fakeDeviceOAuthService) Cancel(_ context.Context, sessionID, flowID string) error {
	f.cancelSession = sessionID
	f.cancelFlowID = flowID
	return nil
}

func (f *fakeDeviceOAuthService) CancelProvider(_ context.Context, providerID string) error {
	f.cancelProvider = providerID
	return nil
}

type fakeAdminTokenStore struct {
	tokens  map[string]domainoauth.TokenSet
	deleted []string
}

func (f *fakeAdminTokenStore) Get(_ context.Context, providerID string) (domainoauth.TokenSet, error) {
	tokens, ok := f.tokens[providerID]
	if !ok {
		return domainoauth.TokenSet{}, ErrTokenNotFound
	}
	return tokens, nil
}

func (f *fakeAdminTokenStore) Delete(_ context.Context, providerID string) error {
	delete(f.tokens, providerID)
	f.deleted = append(f.deleted, providerID)
	return nil
}

func newDeviceAdminTestHarness(t *testing.T, svc *fakeDeviceOAuthService, tokens *fakeAdminTokenStore) (http.Handler, *http.Cookie, string) {
	t.Helper()
	snapshot := domaincatalog.Snapshot{
		Providers: []domaincatalog.Provider{
			{ID: "opencode-go", Protocol: provider.ProtocolOpenAI, BaseURL: "https://opencode.ai/inference/go/openai/v1", Enabled: true},
		},
	}
	admin, err := NewManageable(snapshot, nil, nil, tokens, []string{"opencode-go"}, svc)
	if err != nil {
		t.Fatalf("NewManageable: %v", err)
	}
	auth := NewSessionAuth(testAdminPassword, time.Hour, admin)
	cookie := loginThroughSubject(t, auth)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/admin", nil)
	request.AddCookie(cookie)
	auth.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /admin status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	match := adminCSRFInputPattern.FindStringSubmatch(recorder.Body.String())
	if len(match) < 2 {
		t.Fatal("GET /admin missing CSRF input")
	}
	return auth, cookie, match[1]
}

func postDeviceForm(auth http.Handler, cookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	auth.ServeHTTP(recorder, request)
	return recorder
}

func TestDeviceOAuthAdminStartRequiresSessionAndCSRF(t *testing.T) {
	svc := &fakeDeviceOAuthService{}
	tokens := &fakeAdminTokenStore{}
	auth, cookie, csrf := newDeviceAdminTestHarness(t, svc, tokens)

	unauthenticated := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/admin/oauth/opencode-go/device/start", strings.NewReader(url.Values{"csrf_token": {csrf}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	auth.ServeHTTP(unauthenticated, request)
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", unauthenticated.Code)
	}
	if svc.startCalls != 0 {
		t.Fatalf("unauthenticated start reached service: calls=%d", svc.startCalls)
	}

	missingCSRF := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/start", url.Values{})
	if missingCSRF.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status = %d, want 403", missingCSRF.Code)
	}
	wrongCSRF := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/start", url.Values{"csrf_token": {"wrong"}})
	if wrongCSRF.Code != http.StatusForbidden {
		t.Fatalf("wrong CSRF status = %d, want 403", wrongCSRF.Code)
	}
	if svc.startCalls != 0 {
		t.Fatalf("CSRF-rejected start reached service: calls=%d", svc.startCalls)
	}

	unknown := postDeviceForm(auth, cookie, "/admin/oauth/unknown/device/start", url.Values{"csrf_token": {csrf}})
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown provider status = %d, want 404", unknown.Code)
	}
}

func TestDeviceOAuthAdminLifecycleAndUI(t *testing.T) {
	svc := &fakeDeviceOAuthService{
		startResult: domainoauth.DeviceAuthorization{
			FlowID:                  "flow-secret-id",
			UserCode:                "ABCD-EFGH",
			VerificationURI:         "https://opencode.ai/console/device",
			VerificationURIComplete: "https://opencode.ai/console/device?code=ABCD-EFGH",
			ExpiresAt:               time.Now().Add(10 * time.Minute),
			PollInterval:            5 * time.Second,
		},
	}
	tokens := &fakeAdminTokenStore{}
	auth, cookie, csrf := newDeviceAdminTestHarness(t, svc, tokens)

	// The providers page offers device login for the built-in opencode-go profile.
	providersRecorder := httptest.NewRecorder()
	providersRequest := httptest.NewRequest(http.MethodGet, "/admin/providers", nil)
	providersRequest.AddCookie(cookie)
	auth.ServeHTTP(providersRecorder, providersRequest)
	if providersRecorder.Code != http.StatusOK {
		t.Fatalf("GET /admin/providers status = %d", providersRecorder.Code)
	}
	providersHTML := providersRecorder.Body.String()
	for _, want := range []string{
		`data-device-oauth="opencode-go"`,
		`hx-post="/admin/oauth/opencode-go/device/start"`,
		`data-provider-id="opencode-go"`,
	} {
		if !strings.Contains(providersHTML, want) {
			t.Errorf("providers page missing %q", want)
		}
	}
	if strings.Contains(providersHTML, `action="/admin/oauth/opencode-go/start"`) {
		t.Error("opencode-go rendered the authorization-code start form instead of device login")
	}

	started := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/start", url.Values{"csrf_token": {csrf}})
	if started.Code != http.StatusOK {
		t.Fatalf("device start status = %d, body=%s", started.Code, started.Body.String())
	}
	if started.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", started.Header().Get("Cache-Control"))
	}
	if svc.startCalls != 1 || svc.startSession == "" {
		t.Fatalf("start service call = calls %d session %q", svc.startCalls, svc.startSession)
	}
	startedHTML := started.Body.String()
	for _, want := range []string{
		"ABCD-EFGH",
		"flow-secret-id",
		`hx-post="/admin/oauth/opencode-go/device/poll"`,
		`hx-trigger="every 5s"`,
		`href="https://opencode.ai/console/device?code=ABCD-EFGH"`,
		`data-device-user-code="ABCD-EFGH"`,
	} {
		if !strings.Contains(startedHTML, want) {
			t.Errorf("device start fragment missing %q", want)
		}
	}
	if strings.Contains(startedHTML, "device-secret") {
		t.Error("device start fragment leaked an upstream secret")
	}

	// Polling while pending re-renders the polling fragment and preserves the flow.
	svc.pollResult = domainoauth.DevicePollResult{
		State:                   domainoauth.DevicePollPending,
		PollInterval:            10 * time.Second,
		UserCode:                "ABCD-EFGH",
		VerificationURIComplete: "https://opencode.ai/console/device?code=ABCD-EFGH",
	}
	pending := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/poll", url.Values{
		"csrf_token": {csrf},
		"flow_id":    {"flow-secret-id"},
	})
	if pending.Code != http.StatusOK {
		t.Fatalf("pending poll status = %d", pending.Code)
	}
	if svc.pollFlowID != "flow-secret-id" || svc.pollSession == "" {
		t.Fatalf("poll service call = flow %q session %q", svc.pollFlowID, svc.pollSession)
	}
	if !strings.Contains(pending.Body.String(), `hx-trigger="every 10s"`) {
		t.Errorf("pending poll did not update poll interval: %s", pending.Body.String())
	}

	// A terminal provider error stops polling and offers a retry.
	svc.pollResult = domainoauth.DevicePollResult{State: domainoauth.DevicePollError, ErrorCode: "access_denied"}
	denied := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/poll", url.Values{
		"csrf_token": {csrf},
		"flow_id":    {"flow-secret-id"},
	})
	if denied.Code != http.StatusOK {
		t.Fatalf("denied poll status = %d", denied.Code)
	}
	deniedHTML := denied.Body.String()
	if !strings.Contains(deniedHTML, `data-device-error="access_denied"`) {
		t.Errorf("denied fragment missing error code: %s", deniedHTML)
	}
	if strings.Contains(deniedHTML, "hx-trigger=") {
		t.Error("terminal error fragment kept polling active")
	}
	if !strings.Contains(deniedHTML, `hx-post="/admin/oauth/opencode-go/device/start"`) {
		t.Error("terminal error fragment missing retry form")
	}

	// Connected refreshes the dashboard (htmx reloads the providers page).
	svc.pollResult = domainoauth.DevicePollResult{State: domainoauth.DevicePollConnected, Email: "operator@example.com"}
	connected := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/poll", url.Values{
		"csrf_token": {csrf},
		"flow_id":    {"flow-secret-id"},
	})
	if connected.Code != http.StatusNoContent || connected.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("connected response = (%d, HX-Refresh %q)", connected.Code, connected.Header().Get("HX-Refresh"))
	}

	// Expired flow maps to a visible error fragment.
	svc.pollErr = usecase.ErrDeviceFlowExpired
	expired := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/poll", url.Values{
		"csrf_token": {csrf},
		"flow_id":    {"flow-secret-id"},
	})
	if expired.Code != http.StatusOK || !strings.Contains(expired.Body.String(), `data-device-error="device_login_expired"`) {
		t.Fatalf("expired flow response = (%d, %s)", expired.Code, expired.Body.String())
	}

	// A storage failure is not mislabeled as an expired flow.
	svc.pollErr = errors.New("persist token set: disk full")
	storageFailed := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/poll", url.Values{
		"csrf_token": {csrf},
		"flow_id":    {"flow-secret-id"},
	})
	if storageFailed.Code != http.StatusOK || !strings.Contains(storageFailed.Body.String(), `data-device-error="device_login_failed"`) {
		t.Fatalf("storage failure response = (%d, %s)", storageFailed.Code, storageFailed.Body.String())
	}

	cancelled := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/cancel", url.Values{
		"csrf_token": {csrf},
		"flow_id":    {"flow-secret-id"},
	})
	if cancelled.Code != http.StatusNoContent || cancelled.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("cancel response = (%d, HX-Refresh %q)", cancelled.Code, cancelled.Header().Get("HX-Refresh"))
	}
	if svc.cancelFlowID != "flow-secret-id" || svc.cancelSession == "" {
		t.Fatalf("cancel service call = flow %q session %q", svc.cancelFlowID, svc.cancelSession)
	}

	// Connected provider view switches to disconnect and disconnect cancels pending device flows.
	tokens.tokens = map[string]domainoauth.TokenSet{"opencode-go": {AccessToken: "at", RefreshToken: "rt", Email: "operator@example.com"}}
	connectedPage := httptest.NewRecorder()
	connectedRequest := httptest.NewRequest(http.MethodGet, "/admin/providers", nil)
	connectedRequest.AddCookie(cookie)
	auth.ServeHTTP(connectedPage, connectedRequest)
	if connectedPage.Code != http.StatusOK || !strings.Contains(connectedPage.Body.String(), "Disconnect OAuth") {
		t.Fatalf("connected providers page = (%d, missing Disconnect OAuth)", connectedPage.Code)
	}
	if !strings.Contains(connectedPage.Body.String(), "operator@example.com") {
		t.Error("connected provider view did not render the stored OAuth email")
	}
	if strings.Contains(connectedPage.Body.String(), `data-device-oauth="opencode-go"`) {
		t.Error("connected provider still rendered device login form")
	}

	disconnectRequest := httptest.NewRequest(http.MethodDelete, "/admin/oauth/opencode-go", nil)
	disconnectRequest.AddCookie(cookie)
	disconnectRequest.Header.Set("X-CSRF-Token", csrf)
	disconnectRecorder := httptest.NewRecorder()
	auth.ServeHTTP(disconnectRecorder, disconnectRequest)
	if disconnectRecorder.Code != http.StatusNoContent {
		t.Fatalf("disconnect status = %d, body=%s", disconnectRecorder.Code, disconnectRecorder.Body.String())
	}
	if len(tokens.deleted) != 1 || tokens.deleted[0] != "opencode-go" {
		t.Fatalf("deleted tokens = %+v", tokens.deleted)
	}
	if svc.cancelProvider != "opencode-go" {
		t.Fatalf("disconnect CancelProvider = %q", svc.cancelProvider)
	}
}

func TestDeviceOAuthAdminStartFailureRendersRetry(t *testing.T) {
	svc := &fakeDeviceOAuthService{startErr: errors.New("upstream unavailable")}
	auth, cookie, csrf := newDeviceAdminTestHarness(t, svc, &fakeAdminTokenStore{})
	recorder := postDeviceForm(auth, cookie, "/admin/oauth/opencode-go/device/start", url.Values{"csrf_token": {csrf}})
	if recorder.Code != http.StatusOK {
		t.Fatalf("start failure status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `data-device-error="device_login_start_failed"`) || !strings.Contains(body, `hx-post="/admin/oauth/opencode-go/device/start"`) {
		t.Fatalf("start failure fragment = %s", body)
	}
	if strings.Contains(body, "hx-trigger=") {
		t.Error("start failure fragment started polling")
	}
}
