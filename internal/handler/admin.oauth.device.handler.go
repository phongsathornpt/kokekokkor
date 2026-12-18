package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
	"github.com/phongsathornpt/kokekokkor/internal/web"
	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

const devicePollMessage = "Waiting for approval in OpenCode Console…"

func (h *manageableAdminHandler) deviceOAuthRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	providerID, action, ok := parseDeviceOAuthPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, exists := h.oauthProviders[providerID]; !exists || h.deviceOAuth == nil || !h.deviceOAuth.Supports(providerID) {
		http.NotFound(w, r)
		return
	}
	sessionID := AdminSessionID(r.Context())
	if sessionID == "" {
		http.Error(w, "admin authentication required", http.StatusUnauthorized)
		return
	}
	switch action {
	case "start":
		h.deviceOAuthStart(w, r, providerID, sessionID)
	case "poll":
		h.deviceOAuthPoll(w, r, providerID, sessionID)
	case "cancel":
		h.deviceOAuthCancel(w, r, sessionID)
	default:
		http.NotFound(w, r)
	}
}

func parseDeviceOAuthPath(path string) (string, string, bool) {
	rest, ok := strings.CutPrefix(path, "/admin/oauth/")
	if !ok {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "device" {
		return "", "", false
	}
	switch parts[2] {
	case "start", "poll", "cancel":
		return parts[0], parts[2], true
	default:
		return "", "", false
	}
}

func (h *manageableAdminHandler) deviceOAuthStart(w http.ResponseWriter, r *http.Request, providerID, sessionID string) {
	authorization, err := h.deviceOAuth.Start(r.Context(), providerID, sessionID)
	if err != nil {
		h.logDeviceOAuthFailure(r, providerID, "start", err)
		h.renderDeviceOAuth(w, model.DeviceOAuthView{
			ProviderID: providerID,
			CSRF:       AdminCSRFToken(r.Context()),
			Error:      true,
			ErrorCode:  "device_login_start_failed",
			Message:    "Could not start OpenCode device login. Check connectivity and try again.",
		})
		return
	}
	h.renderDeviceOAuth(w, model.DeviceOAuthView{
		ProviderID:              providerID,
		CSRF:                    AdminCSRFToken(r.Context()),
		FlowID:                  authorization.FlowID,
		UserCode:                authorization.UserCode,
		VerificationURIComplete: authorization.VerificationURIComplete,
		PollTrigger:             devicePollTrigger(authorization.PollInterval),
		Message:                 devicePollMessage,
	})
}

func (h *manageableAdminHandler) deviceOAuthPoll(w http.ResponseWriter, r *http.Request, providerID, sessionID string) {
	flowID := strings.TrimSpace(r.FormValue("flow_id"))
	result, err := h.deviceOAuth.Poll(r.Context(), providerID, sessionID, flowID)
	if err != nil {
		h.logDeviceOAuthFailure(r, providerID, "poll", err)
		code := "device_login_failed"
		message := "OpenCode sign-in could not be completed. Please try again."
		if errors.Is(err, usecase.ErrDeviceFlowNotFound) || errors.Is(err, usecase.ErrDeviceFlowExpired) {
			code = "device_login_expired"
			message = "This device login expired or is no longer available. Start it again."
		}
		h.renderDeviceOAuth(w, model.DeviceOAuthView{
			ProviderID: providerID,
			CSRF:       AdminCSRFToken(r.Context()),
			Error:      true,
			ErrorCode:  code,
			Message:    message,
		})
		return
	}
	switch result.State {
	case domainoauth.DevicePollConnected:
		mutationOK(w)
	case domainoauth.DevicePollError:
		code := result.ErrorCode
		if code == "" {
			code = "device_login_failed"
		}
		h.renderDeviceOAuth(w, model.DeviceOAuthView{
			ProviderID: providerID,
			CSRF:       AdminCSRFToken(r.Context()),
			Error:      true,
			ErrorCode:  code,
			Message:    deviceOAuthErrorMessage(code),
		})
	default:
		message := devicePollMessage
		if result.Transient {
			message = "Temporary connection problem while checking sign-in. Still waiting…"
		}
		h.renderDeviceOAuth(w, model.DeviceOAuthView{
			ProviderID:              providerID,
			CSRF:                    AdminCSRFToken(r.Context()),
			FlowID:                  flowID,
			UserCode:                result.UserCode,
			VerificationURIComplete: result.VerificationURIComplete,
			PollTrigger:             devicePollTrigger(result.PollInterval),
			Message:                 message,
		})
	}
}

func (h *manageableAdminHandler) deviceOAuthCancel(w http.ResponseWriter, r *http.Request, sessionID string) {
	flowID := strings.TrimSpace(r.FormValue("flow_id"))
	if err := h.deviceOAuth.Cancel(r.Context(), sessionID, flowID); err != nil {
		writeMutationError(w, http.StatusInternalServerError, "oauth_cancel_failed", "cancel failed")
		return
	}
	mutationOK(w)
}

func (h *manageableAdminHandler) renderDeviceOAuth(w http.ResponseWriter, view model.DeviceOAuthView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = web.AdminDeviceOAuth(view).Render(context.Background(), w)
}

func (h *manageableAdminHandler) logDeviceOAuthFailure(r *http.Request, providerID, operation string, err error) {
	slog.Default().Warn("OAuth device request failed",
		"provider", providerID,
		"operation", operation,
		"request_id", r.Header.Get("X-Request-ID"),
		"error", err,
	)
}

func devicePollTrigger(interval time.Duration) string {
	seconds := int(interval / time.Second)
	if seconds < 1 {
		seconds = 5
	}
	return fmt.Sprintf("every %ds", seconds)
}

func deviceOAuthErrorMessage(code string) string {
	switch code {
	case "access_denied":
		return "OpenCode sign-in was denied. Start again if this was a mistake."
	case "expired_token", "flow_expired":
		return "The device code expired before approval. Start a new login."
	case "invalid_grant":
		return "OpenCode rejected this sign-in. Start a new login."
	default:
		return "OpenCode sign-in did not complete. Please try again."
	}
}
