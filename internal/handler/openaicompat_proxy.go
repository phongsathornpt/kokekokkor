package handler

import (
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type OpenAICompatProxy struct {
	Proxy
}

func NewOpenAICompatProxyWithBearerTokenResolver(logger *slog.Logger, bearerTokens BearerTokenResolver) *OpenAICompatProxy {
	return &OpenAICompatProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "OpenAI-compatible",
		StripHeaders:    []string{"Authorization", "X-Kokekokkor-Provider"},
		ApplyCredential: openaicompatApplyCredential,
	}, bearerTokens)}
}

func openaicompatApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.APIKey)
	}
}
