//go:build linux

package tray

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func linuxDesktopPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "autostart", "kokekokkor.desktop"), nil
}

func isAutoStartEnabledPlatform() bool {
	p, err := linuxDesktopPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func enableAutoStartPlatform(exe string, args []string) error {
	p, err := linuxDesktopPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"tray"}
	}
	cmd := strings.Join(append([]string{exe}, args...), " ")
	content := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=kokekokkor
Comment=Transparent LLM Gateway
Exec=%s
Hidden=false
NoDisplay=false
X-GNOME-Autostart-enabled=true
`, cmd)
	return os.WriteFile(p, []byte(content), 0o644)
}

func disableAutoStartPlatform() error {
	p, err := linuxDesktopPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
