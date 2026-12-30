//go:build windows

package tray

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func windowsStartupPath() (string, error) {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return "", fmt.Errorf("APPDATA is not set")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "kokekokkor.vbs"), nil
}

func isAutoStartEnabledPlatform() bool {
	p, err := windowsStartupPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func enableAutoStartPlatform(exe string, args []string) error {
	p, err := windowsStartupPath()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"tray"}
	}
	quotedArgs := strings.Join(args, " ")
	content := fmt.Sprintf("Set WshShell = CreateObject(\"WScript.Shell\")\r\nWshShell.Run \"\"\"%s\"\" %s\", 0, False\r\n", exe, quotedArgs)
	return os.WriteFile(p, []byte(content), 0o644)
}

func disableAutoStartPlatform() error {
	p, err := windowsStartupPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
