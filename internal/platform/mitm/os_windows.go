//go:build windows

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

// DefaultDataDir returns the default per-user data directory on Windows.
func DefaultDataDir() string {
	if appData := os.Getenv("APPDATA"); appData != "" {
		return filepath.Join(appData, "kokekokkor")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".kokekokkor"
	}
	return filepath.Join(home, "AppData", "Roaming", "kokekokkor")
}

// HostsFilePath returns the Windows hosts file path.
func HostsFilePath() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "drivers", "etc", "hosts")
}

// IsAdmin reports whether the process has Windows Administrator privileges.
func IsAdmin() bool {
	return exec.Command("net", "session").Run() == nil
}

// CheckCertTrusted reports whether certPath is installed in the Windows Root store.
func CheckCertTrusted(certPath string) bool {
	fp, err := mitmcert.NewManager(filepath.Dir(certPath)).SHA1Fingerprint()
	if err != nil {
		return false
	}
	return exec.Command("certutil", "-store", "Root", fp).Run() == nil
}

// InstallCert installs certPath into the Windows Root certificate store.
func InstallCert(certPath string) error {
	if CheckCertTrusted(certPath) {
		return nil
	}
	_ = exec.Command("certutil", "-delstore", "Root", mitmcert.RootCACommonName).Run()
	if out, err := exec.Command("certutil", "-addstore", "Root", certPath).CombinedOutput(); err != nil {
		return fmt.Errorf("install cert to Windows Root store: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// UninstallCert removes the Root CA from the Windows Root certificate store.
func UninstallCert(_ string) error {
	if out, err := exec.Command("certutil", "-delstore", "Root", mitmcert.RootCACommonName).CombinedOutput(); err != nil {
		return fmt.Errorf("uninstall cert from Windows Root store: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FlushDNS flushes the Windows DNS client resolver cache.
func FlushDNS() error {
	_ = exec.Command("ipconfig", "/flushdns").Run()
	return nil
}

// SetNodeExtraCACerts sets NODE_EXTRA_CA_CERTS in user environment on Windows.
func SetNodeExtraCACerts(certPath string) {
	_ = exec.Command("setx", "NODE_EXTRA_CA_CERTS", certPath).Run()
}

// UnsetNodeExtraCACerts removes NODE_EXTRA_CA_CERTS from user environment on Windows.
func UnsetNodeExtraCACerts() {
	_ = exec.Command("reg", "delete", `HKCU\Environment`, "/F", "/V", "NODE_EXTRA_CA_CERTS").Run()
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
