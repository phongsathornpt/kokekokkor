package shared

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestComponentsRenderUtilities(t *testing.T) {
	var buf bytes.Buffer
	if err := Button("primary", "flex-1").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{`type="submit"`, "inline-flex", "flex-1", "bg-gradient-to-b"} {
		if !strings.Contains(html, want) {
			t.Errorf("button missing %q in %s", want, html)
		}
	}

	buf.Reset()
	if err := Dot("ok", "ml-auto").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(got, "bg-[var(--ctp-green-ink)]") || !strings.Contains(got, "ml-auto") {
		t.Errorf("dot = %s", got)
	}

	buf.Reset()
	if err := MutationErrorBanner("invalid_request", "bad url").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{`class="alert`, `data-error-code="invalid_request"`, "bad url", `aria-label="Dismiss notification"`} {
		if !strings.Contains(got, want) {
			t.Errorf("mutation error missing %q", want)
		}
	}
}

func TestCopyButtonRendersDataAndLabel(t *testing.T) {
	var buf bytes.Buffer
	if err := CopyButton("https://api.example.com", "Copy base URL").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	for _, want := range []string{`type="button"`, `data-copy="https://api.example.com"`, `aria-label="Copy base URL"`, ">Copy</button>"} {
		if !strings.Contains(got, want) {
			t.Errorf("copy button missing %q in %s", want, got)
		}
	}
}

func TestIconIsDecorative(t *testing.T) {
	var buf bytes.Buffer
	if err := IconLogo("h-5 w-5").Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, `aria-hidden="true"`) || !strings.Contains(got, `class="h-5 w-5"`) {
		t.Errorf("icon = %s", got)
	}
}
