package bootstrap

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

func resolveAdminHandler(cfg config.Config, snapshot domaincatalog.Snapshot, credentials *usecase.CredentialService, oauth oauthRuntime, store *repository.Store, router *provider.Table, mitmAdmins ...handler.MITMAdmin) (http.Handler, error) {
	return resolveAdminHandlerWithLogs(cfg, snapshot, credentials, oauth, store, router, nil, mitmAdmins...)
}

func resolveAdminHandlerWithLogs(cfg config.Config, snapshot domaincatalog.Snapshot, credentials *usecase.CredentialService, oauth oauthRuntime, store *repository.Store, router *provider.Table, requestLogs handler.RequestLogReader, mitmAdmins ...handler.MITMAdmin) (http.Handler, error) {
	adminConfig := config.LoadAdmin(cfg)
	if !adminConfig.Enabled {
		return nil, nil
	}
	var passwordStore handler.AdminPasswordStore
	adminPassword := adminConfig.Password
	if adminPassword == "" {
		if cfg.DataDir == "" {
			// Programmatic callers without a data directory keep the legacy
			// development fallback password.
			adminPassword = config.DefaultAdminPassword
		} else {
			passwordStore = usecase.NewAdminPasswordService(filepath.Join(cfg.DataDir, "admin-password"))
		}
	}

	var catalog *usecase.CatalogService
	var adminHandler http.Handler
	var err error
	if store != nil {
		catalog = usecase.NewCatalogService(store, func(next domaincatalog.Snapshot) error {
			nextTargets, defaults, routes := routingInputs(next, credentials.Snapshot())
			return router.ReplaceProtocols(nextTargets, defaults, routes)
		})
		adminHandler, err = handler.NewManageable(snapshot, catalog, credentials, oauth.tokens, oauth.providerIDs, oauth.device, mitmAdmins...)
	} else {
		adminHandler, err = handler.NewManageable(snapshot, nil, credentials, oauth.tokens, oauth.providerIDs, oauth.device, mitmAdmins...)
	}
	if err != nil {
		return nil, err
	}
	var mitmAdmin handler.MITMAdmin
	if len(mitmAdmins) > 0 {
		mitmAdmin = mitmAdmins[0]
	}
	if requestLogs != nil {
		loadSnapshot := func(ctx context.Context) (domaincatalog.Snapshot, error) {
			if store != nil {
				return store.Load(ctx)
			}
			return snapshot, nil
		}
		mitmStatus := func(ctx context.Context) *domainmitm.Status {
			if mitmAdmin == nil {
				return nil
			}
			status := mitmAdmin.Status(ctx)
			return &status
		}
		adminHandler = handler.NewRequestLogsAdminHandler(adminHandler, loadSnapshot, mitmStatus, requestLogs)
	}

	protected := http.NewServeMux()
	protected.Handle("/admin", adminHandler)
	protected.Handle("/admin/", adminHandler)
	if oauth.handler != nil {
		protected.Handle("POST /admin/oauth/{provider}/start", oauth.handler)
	}
	sessionHandler := handler.NewSessionAuth(adminPassword, adminConfig.SessionTTL, protected, passwordStore)

	cliTokens := usecase.NewCLITokenService(cfg.DataDir)
	if cliTokens == nil {
		return sessionHandler, nil
	}
	if _, err := cliTokens.EnsureToken(); err != nil {
		return nil, err
	}
	var catalogEditor handler.CatalogEditor
	if catalog != nil {
		catalogEditor = catalog
	}
	cliHandler := handler.NewCLIAdminHandler(handler.CLIAdminConfig{
		Verifier:    cliTokens,
		Snapshot:    snapshot,
		Catalog:     catalogEditor,
		Credentials: credentials,
		Tokens:      oauth.tokens,
		OAuthIDs:    oauth.providerIDs,
		MITM:        mitmAdmin,
		Logs:        requestLogs,
		Ready:       router.Ready,
		ListenAddr:  cfg.HTTP.Addr,
		StartedAt:   time.Now().UTC(),
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, handler.CLIAPIPrefix) {
			cliHandler.ServeHTTP(w, r)
			return
		}
		sessionHandler.ServeHTTP(w, r)
	}), nil
}
