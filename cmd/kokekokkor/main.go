package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/phongsathornpt/kokekokkor/internal/bootstrap"
	"github.com/phongsathornpt/kokekokkor/internal/config"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	platformmitm "github.com/phongsathornpt/kokekokkor/internal/platform/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/platform/tray"
	"github.com/phongsathornpt/kokekokkor/internal/security/mitmcert"
	"github.com/phongsathornpt/kokekokkor/internal/tui"
	"github.com/phongsathornpt/kokekokkor/internal/usecase"
	"github.com/phongsathornpt/kokekokkor/internal/version"
)

const (
	defaultPort     = 8080
	defaultStatusTO = 3 * time.Second
)

func main() {
	// AppKit requires the OS main thread on macOS when running the menu bar tray.
	runtime.LockOSThread()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "serve":
			return runServe(args[1:], stdout, stderr, false)
		case "tui":
			return runTUI(args[1:], stdout, stderr)
		case "tray":
			return runTrayMode(args[1:], stdout, stderr)
		case "status":
			return runStatus(args[1:], stdout, stderr)
		case "version":
			fmt.Fprintln(stdout, version.String())
			return 0
		case "mitm":
			if err := runMITMCLI(args[1:], stdout); err != nil {
				fmt.Fprintf(stderr, "mitm error: %v\n", err)
				return 1
			}
			return 0
		case "help":
			printUsage(stdout)
			return 0
		default:
			fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
			printUsage(stderr)
			return 2
		}
	}
	// Bare `kokekokkor` / `kkkk` in an interactive TTY starts the API server
	// in-process and opens the Bubble Tea TUI (unless --tray / --headless / non-TTY).
	return runServe(args, stdout, stderr, true)
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `kokekokkor — transparent LLM gateway and reverse proxy

Usage:
  kokekokkor [flags]              Start gateway + TUI (or headless server if non-TTY)
  kokekokkor serve [flags]        Start the gateway server only (JSON logs)
  kokekokkor tui [flags]          Start gateway + TUI, or attach to a running gateway
  kokekokkor tray [flags]         Start the gateway in system tray mode
  kokekokkor status [flags]       Probe a running gateway over HTTP
  kokekokkor version              Print build version and exit
  kokekokkor mitm <command>       Manage local MITM certificates and hosts
  kokekokkor help                 Show this help

Serve flags:
  --headless        Run API-only: the admin dashboard is not mounted
  --tray            Run in system tray mode (same as `+"`kokekokkor tray`"+`)
  --addr string     Listen address (default KOKEKOKKOR_ADDR or :8080)
  --host string     Listen host, combined with --port
  --port int        Listen port (default 8080)
  --version         Print build version and exit

TUI flags:
  --attach string   Attach to a running gateway URL (e.g. http://127.0.0.1:8080)
  --addr string     Listen address when starting in-process
  --host string     Listen host, combined with --port
  --port int        Listen port (default 8080)

Status flags:
  --url string      Base URL of a running gateway (overrides --host/--port)
  --host string     Gateway host (default 127.0.0.1)
  --port int        Gateway port (default 8080)
  --json            Print the health payload as JSON
  --timeout dur     Request timeout (default 3s)

Environment:
  KOKEKOKKOR_HEADLESS=true        Same as --headless
  KOKEKOKKOR_ADDR=:8080           Listen address
  KOKEKOKKOR_API_KEY=...          Client-facing gateway bearer key
  KOKEKOKKOR_DATA_DIR=...         SQLite catalog, keys, and admin password
`)
}

func isInteractiveTTY() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func openTUILogOutput(dataDir string) (io.Writer, func()) {
	if strings.TrimSpace(dataDir) == "" {
		return io.Discard, func() {}
	}
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return io.Discard, func() {}
	}
	f, err := os.OpenFile(filepath.Join(logDir, "kokekokkor.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return io.Discard, func() {}
	}
	return f, func() { _ = f.Close() }
}

func runServe(args []string, stdout, stderr io.Writer, allowAutoTUI bool) int {
	fs := flag.NewFlagSet("kokekokkor serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		headless    bool
		trayMode    bool
		addr        string
		host        string
		port        int
		showVersion bool
	)
	fs.BoolVar(&headless, "headless", false, "run API-only without the admin dashboard")
	fs.BoolVar(&trayMode, "tray", false, "run in system tray mode")
	fs.StringVar(&addr, "addr", "", "listen address (overrides --host/--port and KOKEKOKKOR_ADDR)")
	fs.StringVar(&host, "host", "", "listen host combined with --port")
	fs.IntVar(&port, "port", defaultPort, "listen port")
	fs.BoolVar(&showVersion, "version", false, "print build version and exit")
	fs.Usage = func() {
		printUsage(stderr)
		fmt.Fprintln(stderr, "Serve flags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if showVersion {
		fmt.Fprintln(stdout, version.String())
		return 0
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration failed: %v\n", err)
		return 1
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["headless"] {
		cfg.Headless = headless
	}
	if set["addr"] {
		cfg.HTTP.Addr = addr
	} else if set["host"] || set["port"] {
		cfg.HTTP.Addr = listenAddr(cfg.HTTP.Addr, host, port, set["host"], set["port"])
	}

	if trayMode {
		return runInProcessTray(cfg, stdout, stderr)
	}
	if allowAutoTUI && !cfg.Headless && isInteractiveTTY() {
		return runInProcessTUI(cfg, stdout, stderr)
	}

	logger := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{}))
	info := version.Get()
	logger.Info("kokekokkor starting",
		"version", info.Version,
		"commit", info.Commit,
		"headless", cfg.Headless,
		"admin", config.LoadAdmin(cfg).Enabled,
		"addr", cfg.HTTP.Addr,
	)

	app, err := bootstrap.New(cfg, logger)
	if err != nil {
		logger.Error("bootstrap failed", "error", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := app.Run(ctx); err != nil {
		logger.Error("server stopped", "error", err)
		return 1
	}
	return 0
}

func runTUI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("kokekokkor tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		attachURL string
		addr      string
		host      string
		port      int
	)
	fs.StringVar(&attachURL, "attach", "", "base URL of a running gateway to attach to")
	fs.StringVar(&addr, "addr", "", "listen address when starting in-process")
	fs.StringVar(&host, "host", "", "listen host combined with --port")
	fs.IntVar(&port, "port", defaultPort, "listen port")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration failed: %v\n", err)
		return 1
	}
	if strings.TrimSpace(attachURL) != "" {
		token, err := usecase.ReadCLIToken(cfg.DataDir)
		if err != nil {
			fmt.Fprintf(stderr, "attach failed: %v\n", err)
			return 1
		}
		backend := tui.NewRemoteBackend(attachURL, token)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		_, err = tui.Run(ctx, tui.Options{
			Backend: backend,
			OpenWebUI: func(url string) {
				_ = tray.OpenBrowser(url)
			},
		})
		if err != nil {
			fmt.Fprintf(stderr, "tui error: %v\n", err)
			return 1
		}
		return 0
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["addr"] {
		cfg.HTTP.Addr = addr
	} else if set["host"] || set["port"] {
		cfg.HTTP.Addr = listenAddr(cfg.HTTP.Addr, host, port, set["host"], set["port"])
	}
	return runInProcessTUI(cfg, stdout, stderr)
}

func runTrayMode(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("kokekokkor tray", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		addr string
		host string
		port int
	)
	fs.StringVar(&addr, "addr", "", "listen address")
	fs.StringVar(&host, "host", "", "listen host combined with --port")
	fs.IntVar(&port, "port", defaultPort, "listen port")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration failed: %v\n", err)
		return 1
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["addr"] {
		cfg.HTTP.Addr = addr
	} else if set["host"] || set["port"] {
		cfg.HTTP.Addr = listenAddr(cfg.HTTP.Addr, host, port, set["host"], set["port"])
	}
	return runInProcessTray(cfg, stdout, stderr)
}

func parsePort(addr string) int {
	_, rawPort, err := net.SplitHostPort(addr)
	if err != nil {
		return defaultPort
	}
	p, err := strconv.Atoi(rawPort)
	if err != nil || p <= 0 {
		return defaultPort
	}
	return p
}

func buildTrayConfig(cfg config.Config, svc bootstrap.LocalServices, cancel context.CancelFunc) tray.Config {
	port := parsePort(cfg.HTTP.Addr)
	baseURL := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	exe, _ := os.Executable()
	return tray.Config{
		Port:           port,
		ExecutablePath: exe,
		AutostartArgs:  []string{"tray", "--addr", cfg.HTTP.Addr},
		InitialState:   tray.StateReady,
		Status: func() (bool, string) {
			ready := svc.Ready == nil || svc.Ready()
			if ready {
				return true, fmt.Sprintf("kokekokkor :%d — Ready", port)
			}
			return false, fmt.Sprintf("kokekokkor :%d — Not Ready", port)
		},
		OnOpenWebUI: func() {
			if svc.AdminEnabled {
				_ = tray.OpenBrowser(baseURL + "/admin")
			} else {
				_ = tray.OpenBrowser(baseURL + "/health/ready")
			}
		},
		OnReopenTUI: func() {
			if exe != "" {
				_ = tray.OpenTerminal(exe, "tui", "--attach", baseURL)
			}
		},
		OnQuit: cancel,
	}
}

func runInProcessTUI(cfg config.Config, stdout, stderr io.Writer) int {
	logOut, closeLog := openTUILogOutput(cfg.DataDir)
	defer closeLog()
	logger := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{}))

	app, err := bootstrap.New(cfg, logger)
	if err != nil {
		fmt.Fprintf(stderr, "bootstrap failed: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	appCtx, cancelApp := context.WithCancel(ctx)
	defer cancelApp()

	srvErrCh := make(chan error, 1)
	go func() {
		srvErrCh <- app.Run(appCtx)
	}()

	svc := app.Services()
	tuiDone := make(chan struct {
		res tui.RunResult
		err error
	}, 1)

	// Run Bubble Tea on a worker goroutine so the OS main thread stays free to
	// run AppKit's NSApplication loop if the user hides to tray on macOS.
	go func() {
		res, err := tui.Run(appCtx, tui.Options{
			Backend: tui.NewLocalBackend(svc),
			OpenWebUI: func(url string) {
				_ = tray.OpenBrowser(url)
			},
		})
		tuiDone <- struct {
			res tui.RunResult
			err error
		}{res: res, err: err}
	}()

	select {
	case srvErr := <-srvErrCh:
		cancelApp()
		<-tuiDone
		if srvErr != nil {
			fmt.Fprintf(stderr, "server stopped: %v\n", srvErr)
			return 1
		}
		return 0
	case out := <-tuiDone:
		if out.err != nil {
			cancelApp()
			<-srvErrCh
			fmt.Fprintf(stderr, "tui error: %v\n", out.err)
			return 1
		}
		if out.res.Action == tui.ActionHideToTray {
			if runtime.GOOS == "darwin" {
				// Keep the server and NSStatusItem alive inside the current Aqua session.
				signal.Ignore(syscall.SIGHUP)
				fmt.Fprintf(stdout, "kokekokkor is running in the menu bar (:%d). You can close this terminal.\n", parsePort(cfg.HTTP.Addr))
				if err := tray.Run(appCtx, buildTrayConfig(cfg, svc, cancelApp)); err != nil {
					fmt.Fprintf(stderr, "tray error: %v\n", err)
					cancelApp()
					<-srvErrCh
					return 1
				}
				cancelApp()
				<-srvErrCh
				return 0
			}
			// Windows/Linux: spawn a detached `kokekokkor tray` child so the shell returns.
			exe, err := os.Executable()
			if err != nil {
				fmt.Fprintf(stderr, "resolve executable: %v\n", err)
				cancelApp()
				<-srvErrCh
				return 1
			}
			cancelApp()
			<-srvErrCh
			cmd := exec.Command(exe, "tray", "--addr", cfg.HTTP.Addr)
			detachProcess(cmd)
			if err := cmd.Start(); err != nil {
				fmt.Fprintf(stderr, "start background tray: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "kokekokkor is running in the system tray (PID %d, :%d).\n", cmd.Process.Pid, parsePort(cfg.HTTP.Addr))
			return 0
		}
		cancelApp()
		if err := <-srvErrCh; err != nil {
			fmt.Fprintf(stderr, "server stopped: %v\n", err)
			return 1
		}
		return 0
	}
}

func runInProcessTray(cfg config.Config, stdout, stderr io.Writer) int {
	signal.Ignore(syscall.SIGHUP)
	logOut, closeLog := openTUILogOutput(cfg.DataDir)
	defer closeLog()
	logger := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{}))

	if !tray.Supported() {
		fmt.Fprintln(stderr, "system tray is not supported in this environment (missing GUI/D-Bus session)")
		return 1
	}

	app, err := bootstrap.New(cfg, logger)
	if err != nil {
		fmt.Fprintf(stderr, "bootstrap failed: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	appCtx, cancelApp := context.WithCancel(ctx)
	defer cancelApp()

	srvErrCh := make(chan error, 1)
	go func() {
		srvErrCh <- app.Run(appCtx)
	}()

	fmt.Fprintf(stdout, "kokekokkor tray started (:%d)\n", parsePort(cfg.HTTP.Addr))
	trayErr := tray.Run(appCtx, buildTrayConfig(cfg, app.Services(), cancelApp))
	cancelApp()
	srvErr := <-srvErrCh
	if trayErr != nil {
		fmt.Fprintf(stderr, "tray error: %v\n", trayErr)
		return 1
	}
	if srvErr != nil {
		fmt.Fprintf(stderr, "server stopped: %v\n", srvErr)
		return 1
	}
	return 0
}

// listenAddr merges --host/--port with the address already resolved from
// KOKEKOKKOR_ADDR so flags only override the component the operator supplied.
func listenAddr(current, host string, port int, hostSet, portSet bool) string {
	curHost, curPort, err := net.SplitHostPort(current)
	if err != nil {
		curHost, curPort = current, ""
	}
	if !hostSet {
		host = curHost
	}
	if !portSet {
		if parsed, parseErr := strconv.Atoi(curPort); parseErr == nil {
			port = parsed
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("kokekokkor status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		baseURL string
		host    string
		port    int
		asJSON  bool
		timeout time.Duration
	)
	fs.StringVar(&baseURL, "url", "", "base URL of a running gateway")
	fs.StringVar(&host, "host", "127.0.0.1", "gateway host")
	fs.IntVar(&port, "port", defaultPort, "gateway port")
	fs.BoolVar(&asJSON, "json", false, "print the health payload as JSON")
	fs.DurationVar(&timeout, "timeout", defaultStatusTO, "request timeout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if baseURL == "" {
		baseURL = "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	}
	baseURL = strings.TrimRight(baseURL, "/")

	client := &http.Client{Timeout: timeout}
	var report statusReport
	if _, err := fetchJSON(client, baseURL+"/health/version", &report.Version); err != nil {
		fmt.Fprintf(stderr, "status failed: %v\n", err)
		return 1
	}
	if _, err := fetchJSON(client, baseURL+"/health/ready", &report.Ready); err != nil {
		fmt.Fprintf(stderr, "status failed: %v\n", err)
		return 1
	}
	report.URL = baseURL

	if asJSON {
		body, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "encode status: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(body))
	} else {
		fmt.Fprintf(stdout, "url:        %s\n", report.URL)
		fmt.Fprintf(stdout, "version:    %s\n", report.Version.Version)
		fmt.Fprintf(stdout, "go:         %s\n", report.Version.GoVersion)
		if report.Version.Commit != "" {
			fmt.Fprintf(stdout, "commit:     %s\n", report.Version.Commit)
		}
		fmt.Fprintf(stdout, "ready:      %t\n", report.Ready.Status == "ready")
	}
	if report.Ready.Status != "ready" {
		return 1
	}
	return 0
}

type statusReport struct {
	URL     string `json:"url"`
	Version struct {
		Version   string `json:"version"`
		GoVersion string `json:"go_version"`
		Commit    string `json:"commit,omitempty"`
		Modified  bool   `json:"modified,omitempty"`
	} `json:"build"`
	Ready struct {
		Status string `json:"status"`
	} `json:"readiness"`
}

// fetchJSON decodes a health endpoint body. Non-2xx statuses still carry a
// JSON body (/health/ready answers 503 when unready), so the status code is
// returned instead of treated as an error; only transport and decode failures
// fail the probe.
func fetchJSON(client *http.Client, url string, target any) (int, error) {
	resp, err := client.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if err := json.Unmarshal(body, target); err != nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return resp.StatusCode, fmt.Errorf("%s returned %s", url, resp.Status)
		}
		return resp.StatusCode, fmt.Errorf("decode %s: %w", url, err)
	}
	return resp.StatusCode, nil
}

func runMITMCLI(args []string, stdout io.Writer) error {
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
		enc := json.NewEncoder(stdout)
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
			fmt.Fprintf(stdout, "installed Root CA: %s\n", certs.CertPath())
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
