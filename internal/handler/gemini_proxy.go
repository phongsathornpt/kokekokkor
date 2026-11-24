package handler

import (
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type GeminiProxy struct {
	Proxy
}

func NewGeminiProxyWithBearerTokenResolver(logger *slog.Logger, bearerTokens BearerTokenResolver) *GeminiProxy {
	return &GeminiProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "Gemini",
		StripHeaders:    []string{"Authorization", "X-Goog-Api-Key", "X-Kokekokkor-Provider"},
		StripQueryKeys:  []string{"key"},
		ApplyCredential: geminiApplyCredential,
	}, bearerTokens)}
}

func geminiApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Goog-Api-Key", target.APIKey)
	}
}
