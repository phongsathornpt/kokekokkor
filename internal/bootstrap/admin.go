package bootstrap

import (
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

func resolveAdminHandler(cfg config.Config, snapshot domaincatalog.Snapshot, credentials *usecase.CredentialService, oauth oauthRuntime, store *repository.Store, router *provider.Table, mitmAdmins ...handler.MITMAdmin) (http.Handler, error) {
	adminConfig := config.LoadAdmin(cfg.GatewayAPIKey)
	if !adminConfig.Enabled || adminConfig.Password == "" {
		return nil, nil
	}

	var adminHandler http.Handler
	var err error
	if store != nil {
		catalog := usecase.NewCatalogService(store, func(next domaincatalog.Snapshot) error {
			nextTargets, defaults, routes := routingInputs(next, credentials.Snapshot())
			return router.ReplaceProtocols(nextTargets, defaults, routes)
		})
		adminHandler, err = handler.NewManageable(snapshot, catalog, credentials, oauth.tokens, oauth.providerIDs, mitmAdmins...)
	} else {
		adminHandler, err = handler.NewManageable(snapshot, nil, credentials, oauth.tokens, oauth.providerIDs, mitmAdmins...)
	}
	if err != nil {
		return nil, err
	}

	protected := http.NewServeMux()
	protected.Handle("/admin", adminHandler)
	protected.Handle("/admin/", adminHandler)
	if oauth.handler != nil {
		protected.Handle("POST /admin/oauth/{provider}/start", oauth.handler)
	}
	return handler.NewSessionAuth(adminConfig.Password, adminConfig.SessionTTL, protected), nil
}
