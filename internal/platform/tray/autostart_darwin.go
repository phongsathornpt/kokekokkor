//go:build darwin

package tray

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const macOSAgentLabel = "com.kokekokkor.autostart"

func macOSPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", macOSAgentLabel+".plist"), nil
}

// isAgentSelfMacOS avoids killing ourselves via `launchctl unload` when the
// user clicks "Disable Auto-start" from a tray instance launched by launchd.
func isAgentSelfMacOS() bool {
	out, err := exec.Command("launchctl", "list", macOSAgentLabel).Output()
	if err != nil {
		return false
	}
	target := strconv.Itoa(os.Getpid())
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, `"PID"`) && strings.Contains(line, target) {
			return true
		}
	}
	return false
}

func isAutoStartEnabledPlatform() bool {
	plist, err := macOSPlistPath()
	if err != nil {
		return false
	}
	if _, err := os.Stat(plist); err != nil {
		return false
	}
	return exec.Command("launchctl", "list", macOSAgentLabel).Run() == nil
}

func enableAutoStartPlatform(exe string, args []string) error {
	plist, err := macOSPlistPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"tray"}
	}
	var argXML strings.Builder
	fmt.Fprintf(&argXML, "        <string>%s</string>\n", xmlEscape(exe))
	for _, a := range args {
		fmt.Fprintf(&argXML, "        <string>%s</string>\n", xmlEscape(a))
	}
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
%s    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <false/>
    <key>StandardOutPath</key>
    <string>/tmp/kokekokkor.log</string>
    <key>StandardErrorPath</key>
    <string>/tmp/kokekokkor.error.log</string>
</dict>
</plist>
`, macOSAgentLabel, argXML.String())
	if err := os.WriteFile(plist, []byte(content), 0o644); err != nil {
		return err
	}
	if isAgentSelfMacOS() {
		return nil
	}
	_ = exec.Command("launchctl", "unload", plist).Run()
	_ = exec.Command("launchctl", "load", "-w", plist).Run()
	return nil
}

func disableAutoStartPlatform() error {
	plist, err := macOSPlistPath()
	if err != nil {
		return err
	}
	if !isAgentSelfMacOS() {
		_ = exec.Command("launchctl", "unload", plist).Run()
	}
	if err := os.Remove(plist); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
