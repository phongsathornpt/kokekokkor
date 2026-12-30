package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
)

type remoteBackend struct {
	baseURL string
	token   string
	client  *http.Client
}

// NewRemoteBackend connects to a running kokekokkor gateway over loopback HTTP
// using the HMAC-derived X-Kokekokkor-CLI-Token header.
func NewRemoteBackend(baseURL, token string) Backend {
	return &remoteBackend{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client:  &http.Client{Timeout: 5 * time.Second},
	}
}

func (b *remoteBackend) Mode() string        { return "attach" }
func (b *remoteBackend) BaseURL() string     { return b.baseURL }
func (b *remoteBackend) AdminURL() string    { return b.baseURL + "/admin" }
func (b *remoteBackend) CanHideToTray() bool { return false }

func (b *remoteBackend) doJSON(ctx context.Context, method, path string, body, target any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set(handler.CLITokenHeader, b.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errPayload struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && errPayload.Error.Message != "" {
			return fmt.Errorf("%s", errPayload.Error.Message)
		}
		return fmt.Errorf("HTTP %s", resp.Status)
	}
	if target == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, target)
}

func (b *remoteBackend) Overview(ctx context.Context) (dto.CLIOverview, error) {
	var out dto.CLIOverview
	return out, b.doJSON(ctx, http.MethodGet, handler.CLIAPIPrefix+"overview", nil, &out)
}

func (b *remoteBackend) Logs(ctx context.Context, statusFilter, query string, limit int) (dto.CLILogsResponse, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if statusFilter != "" {
		q.Set("status", statusFilter)
	}
	if query != "" {
		q.Set("query", query)
	}
	path := handler.CLIAPIPrefix + "logs"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out dto.CLILogsResponse
	return out, b.doJSON(ctx, http.MethodGet, path, nil, &out)
}

func (b *remoteBackend) Providers(ctx context.Context) ([]dto.CLIProvider, error) {
	var out []dto.CLIProvider
	return out, b.doJSON(ctx, http.MethodGet, handler.CLIAPIPrefix+"providers", nil, &out)
}

func (b *remoteBackend) ToggleProvider(ctx context.Context, providerID string, enabled bool) error {
	return b.doJSON(ctx, http.MethodPost, handler.CLIAPIPrefix+"providers/toggle",
		dto.CLIProviderToggleInput{ProviderID: providerID, Enabled: enabled}, nil)
}

func (b *remoteBackend) SetAPIKey(ctx context.Context, providerID, apiKey string) error {
	return b.doJSON(ctx, http.MethodPost, handler.CLIAPIPrefix+"providers/api-key",
		dto.CLIAPIKeyInput{ProviderID: providerID, APIKey: apiKey}, nil)
}

func (b *remoteBackend) Routes(ctx context.Context) (dto.CLIRoutesResponse, error) {
	var out dto.CLIRoutesResponse
	return out, b.doJSON(ctx, http.MethodGet, handler.CLIAPIPrefix+"routes", nil, &out)
}

func (b *remoteBackend) SetRoute(ctx context.Context, model, targetSpec string) error {
	return b.doJSON(ctx, http.MethodPost, handler.CLIAPIPrefix+"routes",
		dto.CLIRouteInput{Model: model, TargetSpec: targetSpec}, nil)
}

func (b *remoteBackend) DeleteRoute(ctx context.Context, model string) error {
	return b.doJSON(ctx, http.MethodPost, handler.CLIAPIPrefix+"routes/delete",
		dto.CLIRouteInput{Model: model}, nil)
}

func (b *remoteBackend) MITMStatus(ctx context.Context) (dto.CLIMITMStatus, error) {
	var out dto.CLIMITMStatus
	return out, b.doJSON(ctx, http.MethodGet, handler.CLIAPIPrefix+"mitm", nil, &out)
}

func (b *remoteBackend) MITMAction(ctx context.Context, action, tool string) error {
	return b.doJSON(ctx, http.MethodPost, handler.CLIAPIPrefix+"mitm/action",
		dto.CLIMITMActionInput{Action: action, Tool: tool}, nil)
}
