//go:build linux

package mitm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

type linuxCertConfig struct {
	dir string
	cmd string
}

var linuxCertPaths = []linuxCertConfig{
	{dir: "/usr/local/share/ca-certificates", cmd: "update-ca-certificates"},
	{dir: "/etc/ca-certificates/trust-source/anchors", cmd: "update-ca-trust"},
	{dir: "/etc/pki/ca-trust/source/anchors", cmd: "update-ca-trust"},
	{dir: "/etc/pki/trust/anchors", cmd: "update-ca-certificates"},
}

func detectLinuxCertConfig() linuxCertConfig {
	for _, cfg := range linuxCertPaths {
		if info, err := os.Stat(cfg.dir); err == nil && info.IsDir() {
			return cfg
		}
	}
	return linuxCertPaths[0]
}

// DefaultDataDir returns the default per-user data directory on Linux.
func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".kokekokkor"
	}
	return filepath.Join(home, ".kokekokkor")
}

// HostsFilePath returns /etc/hosts on Linux.
func HostsFilePath() string { return "/etc/hosts" }

// IsAdmin reports whether the process is running as root.
func IsAdmin() bool { return os.Geteuid() == 0 }

// CheckCertTrusted reports whether the Root CA is installed in the Linux trust store.
func CheckCertTrusted(certPath string) bool {
	cfg := detectLinuxCertConfig()
	_, err := os.Stat(filepath.Join(cfg.dir, "kokekokkor-root-ca.crt"))
	return err == nil
}

// InstallCert installs certPath into the Linux system trust store.
func InstallCert(certPath string) error {
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return fmt.Errorf("read cert %q: %w", certPath, err)
	}
	cfg := detectLinuxCertConfig()
	dest := filepath.Join(cfg.dir, "kokekokkor-root-ca.crt")
	if err := os.WriteFile(dest, raw, 0o644); err != nil {
		return fmt.Errorf("write linux trust cert %q: %w", dest, err)
	}
	if out, err := exec.Command(cfg.cmd).CombinedOutput(); err != nil {
		return fmt.Errorf("run %s: %w (%s)", cfg.cmd, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UninstallCert removes the Root CA from the Linux system trust store.
func UninstallCert(_ string) error {
	cfg := detectLinuxCertConfig()
	dest := filepath.Join(cfg.dir, "kokekokkor-root-ca.crt")
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove linux trust cert %q: %w", dest, err)
	}
	_ = exec.Command(cfg.cmd).Run()
	return nil
}

// FlushDNS flushes systemd-resolved caches if available.
func FlushDNS() error {
	_ = exec.Command("resolvectl", "flush-caches").Run()
	return nil
}

// SetNodeExtraCACerts is a no-op on Linux.
func SetNodeExtraCACerts(string) {}

// UnsetNodeExtraCACerts is a no-op on Linux.
func UnsetNodeExtraCACerts() {}

// PlatformAdapter implements OS-level operations for MITM.
type PlatformAdapter struct{}

func (PlatformAdapter) IsAdmin() bool         { return IsAdmin() }
func (PlatformAdapter) HostsFilePath() string { return HostsFilePath() }
func (PlatformAdapter) CheckHosts() map[domainmitm.Tool]bool {
	return CheckHostsStatus(HostsFilePath())
}
func (PlatformAdapter) EnableHosts(tool domainmitm.Tool) error {
	_, err := AddHostsEntries(HostsFilePath(), tool)
	if err != nil {
		return err
	}
	return FlushDNS()
}
func (PlatformAdapter) DisableHosts(tool domainmitm.Tool) error {
	_, err := RemoveHostsEntries(HostsFilePath(), tool)
	if err != nil {
		return err
	}
	return FlushDNS()
}
func (PlatformAdapter) DisableAllHosts() error {
	_, err := RemoveAllHostsEntries(HostsFilePath())
	if err != nil {
		return err
	}
	return FlushDNS()
}
func (PlatformAdapter) CheckCertTrusted(certPath string) bool { return CheckCertTrusted(certPath) }
func (PlatformAdapter) InstallCert(certPath string) error     { return InstallCert(certPath) }
func (PlatformAdapter) UninstallCert(certPath string) error   { return UninstallCert(certPath) }
func (PlatformAdapter) SetNodeExtraCACerts(certPath string)   { SetNodeExtraCACerts(certPath) }
func (PlatformAdapter) UnsetNodeExtraCACerts()                { UnsetNodeExtraCACerts() }
