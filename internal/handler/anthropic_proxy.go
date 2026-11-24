package handler

import (
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
)

type AnthropicProxy struct {
	Proxy
}

func NewAnthropicProxyWithBearerTokenResolver(logger *slog.Logger, defaultVersion string, bearerTokens BearerTokenResolver) *AnthropicProxy {
	return &AnthropicProxy{Proxy: *NewProxy(Options{
		Logger:          logger,
		Label:           "Anthropic",
		StripHeaders:    []string{"Authorization", "X-Api-Key", "X-Kokekokkor-Provider"},
		DefaultHeaders:  map[string]string{"Anthropic-Version": defaultVersion},
		ApplyCredential: anthropicApplyCredential,
	}, bearerTokens)}
}

func anthropicApplyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Api-Key", target.APIKey)
	}
}
