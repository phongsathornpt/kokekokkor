package tray

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// IconState selects the tray icon appearance on platforms with color icons.
type IconState int

const (
	StateReady IconState = iota
	StateError
)

// Config configures the native system tray menu and callbacks.
type Config struct {
	Port            int
	Status          func() (ready bool, label string)
	OnOpenWebUI     func()
	OnReopenTUI     func()
	OnQuit          func()
	ExecutablePath  string
	AutostartArgs   []string
	InitialState    IconState
	StatusPollEvery int // seconds; 0 defaults to 2
}

// Run starts the platform system tray on the current goroutine and blocks
// until ctx is cancelled or the user selects Quit.
//
// On macOS, Run MUST be called from the OS main thread (runtime.LockOSThread).
func Run(ctx context.Context, cfg Config) error {
	if cfg.StatusPollEvery <= 0 {
		cfg.StatusPollEvery = 2
	}
	return runPlatformTray(ctx, cfg)
}

// Supported reports whether the current OS/environment can display a tray icon.
func Supported() bool {
	return platformTraySupported()
}

// OpenBrowser opens url in the user's default browser without blocking.
func OpenBrowser(url string) error {
	url = strings.TrimSpace(url)
	if url == "" {
		return fmt.Errorf("empty URL")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// OpenTerminal opens a new OS terminal window running exe with args (used by
// the tray's "Reopen TUI" action).
func OpenTerminal(exe string, args ...string) error {
	if strings.TrimSpace(exe) == "" {
		return fmt.Errorf("executable path is required")
	}
	switch runtime.GOOS {
	case "darwin":
		parts := make([]string, 0, len(args)+1)
		parts = append(parts, shellQuote(exe))
		for _, a := range args {
			parts = append(parts, shellQuote(a))
		}
		cmdline := strings.Join(parts, " ")
		script := fmt.Sprintf(`tell application "Terminal"
	activate
	do script %q
end tell`, cmdline)
		return exec.Command("osascript", "-e", script).Start()
	case "windows":
		cmdArgs := append([]string{"/c", "start", "", exe}, args...)
		return exec.Command("cmd", cmdArgs...).Start()
	default:
		candidates := []struct {
			bin  string
			args []string
		}{
			{"x-terminal-emulator", append([]string{"-e", exe}, args...)},
			{"gnome-terminal", append([]string{"--", exe}, args...)},
			{"konsole", append([]string{"-e", exe}, args...)},
			{"alacritty", append([]string{"-e", exe}, args...)},
			{"kitty", append([]string{exe}, args...)},
			{"xterm", append([]string{"-e", exe}, args...)},
		}
		for _, c := range candidates {
			if _, err := exec.LookPath(c.bin); err == nil {
				return exec.Command(c.bin, c.args...).Start()
			}
		}
		return fmt.Errorf("no supported terminal emulator found")
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
