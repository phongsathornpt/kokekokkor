package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestFlatCleanArch enforces router -> handler -> usecase -> repository ->
// domain/entity+domain/dto layering without importing go list output.
func TestFlatCleanArch(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve archtest source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(self), "../.."))
	pkgs := map[string]string{
		"internal/router":        "router",
		"internal/handler":       "handler",
		"internal/usecase":       "usecase",
		"internal/repository":    "repository",
		"internal/domain/dto":    "dto",
		"internal/domain/entity": "entity",
	}
	imports := map[string][]string{}
	files := map[string][]string{}
	for dir := range pkgs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			path := filepath.Join(root, dir, entry.Name())
			files[dir] = append(files[dir], path)
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			for _, imp := range file.Imports {
				raw := strings.Trim(imp.Path.Value, "\"")
				imports[dir] = append(imports[dir], raw)
			}
		}
	}

	mustNotImport := map[string][]string{
		"internal/router":        {"internal/usecase", "internal/repository", "internal/domain/"},
		"internal/handler":       {"internal/usecase", "internal/repository"},
		"internal/usecase":       {"internal/handler", "internal/router", "net/http", "github.com/gofiber/"},
		"internal/repository":    {"internal/handler", "internal/router", "internal/usecase", "net/http"},
		"internal/domain/entity": {"internal/handler", "internal/router", "internal/usecase", "internal/repository", "internal/application", "internal/transport", "internal/protocol"},
		"internal/domain/dto":    {"internal/handler", "internal/router", "internal/usecase", "internal/repository", "internal/application", "internal/transport", "internal/protocol"},
	}
	for dir, forbidden := range mustNotImport {
		for _, imp := range imports[dir] {
			if !strings.HasPrefix(imp, "github.com/phongsathornpt/kokekokkor/") {
				if dir == "internal/usecase" && imp == "net/http" {
					t.Errorf("usecase layer imports net/http; keep HTTP in handler/router/transport")
				}
				continue
			}
			for _, prefix := range forbidden {
				if strings.Contains(imp, prefix) {
					t.Errorf("%s imports %s; forbidden prefix %s", dir, imp, prefix)
				}
			}
		}
	}

	for _, dir := range []string{"internal/usecase", "internal/domain/entity"} {
		for _, path := range files[dir] {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			ast.Inspect(file, func(node ast.Node) bool {
				typeSpec, ok := node.(*ast.TypeSpec)
				if !ok {
					return true
				}
				if hasTransportTag(typeSpec.Type) {
					t.Errorf("transport-tagged struct %s declared in %s; declare API DTOs in internal/domain/dto", typeSpec.Name.Name, dir)
				}
				return true
			})
		}
	}
}

func hasTransportTag(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		field, ok := node.(*ast.Field)
		if !ok || field.Tag == nil {
			return true
		}
		tag := field.Tag.Value
		if strings.Contains(tag, "json:") || strings.Contains(tag, "form:") || strings.Contains(tag, "query:") {
			found = true
			return false
		}
		return true
	})
	return found
}

var handlerGroupPrefixes = []string{
	"openai_", "openai.handler.go", "openaicompat_", "anthropic_", "anthropic.handler.go", "gemini_", "gemini.handler.go", "health.handler.go",
	"translate_", "runtime_", "routing_", "upstream_",
	"proxyforward", "forward", "runtime.go", "admin", "oauth_",
	"server", "auth", "health", "log", "fiber",
	"sse", "wireutil", "ws_", "realtime_",
	"doc",
}

func TestHandlerFileGroups(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve archtest source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(self), "../handler"))
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read handler: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		name := entry.Name()
		matched := false
		for _, prefix := range handlerGroupPrefixes {
			if strings.HasPrefix(name, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("handler file %s matches no documented group in handler/doc.go; add a group or rename", name)
		}
	}

	for _, path := range filesByPrefix(t, root, "translate_") {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range file.Imports {
			raw := strings.Trim(imp.Path.Value, "\"")
			if raw == "net/http" {
				t.Errorf("%s imports net/http; translate_* must stay pure IR mapping (see handler/doc.go)", filepath.Base(path))
			}
		}
	}
}

func filesByPrefix(t *testing.T, root, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		if strings.HasPrefix(entry.Name(), prefix) {
			out = append(out, filepath.Join(root, entry.Name()))
		}
	}
	return out
}
