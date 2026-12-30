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

func TestThemeClassHelpersAvoidConflictsAndHardcodedRGB(t *testing.T) {
	if strings.Contains(BrandMarkClass, "rgba(") || strings.Contains(BodyClass, "rgba(") {
		t.Errorf("shared theme classes must use CSS variables instead of hardcoded rgba: brand=%q body=%q", BrandMarkClass, BodyClass)
	}

	pill := PillClass("border-[var(--ctp-green)]/25 bg-[var(--ctp-green)]/10 text-[var(--ctp-green-ink)]")
	for _, unwanted := range []string{"border-[var(--ctp-surface0)]", "bg-[var(--ctp-mantle)]/85", "text-[var(--ctp-subtext1)]"} {
		if strings.Contains(pill, unwanted) {
			t.Errorf("PillClass kept conflicting default %q in %q", unwanted, pill)
		}
	}

	input := FieldInputClass("bg-[var(--ctp-crust)]/55")
	if strings.Count(input, "bg-[var(--ctp-crust)]") != 1 {
		t.Errorf("FieldInputClass emitted duplicate bg class: %q", input)
	}

	empty := EmptyStateClasses("border-[var(--ctp-surface1)]/80 bg-[var(--ctp-base)]/40")
	if strings.Contains(empty, "border-[var(--ctp-border-control)]") {
		t.Errorf("EmptyStateClasses kept conflicting border class: %q", empty)
	}

	count := NavCountClass(true, true)
	if strings.Contains(count, "text-[var(--ctp-lavender-ink)]") || !strings.Contains(count, "text-[var(--ctp-green-ink)]") {
		t.Errorf("NavCountClass(true, true) = %q", count)
	}
}
