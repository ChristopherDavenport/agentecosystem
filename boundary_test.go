package agentecosystem

import (
	"errors"
	"go/build"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// allowed lists the module paths, besides the standard library, that the
// package and its tests may import. Extend it here and in the Makefile's
// ALLOWED together.
var allowed = []string{
	"github.com/ChristopherDavenport/agentecosystem",
	"github.com/ChristopherDavenport/agentworkspace",
}

// TestImportBoundary enforces the module's one dependency rule: the
// package and its tests import the standard library and the allowed
// modules alone. The Ecosystem contract lives in agentworkspace, which
// never imports this module.
func TestImportBoundary(t *testing.T) {
	var imports []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		// A nested module has its own go.mod and its own dependencies.
		if path != "." {
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		pkg, err := build.Default.ImportDir(path, 0)
		if err != nil {
			var none *build.NoGoError
			if errors.As(err, &none) {
				return nil
			}
			return err
		}
		imports = append(imports, pkg.Imports...)
		imports = append(imports, pkg.TestImports...)
		imports = append(imports, pkg.XTestImports...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range imports {
		if !isAllowed(imp) {
			t.Errorf("agentecosystem imports %q; only the standard library and %v are allowed", imp, allowed)
		}
	}
}

func isAllowed(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	if !strings.Contains(first, ".") {
		return true
	}
	for _, a := range allowed {
		if imp == a || strings.HasPrefix(imp, a+"/") {
			return true
		}
	}
	return false
}
