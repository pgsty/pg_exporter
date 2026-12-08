package exporter

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type parsedProdFile struct {
	name    string
	fset    *token.FileSet
	file    *ast.File
	imports map[string]string // local package name -> import path
}

// parseProductionExporterFiles parses the non-test Go files of this package.
// go test always runs with the package directory as its working directory, so
// reading "." keeps the guards working under -trimpath.
func parseProductionExporterFiles(t *testing.T) []parsedProdFile {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	var out []parsedProdFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		pf := parsedProdFile{name: name, fset: fset, file: file, imports: map[string]string{}}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: bad import path %s: %v", name, spec.Path.Value, err)
			}
			local := importLocalName(importPath)
			if spec.Name != nil {
				local = spec.Name.Name
			}
			if local == "." {
				t.Errorf("%s: dot import of %q is forbidden; it hides package selectors from the architecture guards", name, importPath)
				continue
			}
			pf.imports[local] = importPath
		}
		out = append(out, pf)
	}
	if len(out) == 0 {
		t.Fatal("no production Go files found in exporter/")
	}
	return out
}

// importLocalName returns the default package name for an import path,
// skipping a trailing major-version element such as /v2.
func importLocalName(importPath string) string {
	elems := strings.Split(importPath, "/")
	last := elems[len(elems)-1]
	if len(elems) > 1 && len(last) > 1 && last[0] == 'v' && strings.Trim(last[1:], "0123456789") == "" {
		last = elems[len(elems)-2]
	}
	return last
}

// pkgSelector resolves sel as a package-qualified identifier (honoring import
// aliases) and returns the imported package path and selected name.
func (pf parsedProdFile) pkgSelector(sel *ast.SelectorExpr) (importPath, name string, ok bool) {
	ident, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", "", false
	}
	importPath, ok = pf.imports[ident.Name]
	return importPath, sel.Sel.Name, ok
}

// funcKey names a function declaration as Recv.Method or Func.
func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	typ := fn.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	switch tt := typ.(type) {
	case *ast.IndexExpr:
		typ = tt.X
	case *ast.IndexListExpr:
		typ = tt.X
	}
	if ident, ok := typ.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// TestArchNoUnexpectedPackageGlobals enforces that mutable package-level global
// state (such as singleton Exporters or global kingpin flag pointers) is not
// reintroduced into the exporter package.
func TestArchNoUnexpectedPackageGlobals(t *testing.T) {
	allowed := map[string]map[string]bool{
		"main.go": {
			"Version": true, "Branch": true, "Revision": true, "BuildDate": true,
			"GoVersion": true, "GOOS": true, "GOARCH": true,
		},
		"log.go": {
			"pkgLogger": true,
		},
		"schema.go": {
			"ColumnUsage": true, "queryTemplate": true,
		},
		"histogram.go": {
			"histogramHelpSuffix": true,
		},
		"server.go": {
			"semverRe": true,
		},
		"reload_signals_unix.go": {
			"reloadSignals": true,
		},
		"reload_signals_windows.go": {
			"reloadSignals": true,
		},
	}

	for _, pf := range parseProductionExporterFiles(t) {
		fileAllowed := allowed[pf.name]
		for _, decl := range pf.file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, ident := range vs.Names {
					if !fileAllowed[ident.Name] {
						pos := pf.fset.Position(ident.Pos())
						t.Errorf("%s:%d: unexpected package-level var %q; encapsulate state on a struct instead", pf.name, pos.Line, ident.Name)
					}
				}
			}
		}
	}
}

// TestArchSingleProcessExitAndNoGlobalKingpin walks every production AST (both
// function bodies and package-level initializers) to enforce that process
// termination occurs solely in Run() and only an explicitly constructed
// kingpin.Application is used. kingpin is checked with an allowlist because
// most package-level helpers (Parse, Fatalf, FatalIfError, Usage, ...) go
// through the global CommandLine and its os.Exit terminator.
func TestArchSingleProcessExitAndNoGlobalKingpin(t *testing.T) {
	const kingpinPath = "github.com/alecthomas/kingpin/v2"
	allowedKingpin := map[string]bool{
		"New": true, "Application": true, "ApplicationModel": true,
	}

	for _, pf := range parseProductionExporterFiles(t) {
		for _, decl := range pf.file.Decls {
			curFunc := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				curFunc = funcKey(fn)
				if curFunc == "logFatalf" {
					t.Errorf("%s: logFatalf is forbidden; return errors to Run() instead", pf.name)
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				importPath, name, ok := pf.pkgSelector(sel)
				if !ok {
					return true
				}
				pos := pf.fset.Position(sel.Pos())
				switch {
				case importPath == "os" && name == "Exit":
					if pf.name != "main.go" || curFunc != "Run" {
						t.Errorf("%s:%d: os.Exit in %q is forbidden; only Run() may terminate the process", pf.name, pos.Line, curFunc)
					}
				case importPath == "log" && strings.HasPrefix(name, "Fatal"):
					t.Errorf("%s:%d: log.%s is forbidden; return errors to Run() instead", pf.name, pos.Line, name)
				case importPath == kingpinPath && !allowedKingpin[name]:
					t.Errorf("%s:%d: kingpin.%s is forbidden; use methods on the kingpin.New application built in cli.go", pf.name, pos.Line, name)
				}
				return true
			})
		}
	}
}

// TestArchSQLPoolEncapsulation enforces that every `.db` field selector stays
// inside server.go, so the connection pool is only reached through Server
// methods. This is a syntactic check: it does not verify dbMu usage within
// server.go, which is left to review and the -race tests.
func TestArchSQLPoolEncapsulation(t *testing.T) {
	for _, pf := range parseProductionExporterFiles(t) {
		if pf.name == "server.go" {
			continue
		}
		ast.Inspect(pf.file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "db" {
				return true
			}
			pos := pf.fset.Position(sel.Pos())
			t.Errorf("%s:%d: direct .db access outside server.go violates connection-pool encapsulation", pf.name, pos.Line)
			return true
		})
	}
}

// TestArchContextBackgroundBoundaries ensures context.Background() only appears
// at approved non-request boundaries and forbids context.TODO() in production code.
func TestArchContextBackgroundBoundaries(t *testing.T) {
	allowed := map[string]map[string]bool{
		"exporter.go":     {"Exporter.Collect": true, "collectionLock.Lock": true},
		"health.go":       {"healthMonitor.start": true},
		"scrape_round.go": {"scrapeRounds.wait": true}, // one shared budget, independent of each HTTP reader
		"server.go":       {"Server.Check": true, "Server.ProbeHealth": true, "Server.Collect": true},
		"collector.go":    {"Collector.Collect": true},
		"log.go":          {"logf": true},
	}

	for _, pf := range parseProductionExporterFiles(t) {
		fileAllowed := allowed[pf.name]
		for _, decl := range pf.file.Decls {
			key := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				key = funcKey(fn)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				importPath, name, ok := pf.pkgSelector(sel)
				if !ok || importPath != "context" {
					return true
				}
				pos := pf.fset.Position(sel.Pos())
				if name == "TODO" {
					t.Errorf("%s:%d: context.TODO() is forbidden in production code", pf.name, pos.Line)
				}
				if name == "Background" && !fileAllowed[key] {
					t.Errorf("%s:%d: unexpected context.Background() in %q; propagate caller context", pf.name, pos.Line, key)
				}
				return true
			})
		}
	}
}

// TestArchVersionSingleSourceOfTruth verifies that the fallback version in
// exporter.Version matches Makefile, Dockerfile, and standalone nfpm configs.
func TestArchVersionSingleSourceOfTruth(t *testing.T) {
	checks := []struct {
		rel string
		re  *regexp.Regexp
	}{
		{"Makefile", regexp.MustCompile(`(?m)^VERSION\s*\?=\s*(\S+)$`)},
		{"Dockerfile", regexp.MustCompile(`(?m)^ARG VERSION=(\S+)$`)},
		{"package/nfpm-amd64-deb.yaml", regexp.MustCompile(`(?m)^version:\s*"([^"]+)"$`)},
		{"package/nfpm-amd64-rpm.yaml", regexp.MustCompile(`(?m)^version:\s*"([^"]+)"$`)},
		{"package/nfpm-arm64-deb.yaml", regexp.MustCompile(`(?m)^version:\s*"([^"]+)"$`)},
		{"package/nfpm-arm64-rpm.yaml", regexp.MustCompile(`(?m)^version:\s*"([^"]+)"$`)},
	}

	root := repoRootDir(t)
	for _, c := range checks {
		path := filepath.Join(root, filepath.FromSlash(c.rel))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read %s: %v", c.rel, err)
			continue
		}
		m := c.re.FindSubmatch(data)
		if m == nil {
			t.Errorf("%s: version pattern not found", c.rel)
			continue
		}
		if got := string(m[1]); got != Version {
			t.Errorf("%s version = %q, want exporter.Version %q", c.rel, got, Version)
		}
	}
}
