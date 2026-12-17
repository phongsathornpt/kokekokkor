package usecase

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

// MITMService coordinates MITM certificate setup, hosts DNS toggling,
// per-tool model aliases, and listener lifecycle.
type MITMService struct {
	repo       MITMRepository
	certs      MITMCertManager
	platform   MITMPlatform
	controller MITMController
	enabled    bool

	mu      sync.RWMutex
	aliases map[entity.MITMTool]map[string]string
}

// NewMITMService constructs a MITMService and preloads persisted aliases.
func NewMITMService(ctx context.Context, enabled bool, repo MITMRepository, certs MITMCertManager, platform MITMPlatform, controller MITMController) (*MITMService, error) {
	svc := &MITMService{
		repo:       repo,
		certs:      certs,
		platform:   platform,
		controller: controller,
		enabled:    enabled,
		aliases:    make(map[entity.MITMTool]map[string]string),
	}
	if repo != nil {
		loaded, err := repo.LoadMITMAliases(ctx)
		if err != nil {
			return nil, err
		}
		svc.aliases = loaded
	}
	return svc, nil
}

// AliasesFor returns a copy of the configured alias map for tool.
func (s *MITMService) AliasesFor(tool entity.MITMTool) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.aliases[tool]
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// AllAliases returns a copy of all per-tool alias maps.
func (s *MITMService) AllAliases(ctx context.Context) (map[entity.MITMTool]map[string]string, error) {
	if s.repo != nil {
		loaded, err := s.repo.LoadMITMAliases(ctx)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.aliases = loaded
		s.mu.Unlock()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[entity.MITMTool]map[string]string, len(s.aliases))
	for tool, m := range s.aliases {
		cp := make(map[string]string, len(m))
		for k, v := range m {
			cp[k] = v
		}
		out[tool] = cp
	}
	return out, nil
}

// SetAliases validates, persists, and activates alias mappings for tool.
func (s *MITMService) SetAliases(ctx context.Context, tool entity.MITMTool, mappings map[string]string) error {
	if !tool.Valid() {
		return fmt.Errorf("invalid mitm tool %q", tool)
	}
	cleaned := make(map[string]string, len(mappings))
	for alias, target := range mappings {
		a := strings.TrimSpace(alias)
		t := strings.TrimSpace(target)
		if a == "" || t == "" {
			continue
		}
		cleaned[a] = t
	}
	if s.repo != nil {
		if err := s.repo.SetMITMAliases(ctx, tool, cleaned); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.aliases[tool] = cleaned
	s.mu.Unlock()
	return nil
}

// Status returns the current MITM server, certificate, and DNS status.
func (s *MITMService) Status(_ context.Context) entity.MITMStatus {
	st := entity.MITMStatus{
		Enabled:   s.enabled,
		DNSStatus: make(map[entity.MITMTool]bool),
	}
	if s.controller != nil {
		st.Running = s.controller.Running()
		st.ListenAddr = s.controller.ListenAddr()
	}
	if s.certs != nil {
		st.CertPath = s.certs.CertPath()
		st.CertExists = s.certs.CertExists()
	}
	if s.platform != nil {
		st.IsAdmin = s.platform.IsAdmin()
		st.DNSStatus = s.platform.CheckHosts()
		if st.CertExists {
			st.CertTrusted = s.platform.CheckCertTrusted(st.CertPath)
		}
	}
	return st
}

// TrustCert ensures a Root CA exists and installs it into the OS trust store.
func (s *MITMService) TrustCert(_ context.Context) error {
	if s.certs == nil || s.platform == nil {
		return fmt.Errorf("mitm certificate or platform adapter not configured")
	}
	if _, err := s.certs.EnsureRootCA(); err != nil {
		return err
	}
	return s.platform.InstallCert(s.certs.CertPath())
}

// Start ensures the Root CA, trusts it if privileged, and starts the MITM listener.
func (s *MITMService) Start(ctx context.Context) error {
	if s.controller == nil {
		return fmt.Errorf("mitm controller is not configured")
	}
	if s.controller.Running() {
		return nil
	}
	if s.certs != nil {
		regenerated, err := s.certs.EnsureRootCA()
		if err != nil {
			return err
		}
		if s.platform != nil {
			certPath := s.certs.CertPath()
			if (regenerated || !s.platform.CheckCertTrusted(certPath)) && s.platform.IsAdmin() {
				if err := s.platform.InstallCert(certPath); err != nil {
					return err
				}
			}
			s.platform.SetNodeExtraCACerts(certPath)
		}
	}
	return s.controller.Start(ctx)
}

// Stop removes all managed hosts entries and stops the MITM listener.
func (s *MITMService) Stop(ctx context.Context) error {
	wasRunning := s.controller != nil && s.controller.Running()
	if wasRunning && s.platform != nil {
		_ = s.platform.DisableAllHosts()
		s.platform.UnsetNodeExtraCACerts()
	}
	if wasRunning {
		return s.controller.Stop(ctx)
	}
	return nil
}

// EnableToolDNS adds hosts entries for tool (requires running MITM server).
func (s *MITMService) EnableToolDNS(ctx context.Context, tool entity.MITMTool) error {
	if !tool.Valid() {
		return fmt.Errorf("invalid mitm tool %q", tool)
	}
	if s.controller == nil || !s.controller.Running() {
		return fmt.Errorf("MITM server is not running; start it before enabling DNS")
	}
	if s.platform == nil {
		return fmt.Errorf("mitm platform adapter not configured")
	}
	if err := s.platform.EnableHosts(tool); err != nil {
		return err
	}
	if s.repo != nil {
		return s.repo.SetMITMDNS(ctx, tool, true)
	}
	return nil
}

// DisableToolDNS removes hosts entries for tool.
func (s *MITMService) DisableToolDNS(ctx context.Context, tool entity.MITMTool) error {
	if !tool.Valid() {
		return fmt.Errorf("invalid mitm tool %q", tool)
	}
	if s.platform == nil {
		return fmt.Errorf("mitm platform adapter not configured")
	}
	if err := s.platform.DisableHosts(tool); err != nil {
		return err
	}
	if s.repo != nil {
		return s.repo.SetMITMDNS(ctx, tool, false)
	}
	return nil
}

// Tools returns the metadata for all supported MITM tools.
func (s *MITMService) Tools() []entity.MITMToolInfo {
	return domainmitm.AllTools()
}
