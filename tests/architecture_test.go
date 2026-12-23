// Package tests holds project-wide tests that enforce Orca's architecture and
// safety rules across packages.
package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// readOnlyDockerCalls are the only Moby client methods Orca may call until
// Sprint 3 introduces policy-gated deletion. Adding a method here is a
// deliberate, reviewable decision.
var readOnlyDockerCalls = map[string]bool{
	"Ping":             true,
	"Info":             true,
	"ServerVersion":    true,
	"ClientVersion":    true,
	"DaemonHost":       true,
	"ContainerList":    true,
	"ImageList":        true,
	"ImageInspect":     true,
	"ContainerInspect": true,
	"ImageHistory":     true,
	"VolumeList":       true,
	"NetworkList":      true,
	"DiskUsage":        true,
	"Events":           true, // past events in a bounded window: read-only (ADR 0002)
	"Close":            true,
}

type goFile struct {
	pkgDir string // relative to the repository root, e.g. "internal/modules/layers"
	path   string
	ast    *ast.File
}

func sourceFiles(t *testing.T) []goFile {
	t.Helper()
	var files []goFile
	fset := token.NewFileSet()
	for _, root := range []string{"../cmd", "../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel("..", filepath.Dir(path))
			files = append(files, goFile{pkgDir: filepath.ToSlash(rel), path: path, ast: f})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("no source files found")
	}
	return files
}

func imports(f goFile) []string {
	var out []string
	for _, imp := range f.ast.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		out = append(out, p)
	}
	return out
}

// Only the Docker driver may use the Moby SDK or the docker CLI's packages
// (its ssh connection helper).
func TestOnlyDockerDriverImportsMoby(t *testing.T) {
	for _, f := range sourceFiles(t) {
		for _, imp := range imports(f) {
			docker := strings.HasPrefix(imp, "github.com/moby/") || strings.HasPrefix(imp, "github.com/docker/cli/")
			if docker && f.pkgDir != "internal/drivers/docker" {
				t.Errorf("%s imports %s; only internal/drivers/docker may use Docker client packages", f.path, imp)
			}
		}
	}
}

// Dependencies flow downward: controller -> modules -> extensions <- drivers.
// Only bootstrap (and main) may choose concrete drivers.
func TestLayerDependencies(t *testing.T) {
	forbidden := map[string][]string{
		"internal/modules/":    {"github.com/HamzaGbada/orca/internal/drivers/", "github.com/HamzaGbada/orca/internal/controller/", "github.com/HamzaGbada/orca/internal/bootstrap", "github.com/HamzaGbada/orca/internal/config"},
		"internal/extensions/": {"github.com/HamzaGbada/orca/internal/drivers/", "github.com/HamzaGbada/orca/internal/modules/", "github.com/HamzaGbada/orca/internal/controller/", "github.com/HamzaGbada/orca/internal/bootstrap"},
		"internal/drivers/":    {"github.com/HamzaGbada/orca/internal/modules/", "github.com/HamzaGbada/orca/internal/controller/", "github.com/HamzaGbada/orca/internal/bootstrap"},
		"internal/controller/": {"github.com/HamzaGbada/orca/internal/drivers/", "github.com/HamzaGbada/orca/internal/bootstrap"},
		"internal/shared/":     {"github.com/HamzaGbada/orca/internal/"},
		"internal/config/":     {"github.com/HamzaGbada/orca/internal/drivers/", "github.com/HamzaGbada/orca/internal/controller/", "github.com/HamzaGbada/orca/internal/bootstrap"},
	}
	for _, f := range sourceFiles(t) {
		for layer, bans := range forbidden {
			if !strings.HasPrefix(f.pkgDir+"/", layer) {
				continue
			}
			for _, imp := range imports(f) {
				for _, ban := range bans {
					if strings.HasPrefix(imp, ban) {
						t.Errorf("%s (%s) must not import %s", f.path, layer, imp)
					}
				}
			}
		}
	}
}

// removalCalls are the only mutating Moby methods Orca calls, and only in
// removalFile, the Docker implementation of remover.Remover (ADR 0002).
var removalCalls = map[string]bool{
	"ImageRemove":     true,
	"ContainerRemove": true,
	"VolumeRemove":    true,
	"BuildCachePrune": true,
}

const removalFile = "../internal/drivers/docker/remove.go"

// The Docker driver may only call read-only Moby client methods, except the
// four removals, confined to one file.
func TestDockerDriverIsReadOnly(t *testing.T) {
	for _, f := range sourceFiles(t) {
		if f.pkgDir != "internal/drivers/docker" {
			continue
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			// Calls on the Moby client are written as <x>.api.<Method>(...).
			recv, ok := sel.X.(*ast.SelectorExpr)
			if !ok || recv.Sel.Name != "api" || readOnlyDockerCalls[sel.Sel.Name] {
				return true
			}
			if !removalCalls[sel.Sel.Name] || filepath.ToSlash(f.path) != removalFile {
				t.Errorf("%s calls api.%s, which is not in the read-only allowlist (removals: %s only)", f.path, sel.Sel.Name, removalFile)
			}
			return true
		})
	}
}

// removerImporters are the only packages that may import the deletion
// contract (ADR 0002): the executor that deletes, the composition root that
// wires it, and the drivers that implement it. No other module, and no
// controller, can reach a Remover.
var removerImporters = []string{
	"internal/modules/executor",
	"internal/bootstrap",
	"internal/drivers/",
}

func mayUseRemover(pkgDir string) bool {
	for _, p := range removerImporters {
		if pkgDir == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(pkgDir+"/", p)) {
			return true
		}
	}
	return pkgDir == "internal/extensions/remover"
}

// The deletion contract is reachable only where ADR 0002 allows it: by
// import, and, since a Go interface is satisfied structurally, by calling
// its methods through a look-alike interface declared elsewhere.
func TestOnlyExecutorUsesRemover(t *testing.T) {
	const contract = "github.com/HamzaGbada/orca/internal/extensions/remover"
	for _, f := range sourceFiles(t) {
		if mayUseRemover(f.pkgDir) {
			continue
		}
		if slices.Contains(imports(f), contract) {
			t.Errorf("%s imports the deletion contract; only %v may (ADR 0002)", f.path, removerImporters)
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && slices.Contains(removerMethods, sel.Sel.Name) {
				t.Errorf("%s uses %s, a deletion method; only %v may (ADR 0002)", f.path, sel.Sel.Name, removerImporters)
			}
			return true
		})
	}
}
