package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/security/secretbox"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

func resolveCredentialEncryption(cfg config.Config, haveStore bool) (config.CredentialEncryption, bool, error) {
	encryption, enabled, err := config.LoadCredentialEncryption()
	if err != nil || enabled || !haveStore || cfg.DataDir == "" {
		return encryption, enabled, err
	}
	encryption, err = config.LoadOrCreateLocalCredentialKey(filepath.Join(cfg.DataDir, "credential.key"))
	if err != nil {
		return config.CredentialEncryption{}, false, err
	}
	return encryption, true, nil
}

func resolveCredentials(ctx context.Context, cfg config.Config, snapshot domaincatalog.Snapshot, store *repository.Store) (*usecase.CredentialService, error) {
	environment := environmentCredentials(cfg)
	encryption, enabled, err := resolveCredentialEncryption(cfg, store != nil)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return usecase.NewCredentialService(nil, environment), nil
	}
	if store == nil {
		return nil, fmt.Errorf("credential encryption requires KOKEKOKKOR_DATABASE_DSN")
	}
	keyring, err := secretbox.NewKeyring(encryption.ActiveKeyVersion, encryption.Keys)
	if err != nil {
		return nil, err
	}
	credentialRepo, err := store.Credentials(ctx, keyring)
	if err != nil {
		return nil, err
	}

	resolved := make(map[string]string, len(snapshot.Providers))
	for _, provider := range snapshot.Providers {
		ref := credential.Ref{ProviderID: provider.ID, Kind: credential.KindAPIKey}
		value, err := credentialRepo.Get(ctx, ref)
		switch {
		case err == nil:
			resolved[provider.ID] = string(value)
		case errors.Is(err, repository.ErrCredentialNotFound):
			seed := environment[provider.ID]
			if seed == "" {
				continue
			}
			if err := credentialRepo.Put(ctx, ref, []byte(seed)); err != nil {
				return nil, err
			}
			resolved[provider.ID] = seed
		default:
			return nil, err
		}
	}
	return usecase.NewCredentialService(credentialRepo, resolved), nil
}

func environmentCredentials(cfg config.Config) map[string]string {
	credentials := make(map[string]string, len(cfg.Providers)+2)
	for _, item := range cfg.Providers {
		credentials[item.ID] = item.APIKey
	}
	if cfg.Anthropic.ID != "" {
		credentials[cfg.Anthropic.ID] = cfg.Anthropic.APIKey
	}
	if cfg.Gemini.ID != "" {
		credentials[cfg.Gemini.ID] = cfg.Gemini.APIKey
	}
	return credentials
}
