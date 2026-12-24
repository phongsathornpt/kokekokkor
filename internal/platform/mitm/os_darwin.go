//go:build darwin

package mitm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/security/mitmcert"
)

// DefaultDataDir returns the default per-user data directory on macOS.
func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".kokekokkor"
	}
	return filepath.Join(home, ".kokekokkor")
}

// HostsFilePath returns the system hosts file path on macOS.
func HostsFilePath() string { return "/etc/hosts" }

// IsAdmin reports whether the process is running as root.
func IsAdmin() bool { return os.Geteuid() == 0 }

// CheckCertTrusted reports whether the Root CA at certPath is installed and
// trusted in the macOS System Keychain.
func CheckCertTrusted(certPath string) bool {
	fp, err := mitmcert.NewManager(filepath.Dir(certPath)).SHA1Fingerprint()
	if err != nil {
		return false
	}
	out, err := exec.Command("security", "find-certificate", "-a", "-c", mitmcert.RootCACommonName, "-Z", "/Library/Keychains/System.keychain").Output()
	if err != nil {
		return false
	}
	if !containsSHA1Hash(string(out), fp) {
		return false
	}
	return exec.Command("security", "verify-cert", "-c", certPath, "-p", "ssl", "-k", "/Library/Keychains/System.keychain").Run() == nil
}

// InstallCert installs certPath into the macOS System Keychain as a trusted root.
func containsSHA1Hash(output, fp string) bool {
	upper := strings.ToUpper(output)
	target := strings.ToUpper(fp)
	const prefix = "SHA-1 HASH:"
	for {
		idx := strings.Index(upper, prefix)
		if idx < 0 {
			return false
		}
		rest := strings.TrimLeft(upper[idx+len(prefix):], " \t")
		if strings.HasPrefix(rest, target) {
			return true
		}
		upper = rest
	}
}

func InstallCert(certPath string) error {
	if CheckCertTrusted(certPath) {
		return nil
	}
	_ = exec.Command("security", "delete-certificate", "-c", mitmcert.RootCACommonName, "/Library/Keychains/System.keychain").Run()
	if out, err := exec.Command("security", "add-trusted-cert", "-d", "-r", "trustRoot", "-k", "/Library/Keychains/System.keychain", certPath).CombinedOutput(); err != nil {
		return fmt.Errorf("install cert to macOS System Keychain: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UninstallCert removes certPath from the macOS System Keychain.
func UninstallCert(certPath string) error {
	fp, err := mitmcert.NewManager(filepath.Dir(certPath)).SHA1Fingerprint()
	if err != nil {
		return nil
	}
	if out, err := exec.Command("security", "delete-certificate", "-Z", fp, "/Library/Keychains/System.keychain").CombinedOutput(); err != nil {
		return fmt.Errorf("uninstall cert from macOS System Keychain: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FlushDNS flushes the macOS DNS resolver cache.
func FlushDNS() error {
	_ = exec.Command("dscacheutil", "-flushcache").Run()
	_ = exec.Command("killall", "-HUP", "mDNSResponder").Run()
	return nil
}

// SetNodeExtraCACerts sets NODE_EXTRA_CA_CERTS in launchd so GUI/Electron apps
// (such as Antigravity IDE) trust the MITM Root CA.
func SetNodeExtraCACerts(certPath string) {
	_ = exec.Command("launchctl", "setenv", "NODE_EXTRA_CA_CERTS", certPath).Run()
}

// UnsetNodeExtraCACerts clears NODE_EXTRA_CA_CERTS from launchd.
func UnsetNodeExtraCACerts() {
	_ = exec.Command("launchctl", "unsetenv", "NODE_EXTRA_CA_CERTS").Run()
}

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
