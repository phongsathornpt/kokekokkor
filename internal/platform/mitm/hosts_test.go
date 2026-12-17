package mitm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

func TestHostsAddRemoveAndIdempotency(t *testing.T) {
	hostsPath := filepath.Join(t.TempDir(), "hosts")
	initial := "127.0.0.1 localhost\n::1 localhost\n"
	if err := os.WriteFile(hostsPath, []byte(initial), 0o644); err != nil {
		t.Fatalf("write initial hosts: %v", err)
	}

	changed, err := AddHostsEntries(hostsPath, domainmitm.ToolCopilot)
	if err != nil || !changed {
		t.Fatalf("AddHostsEntries(copilot) = (%v, %v), want (true, nil)", changed, err)
	}
	changed2, err := AddHostsEntries(hostsPath, domainmitm.ToolCopilot)
	if err != nil || changed2 {
		t.Fatalf("second AddHostsEntries(copilot) = (%v, %v), want (false, nil)", changed2, err)
	}

	status := CheckHostsStatus(hostsPath)
	if !status[domainmitm.ToolCopilot] {
		t.Fatal("expected copilot hosts to be active")
	}
	if status[domainmitm.ToolAntigravity] {
		t.Fatal("expected antigravity hosts to be inactive")
	}

	removed, err := RemoveHostsEntries(hostsPath, domainmitm.ToolCopilot)
	if err != nil || !removed {
		t.Fatalf("RemoveHostsEntries(copilot) = (%v, %v), want (true, nil)", removed, err)
	}
	raw, _ := os.ReadFile(hostsPath)
	if strings.TrimSpace(string(raw)) != strings.TrimSpace(initial) {
		t.Fatalf("hosts content after remove = %q, want %q", string(raw), initial)
	}
}
