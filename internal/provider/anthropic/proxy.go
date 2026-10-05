package anthropic

import (
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/transport/proxyforward"
)

type Proxy struct {
	*proxyforward.Proxy
}

func New(logger *slog.Logger, defaultVersion string) *Proxy {
	return NewWithBearerTokenResolver(logger, defaultVersion, nil)
}

func NewWithBearerTokenResolver(logger *slog.Logger, defaultVersion string, bearerTokens proxyforward.BearerTokenResolver) *Proxy {
	return &Proxy{Proxy: proxyforward.New(proxyforward.Options{
		Logger:          logger,
		Label:           "Anthropic",
		StripHeaders:    []string{"Authorization", "X-Api-Key", "X-Kokekokkor-Provider"},
		DefaultHeaders:  map[string]string{"Anthropic-Version": defaultVersion},
		ApplyCredential: applyCredential,
	}, bearerTokens)}
}

func applyCredential(req *http.Request, bearerToken string, target provider.Target) {
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
		return
	}
	if target.APIKey != "" {
		req.Header.Set("X-Api-Key", target.APIKey)
	}
}
