package archtest

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestWebFeatureBoundaries enforces the frontend feature-based dependency graph:
//
//	internal/web/model    -> pure leaf (no internal imports, no net/http)
//	internal/web/shared   -> model-free presentational primitives/icons
//	internal/web/layout   -> shared + model only
//	internal/web/features -> model + shared only; never another feature/layout/handler
//	internal/web (root)   -> composition root (layout + features + shared + model)
func TestWebFeatureBoundaries(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve archtest source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(self), "../.."))
	webRoot := filepath.Join(root, "internal", "web")
	modulePrefix := "github.com/phongsathornpt/kokekokkor/"

	walkErr := filepath.WalkDir(webRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		relDir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		relDir = filepath.ToSlash(relDir)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, "\"")
			if err := checkWebImport(relDir, importPath, modulePrefix); err != nil {
				t.Errorf("%s imports %s: %v", relDir, importPath, err)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk internal/web: %v", walkErr)
	}
}

func checkWebImport(relDir, importPath, modulePrefix string) error {
	internalPath := strings.TrimPrefix(importPath, modulePrefix)
	internalWebPath := strings.TrimPrefix(internalPath, "internal/web")

	baseForbidden := []string{
		modulePrefix + "internal/handler",
		modulePrefix + "internal/usecase",
		modulePrefix + "internal/repository",
		modulePrefix + "internal/router",
		modulePrefix + "internal/domain",
	}

	switch {
	case relDir == "internal/web/model":
		if strings.HasPrefix(internalPath, "internal/") || strings.HasPrefix(importPath, modulePrefix) || importPath == "net/http" || importPath == "database/sql" {
			return errForbiddenLayer("model must stay a pure UI view-model leaf")
		}
	case relDir == "internal/web/shared":
		for _, forbidden := range baseForbidden {
			if strings.HasPrefix(importPath, forbidden) {
				return errForbiddenLayer("shared primitives cannot depend on application layers")
			}
		}
		if importPath == "net/http" {
			return errForbiddenLayer("shared templates must stay transport-free")
		}
		if strings.HasPrefix(internalWebPath, "/features") || strings.HasPrefix(internalWebPath, "/layout") || strings.HasPrefix(internalWebPath, "/model") {
			return errForbiddenLayer("shared cannot depend on layout/features/model")
		}
	case relDir == "internal/web/layout":
		for _, forbidden := range baseForbidden {
			if strings.HasPrefix(importPath, forbidden) {
				return errForbiddenLayer("layout cannot depend on application layers")
			}
		}
		if importPath == "net/http" {
			return errForbiddenLayer("layout templates must stay transport-free")
		}
		if strings.HasPrefix(internalWebPath, "/features") || (internalPath == "internal/web") {
			return errForbiddenLayer("layout cannot depend on features or the root composition package")
		}
		if strings.HasPrefix(internalWebPath, "/") && !strings.HasPrefix(internalWebPath, "/model") && !strings.HasPrefix(internalWebPath, "/shared") {
			return errForbiddenLayer("layout may only import model and shared from internal/web")
		}
	case strings.HasPrefix(relDir, "internal/web/features/"):
		featureDir := filepath.Base(relDir)
		for _, forbidden := range baseForbidden {
			if strings.HasPrefix(importPath, forbidden) {
				return errForbiddenLayer("features cannot depend on application layers")
			}
		}
		if importPath == "net/http" {
			return errForbiddenLayer("feature templates must stay transport-free")
		}
		if strings.HasPrefix(internalWebPath, "/features/") {
			imported := strings.TrimPrefix(internalWebPath, "/features/")
			if !strings.HasPrefix(imported, featureDir+"/") && imported != featureDir {
				return errForbiddenLayer("features cannot import other features")
			}
		}
		if strings.HasPrefix(internalWebPath, "/layout") || internalPath == "internal/web" {
			return errForbiddenLayer("features cannot import layout or the root composition package")
		}
		if strings.HasPrefix(internalWebPath, "/") && !strings.HasPrefix(internalWebPath, "/model") && !strings.HasPrefix(internalWebPath, "/shared") && !strings.HasPrefix(internalWebPath, "/features") {
			return errForbiddenLayer("features may only import model and shared from internal/web")
		}
	case relDir == "internal/web":
		if strings.HasPrefix(importPath, modulePrefix+"internal/handler") || strings.HasPrefix(importPath, modulePrefix+"internal/usecase") || strings.HasPrefix(importPath, modulePrefix+"internal/repository") || strings.HasPrefix(importPath, modulePrefix+"internal/router") {
			return errForbiddenLayer("root web package cannot import handler/application layers")
		}
	}
	return nil
}

type webImportError string

func (e webImportError) Error() string { return string(e) }

func errForbiddenLayer(reason string) error { return webImportError(reason) }
