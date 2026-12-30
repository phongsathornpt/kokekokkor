package tui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
)

type fakeBackend struct {
	canHide   bool
	toggledID string
	apiKeySet string
}

func (f *fakeBackend) Mode() string        { return "local" }
func (f *fakeBackend) BaseURL() string     { return "http://127.0.0.1:8080" }
func (f *fakeBackend) AdminURL() string    { return "http://127.0.0.1:8080/admin" }
func (f *fakeBackend) CanHideToTray() bool { return f.canHide }
func (f *fakeBackend) Overview(context.Context) (dto.CLIOverview, error) {
	return dto.CLIOverview{Version: "v0.0.2", ListenAddr: ":8080", Ready: true, ProviderCount: 1, RouteCount: 1}, nil
}
func (f *fakeBackend) Logs(context.Context, string, string, int) (dto.CLILogsResponse, error) {
	return dto.CLILogsResponse{Entries: []dto.CLILogEntry{{ID: "1", Method: "POST", Endpoint: "/v1/chat/completions", Status: "success", StatusCode: 200}}}, nil
}
func (f *fakeBackend) Providers(context.Context) ([]dto.CLIProvider, error) {
	return []dto.CLIProvider{{ID: "openai", Protocol: "openai", BaseURL: "https://api.openai.com/v1", Enabled: true, Editable: true, CredentialEditable: true}}, nil
}
func (f *fakeBackend) ToggleProvider(_ context.Context, id string, _ bool) error {
	f.toggledID = id
	return nil
}
func (f *fakeBackend) SetAPIKey(_ context.Context, id, key string) error {
	f.apiKeySet = id + ":" + key
	return nil
}
func (f *fakeBackend) Routes(context.Context) (dto.CLIRoutesResponse, error) {
	return dto.CLIRoutesResponse{Editable: true, Routes: []dto.CLIRoute{{Model: "gpt-4o", TargetSpec: "openai", Editable: true}}}, nil
}
func (f *fakeBackend) SetRoute(context.Context, string, string) error { return nil }
func (f *fakeBackend) DeleteRoute(context.Context, string) error      { return nil }
func (f *fakeBackend) MITMStatus(context.Context) (dto.CLIMITMStatus, error) {
	return dto.CLIMITMStatus{Configured: true, Running: false, ListenAddr: "127.0.0.1:443"}, nil
}
func (f *fakeBackend) MITMAction(context.Context, string, string) error { return nil }

func TestTUINavigationAndHideToTray(t *testing.T) {
	fb := &fakeBackend{canHide: true}
	m := newModel(Options{Backend: fb})

	// Populate overview.
	updated, _ := m.Update(overviewMsg{data: dto.CLIOverview{Version: "v0.0.2", ListenAddr: ":8080", Ready: true, ProviderCount: 1}})
	m = updated.(model)
	if !strings.Contains(m.View(), "kokekokkor") || !strings.Contains(m.View(), "READY") {
		t.Fatalf("overview view missing branding/status:\n%s", m.View())
	}

	// Switch to Providers tab (key "3").
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	m = updated.(model)
	if m.activeTab != tabProviders {
		t.Fatalf("activeTab = %d, want tabProviders", m.activeTab)
	}

	// Hide to tray (key "h").
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	m = updated.(model)
	if m.exitAction != ActionHideToTray {
		t.Fatalf("exitAction = %v, want ActionHideToTray", m.exitAction)
	}
}

func TestTUIRejectsHideWhenAttached(t *testing.T) {
	fb := &fakeBackend{canHide: false}
	m := newModel(Options{Backend: fb})
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	m = updated.(model)
	if m.exitAction != ActionQuit || !m.noticeErr {
		t.Fatalf("expected error notice when hide unavailable, got exit=%v notice=%q err=%v", m.exitAction, m.notice, m.noticeErr)
	}
}
