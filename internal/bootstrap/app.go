package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	domaincatalog "github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	flatrouter "github.com/phongsathornpt/kokekokkor/internal/router"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

type closer interface{ Close() error }

type App struct {
	server          *http.Server
	logger          *slog.Logger
	shutdownTimeout time.Duration
	startedAt       time.Time
	listenAddr      string
	adminEnabled    bool
	dataDir         string
	// closeMu guards catalogStore and mitmService: RunListener's deferred Close
	// races a caller that closes the app itself (tests do this).
	closeMu        sync.Mutex
	catalogStore   closer
	catalogService *usecase.CatalogService
	credentials    *usecase.CredentialService
	snapshot       domaincatalog.Snapshot
	tokens         *usecase.CredentialTokenRepository
	oauthIDs       []string
	router         *provider.Table
	mitmService    *usecase.MITMService
	requestLogs    *usecase.RequestLogService
	runtime        closer
}

// LocalServices exposes in-process services for the Bubble Tea TUI and system tray.
type LocalServices struct {
	ListenAddr   string
	AdminEnabled bool
	DataDir      string
	StartedAt    time.Time
	Ready        func() bool
	Snapshot     domaincatalog.Snapshot
	Catalog      *usecase.CatalogService
	Credentials  *usecase.CredentialService
	Tokens       *usecase.CredentialTokenRepository
	OAuthIDs     []string
	MITM         *usecase.MITMService
	Logs         *usecase.RequestLogService
}

// Services returns the in-process service handles owned by the App.
func (a *App) Services() LocalServices {
	if a == nil {
		return LocalServices{}
	}
	var ready func() bool
	if a.router != nil {
		ready = a.router.Ready
	}
	return LocalServices{
		ListenAddr:   a.listenAddr,
		AdminEnabled: a.adminEnabled,
		DataDir:      a.dataDir,
		StartedAt:    a.startedAt,
		Ready:        ready,
		Snapshot:     a.snapshot,
		Catalog:      a.catalogService,
		Credentials:  a.credentials,
		Tokens:       a.tokens,
		OAuthIDs:     a.oauthIDs,
		MITM:         a.mitmService,
		Logs:         a.requestLogs,
	}
}

const defaultShutdownTimeout = 15 * time.Second

func New(cfg config.Config, logger *slog.Logger) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	snapshot, catalogStore, err := resolveCatalog(context.Background(), cfg)
	if err != nil {
		return nil, err
	}
	if err := snapshot.Validate(); err != nil {
		if catalogStore != nil {
			_ = catalogStore.Close()
		}
		return nil, err
	}
	credentials, err := resolveCredentials(context.Background(), cfg, snapshot, catalogStore)
	if err != nil {
		if catalogStore != nil {
			_ = catalogStore.Close()
		}
		return nil, err
	}
	targets, defaults, modelRoutes := routingInputs(snapshot, credentials.Snapshot())
	router, err := provider.NewProtocolTable(targets, defaults, modelRoutes)
	if err != nil {
		if catalogStore != nil {
			_ = catalogStore.Close()
		}
		return nil, err
	}
	if catalogStore != nil {
		credentials.SetRuntimeApply(func(ctx context.Context, values map[string]string) error {
			current, err := catalogStore.Load(ctx)
			if err != nil {
				return err
			}
			nextTargets, nextDefaults, nextRoutes := routingInputs(current, values)
			return router.ReplaceProtocols(nextTargets, nextDefaults, nextRoutes)
		})
	}

	oauth, err := resolveOAuthRuntime(context.Background(), cfg, catalogStore, logger)
	if err != nil {
		if catalogStore != nil {
			_ = catalogStore.Close()
		}
		return nil, err
	}

	anthropicTarget := protocolDefaultTarget(targets, defaults, "anthropic")
	geminiTarget := protocolDefaultTarget(targets, defaults, "gemini")

	var logArchive usecase.RequestLogArchive
	if catalogStore != nil {
		logArchive = catalogStore
	}
	requestLogs := usecase.NewArchivedRequestLogService(logArchive)
	bufferedUpstream := handler.NewClientWithBearerTokenResolver(config.DefaultAnthropicVersion, oauth.bearerTokens)
	crossProtocol := handler.New(logger, bufferedUpstream, responseStateService(catalogStore))

	openAIUpstream := handler.NewOpenAICompatProxyWithBearerTokenResolver(logger, oauth.bearerTokens)
	realtimeBridge := handler.NewGeminiBridge(oauth.bearerTokens)
	gatewayService := usecase.NewGatewayService(
		handler.NewRuntimeTranslator(crossProtocol),
		handler.NewClientUpstream(bufferedUpstream),
	)
	openAI := handler.WrapRequestLogging(
		handler.NewOpenAIHandler(router, openAIUpstream, realtimeBridge, crossProtocol).
			WithGateway(handler.NewGatewayServiceExecutor(gatewayService)),
		provider.ProtocolOpenAI,
		router,
		requestLogs,
	)

	anthropicUpstream := handler.NewAnthropicProxyWithBearerTokenResolver(logger, config.DefaultAnthropicVersion, oauth.bearerTokens)
	anthropicAPI := handler.WrapRequestLogging(
		handler.NewAnthropicRoutedHandler(router, anthropicTarget, anthropicUpstream, crossProtocol).
			WithGateway(handler.NewGatewayServiceExecutor(gatewayService)),
		provider.ProtocolAnthropic,
		router,
		requestLogs,
	)

	geminiUpstream := handler.NewGeminiProxyWithBearerTokenResolver(logger, oauth.bearerTokens)
	geminiAPI := handler.WrapRequestLogging(
		handler.NewGeminiRoutedHandler(router, geminiTarget, geminiUpstream, crossProtocol).
			WithGateway(handler.NewGatewayServiceExecutor(gatewayService)),
		provider.ProtocolGemini,
		router,
		requestLogs,
	)

	mitmService, err := resolveMITMService(context.Background(), cfg, catalogStore, logger, openAI, anthropicAPI, geminiAPI)
	if err != nil {
		_ = requestLogs.Close()
		if catalogStore != nil {
			_ = catalogStore.Close()
		}
		return nil, err
	}
	if cfg.MITM.Enabled {
		if err := mitmService.Start(context.Background()); err != nil {
			_ = requestLogs.Close()
			if catalogStore != nil {
				_ = catalogStore.Close()
			}
			return nil, err
		}
	}

	admin, err := resolveAdminHandlerWithLogs(cfg, snapshot, credentials, oauth, catalogStore, router, requestLogs, mitmService)
	if err != nil {
		_ = mitmService.Stop(context.Background())
		_ = requestLogs.Close()
		if catalogStore != nil {
			_ = catalogStore.Close()
		}
		return nil, err
	}

	mux := flatrouter.New(flatrouter.Deps{
		GatewayAPIKey: cfg.GatewayAPIKey,
		Ready:         router.Ready,
		OpenAI:        openAI,
		Anthropic:     anthropicAPI,
		Gemini:        geminiAPI,
		OAuth:         oauth.handler,
		Admin:         admin,
		Auth:          nil,
		Logger:        slogLogger{logger: logger},
	})
	server := handler.NewServer(cfg.HTTP.Addr, mux)
	server.HTTP.RegisterOnShutdown(requestLogs.CloseSubscribers)
	shutdownTimeout := cfg.HTTP.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = defaultShutdownTimeout
	}
	var catalogSvc *usecase.CatalogService
	if catalogStore != nil {
		catalogSvc = usecase.NewCatalogService(catalogStore, func(next domaincatalog.Snapshot) error {
			nextTargets, nextDefaults, nextRoutes := routingInputs(next, credentials.Snapshot())
			return router.ReplaceProtocols(nextTargets, nextDefaults, nextRoutes)
		})
	}
	adminEnabled := config.LoadAdmin(cfg).Enabled
	return &App{
		server:          server.HTTP,
		logger:          logger,
		catalogStore:    catalogStore,
		catalogService:  catalogSvc,
		credentials:     credentials,
		snapshot:        snapshot,
		tokens:          oauth.tokens,
		oauthIDs:        oauth.providerIDs,
		router:          router,
		mitmService:     mitmService,
		requestLogs:     requestLogs,
		runtime:         crossProtocol,
		shutdownTimeout: shutdownTimeout,
		startedAt:       time.Now().UTC(),
		listenAddr:      cfg.HTTP.Addr,
		adminEnabled:    adminEnabled,
		dataDir:         cfg.DataDir,
	}, nil
}

func (a *App) Run(ctx context.Context) (err error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", a.server.Addr)
	if err != nil {
		return err
	}
	return a.RunListener(ctx, listener)
}

func (a *App) RunListener(ctx context.Context, listener net.Listener) (err error) {
	defer func() {
		if closeErr := a.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()
	a.logger.Info("gateway listening", "addr", listener.Addr().String())
	errCh := make(chan error, 1)
	go func() { errCh <- a.server.Serve(listener) }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		timeout := a.shutdownTimeout
		if timeout <= 0 {
			timeout = defaultShutdownTimeout
		}
		a.logger.Info("gateway shutting down", "timeout", timeout)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := a.server.Shutdown(shutdownCtx); err != nil {
			_ = a.server.Close()
			return err
		}
		return nil
	}
}

func (a *App) Close() error {
	if a == nil {
		return nil
	}
	a.closeMu.Lock()
	store := a.catalogStore
	mitmSvc := a.mitmService
	logs := a.requestLogs
	rt := a.runtime
	a.catalogStore = nil
	a.mitmService = nil
	a.requestLogs = nil
	a.runtime = nil
	a.closeMu.Unlock()
	if mitmSvc != nil {
		_ = mitmSvc.Stop(context.Background())
	}
	if rt != nil {
		_ = rt.Close()
	}
	if logs != nil {
		_ = logs.Close()
	}
	if store == nil {
		return nil
	}
	return store.Close()
}

type slogLogger struct{ logger *slog.Logger }

func (l slogLogger) Slog() *slog.Logger {
	if l.logger == nil {
		return slog.Default()
	}
	return l.logger
}
