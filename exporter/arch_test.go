package exporter

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type parsedProdFile struct {
	name string
	fset *token.FileSet
	file *ast.File
}

func parseProductionExporterFiles(t *testing.T) []parsedProdFile {
	t.Helper()
	dir := filepath.Join(repoRootDir(t), "exporter")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read exporter dir: %v", err)
	}
	var out []parsedProdFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		out = append(out, parsedProdFile{name: name, fset: fset, file: file})
	}
	if len(out) == 0 {
		t.Fatal("no production Go files found in exporter/")
	}
	return out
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
// termination occurs solely in Run() and global kingpin APIs are never used.
func TestArchSingleProcessExitAndNoGlobalKingpin(t *testing.T) {
	forbiddenKingpin := map[string]bool{
		"CommandLine": true, "MustParse": true, "Parse": true,
		"Flag": true, "Arg": true, "Command": true,
		"Version": true, "HelpFlag": true,
	}

	for _, pf := range parseProductionExporterFiles(t) {
		for _, decl := range pf.file.Decls {
			curFunc := ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				curFunc = fn.Name.Name
				if curFunc == "logFatalf" {
					t.Errorf("%s: logFatalf is forbidden; return errors to Run() instead", pf.name)
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				pos := pf.fset.Position(sel.Pos())
				if pkg.Name == "os" && sel.Sel.Name == "Exit" {
					if pf.name != "main.go" || curFunc != "Run" {
						t.Errorf("%s:%d: os.Exit in %q is forbidden; only Run() may terminate the process", pf.name, pos.Line, curFunc)
					}
				}
				if pkg.Name == "log" && strings.HasPrefix(sel.Sel.Name, "Fatal") {
					t.Errorf("%s:%d: log.%s is forbidden; return errors to Run() instead", pf.name, pos.Line, sel.Sel.Name)
				}
				if pkg.Name == "kingpin" && forbiddenKingpin[sel.Sel.Name] {
					t.Errorf("%s:%d: global kingpin.%s is forbidden; build a fresh kingpin.New instance in cli.go", pf.name, pos.Line, sel.Sel.Name)
				}
				return true
			})
		}
	}
}

// TestArchSQLPoolEncapsulation enforces that direct access to Server.db stays
// encapsulated inside server.go (guarded by dbMu).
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
		"exporter.go":  {"Collect": true, "Lock": true},
		"health.go":    {"start": true},
		"server.go":    {"Check": true, "ProbeHealth": true, "Collect": true},
		"collector.go": {"Collect": true},
		"log.go":       {"logf": true},
	}

	for _, pf := range parseProductionExporterFiles(t) {
		fileAllowed := allowed[pf.name]
		for _, decl := range pf.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "context" {
					return true
				}
				pos := pf.fset.Position(sel.Pos())
				if sel.Sel.Name == "TODO" {
					t.Errorf("%s:%d: context.TODO() is forbidden in production code", pf.name, pos.Line)
				}
				if sel.Sel.Name == "Background" && !fileAllowed[fn.Name.Name] {
					t.Errorf("%s:%d: unexpected context.Background() in %s; propagate caller context", pf.name, pos.Line, fn.Name.Name)
				}
				return true
			})
		}
	}
}

// TestArchVersionSingleSourceOfTruth verifies that the fallback version in
// exporter.Version matches Makefile, Dockerfile, and standalone nfpm configs.
func TestArchVersionSingleSourceOfTruth(t *testing.T) {
	root := repoRootDir(t)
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

	for _, c := range checks {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(c.rel)))
		if err != nil {
			t.Fatalf("read %s: %v", c.rel, err)
		}
		m := c.re.FindSubmatch(data)
		if m == nil {
			t.Fatalf("%s: version pattern not found", c.rel)
		}
		if got := string(m[1]); got != Version {
			t.Errorf("%s version = %q, want exporter.Version %q", c.rel, got, Version)
		}
	}
}
