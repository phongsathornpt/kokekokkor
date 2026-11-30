package bootstrap

import (
	"fmt"
	"net"
	"net/http"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

// validateAdminPassword refuses the built-in development password unless the
// listener is loopback-only, so an accidental public deployment cannot expose
// the dashboard behind "admin".
func validateAdminPassword(password, addr string) error {
	if password != config.DefaultAdminPassword || isLoopbackAddr(addr) {
		return nil
	}
	return fmt.Errorf("refusing to start: admin password is the default %q while listening on %q; set KOKEKOKKOR_ADMIN_PASSWORD or KOKEKOKKOR_API_KEY, or bind a loopback address", config.DefaultAdminPassword, addr)
}

// isLoopbackAddr reports whether an HTTP listen address is reachable only from
// this machine. An empty host (":8080") binds every interface and is therefore
// not loopback.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func resolveAdminHandler(cfg config.Config, snapshot domaincatalog.Snapshot, credentials *usecase.CredentialService, oauth oauthRuntime, store *repository.Store, router *provider.Table) (http.Handler, error) {
	adminConfig := config.LoadAdmin(cfg.GatewayAPIKey)
	if !adminConfig.Enabled || adminConfig.Password == "" {
		return nil, nil
	}
	// The fallback password exists for local development only. Serving the
	// dashboard with it on a reachable interface hands full catalog and
	// credential control to anyone who guesses "admin", so refuse to start.
	if err := validateAdminPassword(adminConfig.Password, cfg.HTTP.Addr); err != nil {
		return nil, err
	}

	var adminHandler http.Handler
	var err error
	if store != nil {
		catalog := usecase.NewCatalogService(store, func(next domaincatalog.Snapshot) error {
			nextTargets, defaults, routes := routingInputs(next, credentials.Snapshot())
			return router.ReplaceProtocols(nextTargets, defaults, routes)
		})
		adminHandler, err = handler.NewManageable(snapshot, catalog, credentials, oauth.tokens, oauth.providerIDs)
	} else {
		adminHandler, err = handler.NewManageable(snapshot, nil, credentials, oauth.tokens, oauth.providerIDs)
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
