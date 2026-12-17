package diagnostics

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderDiagnostics(t *testing.T, data model.DiagnosticsData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render diagnostics: %v", err)
	}
	return buf.String()
}

func TestDiagnosticsPageRendersRuntimeAndDumps(t *testing.T) {
	html := renderDiagnostics(t, model.DiagnosticsData{
		BuildVersion:        "v1.2.3",
		GoVersion:           "go1.27",
		Editable:            true,
		CredentialEditable:  true,
		MITMListenAddr:      "127.0.0.1:443",
		MITMIsAdmin:         true,
		MITMCertPath:        "/tmp/rootCA.crt",
		MITMCertFingerprint: "ABCDEF",
		Dumps:               []model.MITMDumpView{{Name: "dump-1.json", Size: 12, Preview: "{}"}},
	})
	for _, want := range []string{
		`>Diagnostics</h1>`,
		`Gateway Runtime`,
		`v1.2.3`,
		`go1.27`,
		`SQLite writable`,
		`AES-GCM-256 enabled`,
		`MITM Certificate &amp; Privilege`,
		`/tmp/rootCA.crt`,
		`ABCDEF`,
		`dump-1.json`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("diagnostics page missing %q", want)
		}
	}
}

func TestDiagnosticsPageEmptyDumps(t *testing.T) {
	html := renderDiagnostics(t, model.DiagnosticsData{BuildVersion: "devel", GoVersion: "go1.27"})
	for _, want := range []string{"No MITM debug dump files found.", "not generated"} {
		if !strings.Contains(html, want) {
			t.Errorf("empty diagnostics missing %q", want)
		}
	}
}
