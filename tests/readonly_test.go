package tests

import (
	"go/ast"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
	"github.com/HamzaGbada/orca/internal/extensions/layerstore"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
)

// Sprint 0-2 guarantee: no code path reachable from any orca command
// (including orca plan) can modify Docker. Together with
// TestDockerDriverIsReadOnly (the Moby API allowlist), these tests enforce
// it statically, for every command at once.

// readOnlyEngine lists the methods the engine contract may have. Adding a
// method fails this test until the method is reviewed and listed here; a
// mutating method (remove, prune, kill...) never belongs here: deletion is
// the separate remover.Remover contract (ADR 0002).
var readOnlyEngine = []string{
	"BuildCache", "Close", "ContainerChanges", "ContainerDetails", "ContainerStat", "Containers", "DiskUsage", "Events", "ImageHistory",
	"ImageLayers", "Images", "ImagesSize", "Info", "Networks", "VolumeUsage", "Volumes", "WatchEvents",
}

// removerMethods lists the deletion contract (ADR 0002). Each method
// removes one named resource, never forced; a new one (prune, kill, force
// remove...) fails TestRemoverContract until it is reviewed and listed.
var removerMethods = []string{"RemoveBuildCache", "RemoveContainer", "RemoveImage", "RemoveVolume"}

func TestRemoverContract(t *testing.T) {
	got := methods(reflect.TypeOf((*remover.Remover)(nil)).Elem())
	if strings.Join(got, ",") != strings.Join(removerMethods, ",") {
		t.Errorf("remover.Remover methods changed:\n got  %v\n want %v\nreview the new methods (one resource, never forced), then update removerMethods and ADR 0002", got, removerMethods)
	}
}

func methods(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumMethod(); i++ {
		out = append(out, t.Method(i).Name)
	}
	sort.Strings(out)
	return out
}

func TestEngineContractIsReadOnly(t *testing.T) {
	got := methods(reflect.TypeOf((*engine.Engine)(nil)).Elem())
	if strings.Join(got, ",") != strings.Join(readOnlyEngine, ",") {
		t.Errorf("engine.Engine methods changed:\n got  %v\n want %v\nreview the new methods for side effects, then update readOnlyEngine", got, readOnlyEngine)
	}
	for _, iface := range []reflect.Type{
		reflect.TypeOf((*fsmeasure.Measurer)(nil)).Elem(),
		reflect.TypeOf((*layerstore.Reader)(nil)).Elem(),
	} {
		for _, m := range methods(iface) {
			switch m {
			case "Measure", "MeasureFiles", "Capacity", "LayerSizes":
			default:
				t.Errorf("%s.%s: unreviewed method on a read-only contract", iface, m)
			}
		}
	}
}

// mutatingCalls are standard-library functions that write, rename, remove
// or change permissions of files, or run other programs.
var mutatingCalls = map[string]bool{
	"os.Remove": true, "os.RemoveAll": true, "os.Rename": true, "os.Truncate": true,
	"os.Chmod": true, "os.Chown": true, "os.Lchown": true, "os.Chtimes": true,
	"os.Mkdir": true, "os.MkdirAll": true, "os.MkdirTemp": true, "os.CreateTemp": true,
	"os.Create": true, "os.WriteFile": true, "os.OpenFile": true, "os.Symlink": true, "os.Link": true,
	"syscall.Unlink": true, "syscall.Rmdir": true, "syscall.Rename": true, "syscall.Truncate": true,
	"syscall.Chmod": true, "syscall.Chown": true, "syscall.Mkdir": true, "syscall.Open": true,
	"exec.Command": true, "exec.CommandContext": true,
	// Whiteouts are device files (mknod) and overlay xattrs; the storage
	// driver owns them, Orca never creates, changes or removes one (07 §6.1).
	"syscall.Mknod": true, "syscall.Setxattr": true, "syscall.Removexattr": true,
	"unix.Mknod": true, "unix.Mknodat": true, "unix.Setxattr": true, "unix.Lsetxattr": true,
	"unix.Fsetxattr": true, "unix.Removexattr": true, "unix.Lremovexattr": true, "unix.Fremovexattr": true,
}

// allowedMutations are the reviewed exceptions, by file and call. None of
// them touches Docker-managed storage.
var allowedMutations = map[string]bool{
	// orca graph -o: writes the output file the user asked for.
	"internal/controller/cli/graph.go os.WriteFile": true,
	// orca graph --open: starts the desktop's URL opener (xdg-open/open).
	"internal/controller/cli/graph.go exec.Command": true,
	// orca gc --plan: creates a new plan file in the current directory,
	// never overwriting one.
	"internal/controller/cli/gc.go os.OpenFile": true,
	// The audit log of deleting runs: creates its directory and one new
	// journal file per run, never overwriting one.
	"internal/drivers/jsonl/jsonl.go os.MkdirAll": true,
	"internal/drivers/jsonl/jsonl.go os.OpenFile": true,
	// orca daemon's metrics file, next to the audit logs: replaced whole,
	// through a temporary file renamed over it (removed if that fails).
	"internal/drivers/jsonl/jsonl.go os.CreateTemp": true,
	"internal/drivers/jsonl/jsonl.go os.Rename":     true,
	"internal/drivers/jsonl/jsonl.go os.Remove":     true,
	// orca daemon's control socket, next to the audit logs: its directory,
	// a stale socket nothing answers on removed, the new one made 0600.
	"internal/drivers/unixsock/unixsock.go os.MkdirAll": true,
	"internal/drivers/unixsock/unixsock.go os.Remove":   true,
	"internal/drivers/unixsock/unixsock.go os.Chmod":    true,
}

func TestNoFilesystemMutation(t *testing.T) {
	for _, f := range sourceFiles(t) {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			name := pkg.Name + "." + sel.Sel.Name
			if !mutatingCalls[name] {
				return true
			}
			rel := strings.TrimPrefix(f.path, "../")
			if !allowedMutations[rel+" "+name] {
				t.Errorf("%s calls %s: Orca must not modify files or run programs (Sprint 0-2 are read-only)", rel, name)
			}
			return true
		})
	}
}
