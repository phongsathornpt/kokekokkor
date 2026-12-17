package login

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func renderPage(t *testing.T, data model.LoginData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render login: %v", err)
	}
	return buf.String()
}

func TestLoginPageRendersFormAndError(t *testing.T) {
	html := renderPage(t, model.LoginData{Message: "invalid password"})
	for _, want := range []string{
		`<title>kokekokkor admin login</title>`,
		`/admin/assets/tailwind.browser.min.js`,
		`<form method="post" action="/admin/login"`,
		`type="password" name="password"`,
		`class="error`,
		`invalid password`,
		`Sign in`,
		`Gateway administration`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("login page missing %q", want)
		}
	}
	clean := renderPage(t, model.LoginData{})
	if strings.Contains(clean, "class=\"error") {
		t.Error("login page without a message should not render the error block")
	}
}
