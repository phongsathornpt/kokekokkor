package usecase

import (
	"context"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

// MITMRepository persists MITM alias mappings and per-tool DNS flags.
type MITMRepository interface {
	LoadMITMAliases(context.Context) (map[entity.MITMTool]map[string]string, error)
	SetMITMAliases(context.Context, entity.MITMTool, map[string]string) error
	LoadMITMDNS(context.Context) (map[entity.MITMTool]bool, error)
	SetMITMDNS(context.Context, entity.MITMTool, bool) error
}

// MITMCertManager manages the MITM Root CA on disk.
type MITMCertManager interface {
	CertPath() string
	CertExists() bool
	IsExpired() bool
	EnsureRootCA() (bool, error)
}

// MITMPlatform abstracts OS trust-store and hosts-file operations.
type MITMPlatform interface {
	IsAdmin() bool
	CheckHosts() map[entity.MITMTool]bool
	EnableHosts(entity.MITMTool) error
	DisableHosts(entity.MITMTool) error
	DisableAllHosts() error
	CheckCertTrusted(certPath string) bool
	InstallCert(certPath string) error
	UninstallCert(certPath string) error
	SetNodeExtraCACerts(certPath string)
	UnsetNodeExtraCACerts()
}

// MITMController controls the lifecycle of the MITM TLS listener.
type MITMController interface {
	Running() bool
	ListenAddr() string
	Start(context.Context) error
	Stop(context.Context) error
}
