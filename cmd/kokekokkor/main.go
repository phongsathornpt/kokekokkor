package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/phongsathornpt/kokekokkor/internal/bootstrap"
	"github.com/phongsathornpt/kokekokkor/internal/config"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	platformmitm "github.com/phongsathornpt/kokekokkor/internal/platform/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/security/mitmcert"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "mitm" {
		if err := runMITMCLI(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "mitm error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{}))
	cfg, err := config.Load()
	if err != nil {
		logger.Error("configuration failed", "error", err)
		os.Exit(1)
	}

	app, err := bootstrap.New(cfg, logger)
	if err != nil {
		logger.Error("bootstrap failed", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := app.Run(ctx); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func runMITMCLI(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: kokekokkor mitm <status|cert install|cert uninstall|dns enable <tool>|dns disable <tool>|dns disable-all>")
	}
	dataDir := os.Getenv("KOKEKOKKOR_MITM_DATA_DIR")
	if dataDir == "" {
		dataDir = platformmitm.DefaultDataDir()
	}
	certs := mitmcert.NewManager(filepath.Join(dataDir, "mitm"))
	plat := platformmitm.PlatformAdapter{}

	switch args[0] {
	case "status":
		st := domainmitm.Status{
			CertExists:  certs.CertExists(),
			CertPath:    certs.CertPath(),
			CertTrusted: certs.CertExists() && plat.CheckCertTrusted(certs.CertPath()),
			DNSStatus:   plat.CheckHosts(),
			IsAdmin:     plat.IsAdmin(),
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	case "cert":
		if len(args) < 2 {
			return fmt.Errorf("usage: kokekokkor mitm cert <install|uninstall>")
		}
		switch args[1] {
		case "install":
			if _, err := certs.EnsureRootCA(); err != nil {
				return err
			}
			if err := plat.InstallCert(certs.CertPath()); err != nil {
				return err
			}
			plat.SetNodeExtraCACerts(certs.CertPath())
			fmt.Printf("installed Root CA: %s\n", certs.CertPath())
			return nil
		case "uninstall":
			plat.UnsetNodeExtraCACerts()
			return plat.UninstallCert(certs.CertPath())
		default:
			return fmt.Errorf("unknown cert command %q", args[1])
		}
	case "dns":
		if len(args) < 2 {
			return fmt.Errorf("usage: kokekokkor mitm dns <enable <tool>|disable <tool>|disable-all>")
		}
		switch args[1] {
		case "enable":
			if len(args) < 3 {
				return fmt.Errorf("tool required (antigravity, copilot, kiro)")
			}
			return plat.EnableHosts(domainmitm.Tool(args[2]))
		case "disable":
			if len(args) < 3 {
				return fmt.Errorf("tool required (antigravity, copilot, kiro)")
			}
			return plat.DisableHosts(domainmitm.Tool(args[2]))
		case "disable-all":
			return plat.DisableAllHosts()
		default:
			return fmt.Errorf("unknown dns command %q", args[1])
		}
	default:
		return fmt.Errorf("unknown mitm subcommand %q", args[0])
	}
}
