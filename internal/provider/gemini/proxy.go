package gemini

import (
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/transport/proxyforward"
)

type Proxy struct {
	*proxyforward.Proxy
}

func New(logger *slog.Logger) *Proxy {
	return NewWithBearerTokenResolver(logger, nil)
}

func NewWithBearerTokenResolver(logger *slog.Logger, bearerTokens proxyforward.BearerTokenResolver) *Proxy {
	return &Proxy{Proxy: proxyforward.New(proxyforward.Options{
		Logger:          logger,
		Label:           "Gemini",
		StripHeaders:    []string{"Authorization", "X-Goog-Api-Key", "X-Kokekokkor-Provider"},
		StripQueryKeys:  []string{"key"},
		ApplyCredential: applyCredential,
	}, bearerTokens)}
}

func applyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Goog-Api-Key", target.APIKey)
	}
}
