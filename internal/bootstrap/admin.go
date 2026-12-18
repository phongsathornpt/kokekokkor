package bootstrap

import (
	"context"
	"net/http"
	"path/filepath"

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
	adminConfig := config.LoadAdmin(cfg.GatewayAPIKey)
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

	var adminHandler http.Handler
	var err error
	if store != nil {
		catalog := usecase.NewCatalogService(store, func(next domaincatalog.Snapshot) error {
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
	if requestLogs != nil {
		var mitmAdmin handler.MITMAdmin
		if len(mitmAdmins) > 0 {
			mitmAdmin = mitmAdmins[0]
		}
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
	return handler.NewSessionAuth(adminPassword, adminConfig.SessionTTL, protected, passwordStore), nil
}
