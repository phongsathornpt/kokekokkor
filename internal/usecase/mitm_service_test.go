package usecase

import (
	"context"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/domain/entity"
)

type fakeMITMRepo struct {
	aliases map[entity.MITMTool]map[string]string
	dns     map[entity.MITMTool]bool
}

func (f *fakeMITMRepo) LoadMITMAliases(context.Context) (map[entity.MITMTool]map[string]string, error) {
	return f.aliases, nil
}
func (f *fakeMITMRepo) SetMITMAliases(_ context.Context, tool entity.MITMTool, m map[string]string) error {
	f.aliases[tool] = m
	return nil
}
func (f *fakeMITMRepo) LoadMITMDNS(context.Context) (map[entity.MITMTool]bool, error) {
	return f.dns, nil
}
func (f *fakeMITMRepo) SetMITMDNS(_ context.Context, tool entity.MITMTool, enabled bool) error {
	f.dns[tool] = enabled
	return nil
}

type fakeMITMCerts struct{ exists bool }

func (f *fakeMITMCerts) CertPath() string { return "/tmp/rootCA.crt" }
func (f *fakeMITMCerts) CertExists() bool { return f.exists }
func (f *fakeMITMCerts) IsExpired() bool  { return !f.exists }
func (f *fakeMITMCerts) EnsureRootCA() (bool, error) {
	f.exists = true
	return true, nil
}

type fakeMITMPlatform struct {
	admin   bool
	trusted bool
	hosts   map[entity.MITMTool]bool
}

func (f *fakeMITMPlatform) IsAdmin() bool { return f.admin }
func (f *fakeMITMPlatform) CheckHosts() map[entity.MITMTool]bool {
	return f.hosts
}
func (f *fakeMITMPlatform) EnableHosts(t entity.MITMTool) error  { f.hosts[t] = true; return nil }
func (f *fakeMITMPlatform) DisableHosts(t entity.MITMTool) error { f.hosts[t] = false; return nil }
func (f *fakeMITMPlatform) DisableAllHosts() error {
	for k := range f.hosts {
		f.hosts[k] = false
	}
	return nil
}
func (f *fakeMITMPlatform) CheckCertTrusted(string) bool { return f.trusted }
func (f *fakeMITMPlatform) InstallCert(string) error     { f.trusted = true; return nil }
func (f *fakeMITMPlatform) UninstallCert(string) error   { f.trusted = false; return nil }
func (f *fakeMITMPlatform) SetNodeExtraCACerts(string)   {}
func (f *fakeMITMPlatform) UnsetNodeExtraCACerts()       {}

type fakeMITMController struct{ running bool }

func (f *fakeMITMController) Running() bool               { return f.running }
func (f *fakeMITMController) ListenAddr() string          { return "127.0.0.1:443" }
func (f *fakeMITMController) Start(context.Context) error { f.running = true; return nil }
func (f *fakeMITMController) Stop(context.Context) error  { f.running = false; return nil }

func TestMITMServiceLifecycleAndAliases(t *testing.T) {
	ctx := context.Background()
	repo := &fakeMITMRepo{
		aliases: map[entity.MITMTool]map[string]string{},
		dns:     map[entity.MITMTool]bool{},
	}
	certs := &fakeMITMCerts{}
	plat := &fakeMITMPlatform{admin: true, hosts: map[entity.MITMTool]bool{}}
	ctrl := &fakeMITMController{}

	svc, err := NewMITMService(ctx, true, repo, certs, plat, ctrl)
	if err != nil {
		t.Fatalf("NewMITMService: %v", err)
	}

	// Enabling DNS before Start must fail.
	if err := svc.EnableToolDNS(ctx, "copilot"); err == nil {
		t.Fatal("expected EnableToolDNS before Start to fail")
	}

	if err := svc.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := svc.EnableToolDNS(ctx, "copilot"); err != nil {
		t.Fatalf("EnableToolDNS: %v", err)
	}
	if err := svc.SetAliases(ctx, "copilot", map[string]string{"gpt-4o": "route-a", "blank": " "}); err != nil {
		t.Fatalf("SetAliases: %v", err)
	}
	if got := svc.AliasesFor("copilot")["gpt-4o"]; got != "route-a" {
		t.Fatalf("AliasesFor = %q, want route-a", got)
	}

	st := svc.Status(ctx)
	if !st.Running || !st.CertExists || !st.CertTrusted || !st.DNSStatus["copilot"] {
		t.Fatalf("unexpected status: %+v", st)
	}

	if err := svc.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if ctrl.running || plat.hosts["copilot"] {
		t.Fatal("expected Stop to stop controller and clear hosts")
	}
}
