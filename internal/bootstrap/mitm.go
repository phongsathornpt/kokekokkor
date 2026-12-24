package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/config"
	"github.com/phongsathornpt/kokekokkor/internal/handler"
	platformmitm "github.com/phongsathornpt/kokekokkor/internal/platform/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/repository"
	"github.com/phongsathornpt/kokekokkor/internal/security/mitmcert"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
)

type mitmController struct {
	addr     string
	logger   *slog.Logger
	certs    *mitmcert.Manager
	handler  http.Handler
	mu       sync.Mutex
	running  bool
	server   *http.Server
	listener net.Listener
}

func (c *mitmController) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

func (c *mitmController) ListenAddr() string { return c.addr }

func (c *mitmController) Start(_ context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return nil
	}
	ln, err := net.Listen("tcp", c.addr)
	if err != nil {
		return fmt.Errorf("listen mitm %s: %w", c.addr, err)
	}
	srv := &http.Server{
		Addr:              c.addr,
		Handler:           c.handler,
		TLSConfig:         c.certs.TLSConfig(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	c.listener = ln
	c.server = srv
	c.running = true

	go func() {
		if c.logger != nil {
			c.logger.Info("mitm server listening", "addr", ln.Addr().String())
		}
		err := srv.ServeTLS(ln, "", "")
		if err != nil && !errors.Is(err, http.ErrServerClosed) && c.logger != nil {
			c.logger.Error("mitm server stopped", "error", err)
		}
		c.mu.Lock()
		if c.server == srv {
			c.running = false
			c.server = nil
			c.listener = nil
		}
		c.mu.Unlock()
	}()
	return nil
}

func (c *mitmController) Stop(ctx context.Context) error {
	c.mu.Lock()
	srv := c.server
	c.running = false
	c.server = nil
	c.listener = nil
	c.mu.Unlock()
	if srv == nil {
		return nil
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
		return err
	}
	return nil
}

func resolveMITMService(
	ctx context.Context,
	cfg config.Config,
	store *repository.Store,
	logger *slog.Logger,
	openAI, anthropic, gemini http.Handler,
) (*usecase.MITMService, error) {
	dataDir := cfg.MITM.DataDir
	if dataDir == "" {
		dataDir = platformmitm.DefaultDataDir()
	}
	mitmDir := filepath.Join(dataDir, "mitm")
	listenAddr := cfg.MITM.ListenAddr
	if listenAddr == "" {
		listenAddr = "127.0.0.1:443"
	}

	certMgr := mitmcert.NewManager(mitmDir)
	ctrl := &mitmController{
		addr:   listenAddr,
		logger: logger,
		certs:  certMgr,
	}
	var repo usecase.MITMRepository
	if store != nil {
		repo = store
	}
	svc, err := usecase.NewMITMService(ctx, cfg.MITM.Enabled, repo, certMgr, platformmitm.PlatformAdapter{}, ctrl)
	if err != nil {
		return nil, err
	}
	ctrl.handler = handler.NewMITMHandler(handler.MITMOptions{
		Logger:      logger,
		OpenAI:      openAI,
		Anthropic:   anthropic,
		Gemini:      gemini,
		Passthrough: handler.NewMITMPassthrough(logger, cfg.MITM.UpstreamDNS),
		Aliases:     svc.AliasesFor,
		DebugDump:   cfg.MITM.DebugDump,
		DumpDir:     filepath.Join(dataDir, "logs", "mitm"),
	})
	return svc, nil
}
