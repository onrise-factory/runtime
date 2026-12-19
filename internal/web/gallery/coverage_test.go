package gallery

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// exportedComponentFuncs returns the names of every exported top-level
// function in internal/web/components whose only result type is
// templ.Component. It includes committed generated *_templ.go files,
// since those are the package's real exported surface.
func exportedComponentFuncs(t *testing.T) []string {
	t.Helper()

	dir := filepath.Join("..", "components")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}

	fset := token.NewFileSet()
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		//nolint:gosec // path is built from os.ReadDir over the repo's own components directory
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !ast.IsExported(fn.Name.Name) {
				continue
			}
			if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
				continue
			}
			sel, ok := fn.Type.Results.List[0].Type.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok || pkgIdent.Name != "templ" || sel.Sel.Name != "Component" {
				continue
			}
			names = append(names, fn.Name.Name)
		}
	}
	sort.Strings(names)
	return names
}

// registeredComponentNames returns the deduplicated set of component name
// prefixes (text before the first "/") across every gallery.Entries row.
func registeredComponentNames() []string {
	set := map[string]struct{}{}
	for _, e := range Entries {
		prefix, _, _ := strings.Cut(e.Name, "/")
		set[prefix] = struct{}{}
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestCoverage_AllComponentsRegistered(t *testing.T) {
	exported := exportedComponentFuncs(t)
	if len(exported) < 5 {
		t.Fatalf("expected at least 5 exported component functions, found %d — go/ast parsing is probably broken", len(exported))
	}
	registered := registeredComponentNames()

	exportedSet := map[string]struct{}{}
	for _, n := range exported {
		exportedSet[n] = struct{}{}
	}
	registeredSet := map[string]struct{}{}
	for _, n := range registered {
		registeredSet[n] = struct{}{}
	}

	for _, n := range registered {
		if _, ok := exportedSet[n]; !ok {
			t.Errorf("gallery.Entries registers %q, but it is not an exported component function", n)
		}
	}
	for _, n := range exported {
		if _, ok := registeredSet[n]; !ok {
			t.Errorf("component function %q is exported but has no gallery.Entries entry", n)
		}
	}
}
