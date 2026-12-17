package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/dto"
	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/security/secretbox"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

type oauthRuntime struct {
	handler      http.Handler
	bearerTokens *usecase.RuntimeTokenResolver
	tokens       *usecase.CredentialTokenRepository
	providerIDs  []string
}

func resolveOAuthRuntime(ctx context.Context, cfg config.Config, snapshot domaincatalog.Snapshot, store *repository.Store, logger *slog.Logger) (oauthRuntime, error) {
	oauthConfig, enabled, err := config.LoadOAuth()
	if err != nil || !enabled {
		return oauthRuntime{}, err
	}
	if store == nil {
		return oauthRuntime{}, fmt.Errorf("OAuth requires KOKEKOKKOR_DATABASE_DSN")
	}

	encryption, encryptionEnabled, err := resolveCredentialEncryption(cfg, store != nil)
	if err != nil {
		return oauthRuntime{}, err
	}
	if !encryptionEnabled {
		return oauthRuntime{}, fmt.Errorf("OAuth requires encrypted credential storage")
	}
	keyring, err := secretbox.NewKeyring(encryption.ActiveKeyVersion, encryption.Keys)
	if err != nil {
		return oauthRuntime{}, err
	}
	credentials, err := store.Credentials(ctx, keyring)
	if err != nil {
		return oauthRuntime{}, err
	}
	tokens := usecase.NewCredentialTokenRepository(credentials)
	exchanger := handler.NewExchanger(nil)

	configured := make(map[string]struct{}, len(snapshot.Providers))
	for _, item := range snapshot.Providers {
		configured[item.ID] = struct{}{}
	}
	profiles := make(map[string]domainoauth.Provider)
	providerIDs := make([]string, 0, len(oauthConfig.Profiles)+1)
	addProfile := func(profile domainoauth.Provider) error {
		if _, ok := configured[profile.ID]; !ok {
			return fmt.Errorf("OAuth profile %q does not match a configured provider", profile.ID)
		}
		if _, exists := profiles[profile.ID]; exists {
			return fmt.Errorf("duplicate OAuth profile %q", profile.ID)
		}
		profiles[profile.ID] = profile
		providerIDs = append(providerIDs, profile.ID)
		return nil
	}

	if oauthConfig.GeminiClientID != "" {
		profile, err := handler.GeminiProfile(dto.ProfileOptions{
			ProviderID: cfg.Gemini.ID,
			ClientID:   oauthConfig.GeminiClientID,
		})
		if err != nil {
			return oauthRuntime{}, err
		}
		if err := addProfile(profile); err != nil {
			return oauthRuntime{}, err
		}
	}
	if oauthConfig.AntigravityClientID != "" {
		profile, err := handler.AntigravityProfile(dto.ProfileOptions{
			ProviderID:   "antigravity",
			ClientID:     oauthConfig.AntigravityClientID,
			ClientSecret: oauthConfig.AntigravityClientSecret,
		})
		if err != nil {
			return oauthRuntime{}, err
		}
		if err := addProfile(profile); err != nil {
			return oauthRuntime{}, err
		}
	}
	for _, configuredProfile := range oauthConfig.Profiles {
		options := dto.ProfileOptions{
			ProviderID:          configuredProfile.ProviderID,
			ClientID:            configuredProfile.ClientID,
			ClientSecret:        configuredProfile.ClientSecret,
			Scopes:              configuredProfile.Scopes,
			AuthorizationURL:    configuredProfile.AuthorizationURL,
			TokenURL:            configuredProfile.TokenURL,
			AuthorizationParams: configuredProfile.AuthorizationParams,
		}
		var profile domainoauth.Provider
		switch configuredProfile.Kind {
		case "gemini":
			profile, err = handler.GeminiProfile(options)
		case "antigravity":
			profile, err = handler.AntigravityProfile(options)
		default:
			profile, err = handler.GenericProfile(options)
		}
		if err != nil {
			return oauthRuntime{}, err
		}
		if err := addProfile(profile); err != nil {
			return oauthRuntime{}, err
		}
	}

	service := usecase.NewOAuthService(usecase.NewMemoryStateRepository(), oauthExchangerAdapter{inner: exchanger}, tokens)
	oauthHandler, err := handler.NewWithLogger(service, profiles, oauthConfig.PublicBaseURL, logger)
	if err != nil {
		return oauthRuntime{}, err
	}
	return oauthRuntime{
		handler:      oauthHandler,
		bearerTokens: usecase.NewRuntimeTokenResolver(tokens, exchanger, profiles),
		tokens:       tokens,
		providerIDs:  providerIDs,
	}, nil
}

// oauthExchangerAdapter bridges the handler wire exchanger to the usecase
// Exchanger contract (identical shapes, separate layer types).
type oauthExchangerAdapter struct{ inner *handler.Exchanger }

func (a oauthExchangerAdapter) Exchange(ctx context.Context, provider domainoauth.Provider, request dto.ExchangeRequest) (domainoauth.TokenSet, error) {
	return a.inner.Exchange(ctx, provider, request)
}

func (a oauthExchangerAdapter) Refresh(ctx context.Context, provider domainoauth.Provider, current domainoauth.TokenSet) (domainoauth.TokenSet, error) {
	return a.inner.Refresh(ctx, provider, current)
}
