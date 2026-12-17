package e2e_test

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var adminCSRFPattern = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

type adminTestClient struct {
	baseURL string
	client  *http.Client
	csrf    string
}

// newAdminTestClient signs in through the real admin login form. Tests use it
// to configure providers, credentials, defaults, and routes strictly through
// the web surface instead of pre-seeding an environment catalog.
func newAdminTestClient(t *testing.T, baseURL, password string) *adminTestClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New() error = %v", err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{
		Jar:       jar,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.PostForm(baseURL+"/admin/login", url.Values{"password": {password}})
	if err != nil {
		t.Fatalf("POST /admin/login error = %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/admin" {
		t.Fatalf("admin login status=%d location=%q, want 303 /admin", resp.StatusCode, resp.Header.Get("Location"))
	}

	pageResp, err := client.Get(baseURL + "/admin")
	if err != nil {
		t.Fatalf("GET /admin error = %v", err)
	}
	body, err := io.ReadAll(pageResp.Body)
	pageResp.Body.Close()
	if err != nil {
		t.Fatalf("read /admin body error = %v", err)
	}
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin status = %d, want 200", pageResp.StatusCode)
	}
	match := adminCSRFPattern.FindSubmatch(body)
	if len(match) < 2 {
		t.Fatalf("dashboard HTML missing CSRF token")
	}
	return &adminTestClient{baseURL: baseURL, client: client, csrf: string(match[1])}
}

func (a *adminTestClient) postForm(t *testing.T, path string, values url.Values) {
	t.Helper()
	values.Set("csrf_token", a.csrf)
	resp, err := a.client.PostForm(a.baseURL+path, values)
	if err != nil {
		t.Fatalf("POST %s error = %v", path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST %s status = %d, want 204/201 (body %s)", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func (a *adminTestClient) createProvider(t *testing.T, id, protocol, baseURL, apiKey string) {
	t.Helper()
	a.postForm(t, "/admin/providers", url.Values{
		"provider_id": {id},
		"protocol":    {protocol},
		"base_url":    {baseURL},
		"enabled":     {"true"},
	})
	if apiKey != "" {
		a.postForm(t, "/admin/credentials/api-key", url.Values{
			"provider_id": {id},
			"api_key":     {apiKey},
		})
	}
}

func (a *adminTestClient) setDefault(t *testing.T, protocol, providerID string) {
	t.Helper()
	a.postForm(t, "/admin/defaults", url.Values{
		"protocol":    {protocol},
		"provider_id": {providerID},
	})
}

func (a *adminTestClient) setRoute(t *testing.T, model, targets string) {
	t.Helper()
	a.postForm(t, "/admin/routes", url.Values{
		"model":   {model},
		"targets": {targets},
	})
}
