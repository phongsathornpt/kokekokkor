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
		"internal/domain/config": "config",
		"internal/translate":     "translate",
		"pkg/middleware":         "middleware",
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
		"internal/handler":       {"internal/repository"},
		"internal/usecase":       {"internal/handler", "internal/router", "net/http"},
		"internal/repository":    {"internal/handler", "internal/router", "internal/usecase", "net/http"},
		"internal/domain/entity": {"internal/handler", "internal/router", "internal/usecase", "internal/repository", "internal/application", "internal/transport", "internal/protocol"},
		"internal/domain/dto":    {"internal/handler", "internal/router", "internal/usecase", "internal/repository", "internal/application", "internal/transport", "internal/protocol"},
		"internal/domain/config": {"internal/handler", "internal/router", "internal/usecase", "internal/repository", "internal/application", "internal/transport", "internal/protocol", "internal/config", "net/http", "database/sql"},
		// internal/translate is a leaf: pure canonical IR mapping over
		// internal/domain/llm. It must stay transport-free (no net/http) and
		// must not reach up into the layers that call it.
		"internal/translate": {"internal/handler", "internal/router", "internal/usecase", "internal/repository", "net/http"},
		// pkg/middleware is shared HTTP plumbing that sits below every layer:
		// it may depend on the domain (request-id sanitising, bearer parsing,
		// constant-time comparison) but never on application layers.
		"pkg/middleware": {"internal/handler", "internal/usecase", "internal/repository", "internal/router"},
	}
	handlerNoPersistence := map[string]bool{
		"database/sql":       true,
		"modernc.org/sqlite": true,
		"github.com/phongsathornpt/kokekokkor/internal/security/secretbox": true,
	}
	for dir, forbidden := range mustNotImport {
		for _, imp := range imports[dir] {
			alreadyReported := false
			if dir == "internal/usecase" && imp == "net/http" {
				t.Errorf("usecase layer imports net/http; keep HTTP in handler/router/transport")
				alreadyReported = true
			}
			if dir == "internal/handler" && handlerNoPersistence[imp] {
				t.Errorf("handler layer imports %s; handler is validate -> usecase -> respond only, persistence stays in repository", imp)
				alreadyReported = true
			}
			if alreadyReported {
				continue
			}
			// Prefix rules apply to standard-library imports too, so a domain
			// package can forbid net/http or database/sql directly.
			for _, prefix := range forbidden {
				if strings.Contains(imp, prefix) {
					t.Errorf("%s imports %s; forbidden prefix %s", dir, imp, prefix)
				}
			}
		}
	}

	// Handler may read and write stored responses only through the application
	// service. Banning the import outright is wrong: the handler legitimately
	// needs the data types (Record, Conversation, retention constants,
	// ErrNotFound) to build a payload. What it must never hold is the store
	// handle itself, because that is the persistence dependency the layering
	// rule forbids at this layer.
	for _, path := range files["internal/handler"] {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "Store" {
				return true
			}
			if ident, ok := selector.X.(*ast.Ident); ok && ident.Name == "responsestate" {
				t.Errorf("handler layer references responsestate.Store in %s; go through usecase.ResponseStateService instead of holding the store", filepath.Base(path))
			}
			return true
		})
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

	// Data-only structs must live in the domain layer. A struct with methods
	// cannot move: Go requires every method to be declared in the same package
	// as its receiver type, so those stay in their owning layer.
	dataStructDirs := map[string]string{
		"internal/usecase":    "internal/domain/dto or internal/domain/<area>",
		"internal/repository": "internal/domain/<area>",
	}
	for dir, target := range dataStructDirs {
		withMethods := map[string]bool{}
		parsed := make([]*ast.File, 0, len(files[dir]))
		for _, path := range files[dir] {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			parsed = append(parsed, file)
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
					continue
				}
				if name := receiverTypeName(fn.Recv.List[0].Type); name != "" {
					withMethods[name] = true
				}
			}
		}
		for _, file := range parsed {
			ast.Inspect(file, func(node ast.Node) bool {
				typeSpec, ok := node.(*ast.TypeSpec)
				if !ok {
					return true
				}
				if _, isStruct := typeSpec.Type.(*ast.StructType); !isStruct {
					return true
				}
				if !withMethods[typeSpec.Name.Name] {
					t.Errorf("data struct %s declared in %s; declare structs without methods in %s", typeSpec.Name.Name, dir, target)
				}
				return true
			})
		}
	}
}

// receiverTypeName resolves the base identifier of a method receiver, unwrapping
// pointer, parenthesized, and generic instantiation forms (T, *T, T[K], *T[K]).
func receiverTypeName(expr ast.Expr) string {
	switch typed := expr.(type) {
	case *ast.Ident:
		return typed.Name
	case *ast.StarExpr:
		return receiverTypeName(typed.X)
	case *ast.ParenExpr:
		return receiverTypeName(typed.X)
	case *ast.IndexExpr:
		return receiverTypeName(typed.X)
	case *ast.IndexListExpr:
		return receiverTypeName(typed.X)
	}
	return ""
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
