//go:build integration

package integration

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
)

// realFixture makes the contract's resources on the daemon, every one
// named after its token, and removes whatever is left at the end. Images
// are imported from a tarball (no build, no build cache) holding a static
// binary that sleeps, so a container can run without pulling anything.
type realFixture struct {
	token   string
	e       engine.Engine
	sleeper []byte
	n       int
}

func newRealFixture(t *testing.T, e engine.Engine) *realFixture {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "sleeper.go")
	if err := os.WriteFile(src, []byte("package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "sleeper")
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the sleeper: %v: %s", err, out)
	}
	sleeper, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	return &realFixture{token: fmt.Sprintf("orca-it-%d", time.Now().UnixNano()), e: e, sleeper: sleeper}
}

func (f *realFixture) Image(t *testing.T, tags ...string) string {
	t.Helper()
	t.Cleanup(func() { _, _ = dockerCLI(t, append([]string{"rmi", "-f"}, tags...)...) })
	f.n++
	unique := make([]byte, 64)
	_, _ = rand.Read(unique)
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, file := range []struct {
		name string
		data []byte
	}{{"sleeper", f.sleeper}, {fmt.Sprintf("%s-%d", f.token, f.n), unique}} {
		if err := tw.WriteHeader(&tar.Header{Name: file.name, Mode: 0o755, Size: int64(len(file.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(file.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("docker", "import", "--change", `CMD ["/sleeper"]`, "-", tags[0])
	cmd.Stdin = &b
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker import: %v: %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	for _, tag := range tags[1:] {
		if out, err := dockerCLI(t, "tag", id, tag); err != nil {
			t.Fatal(out)
		}
	}
	return id
}

// Child commits a never-started container of parent with a file copied
// in: a new image with one layer on top (a commit of an unchanged
// container adds none), whose parent is parent.
func (f *realFixture) Child(t *testing.T, parent, tag string) string {
	t.Helper()
	t.Cleanup(func() { _, _ = dockerCLI(t, "rmi", "-f", tag) })
	f.n++
	name := fmt.Sprintf("%s-commit-%d", f.token, f.n)
	f.Container(t, name, parent, false)
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := dockerCLI(t, "cp", file, name+":/"+name); err != nil {
		t.Fatal(out)
	}
	id, err := dockerCLI(t, "commit", name, tag)
	if err != nil {
		t.Fatalf("docker commit: %s", id)
	}
	if out, err := dockerCLI(t, "rm", name); err != nil { // it would hold the parent
		t.Fatal(out)
	}
	return id
}

func (f *realFixture) Container(t *testing.T, name, image string, running bool, volumes ...string) string {
	t.Helper()
	t.Cleanup(func() { _, _ = dockerCLI(t, "rm", "-f", name) })
	args := []string{"create", "--name", name}
	if running {
		args = []string{"run", "-d", "--name", name}
	}
	for _, v := range volumes {
		args = append(args, "-v", v)
	}
	id, err := dockerCLI(t, append(args, image)...)
	if err != nil {
		t.Fatalf("docker %s: %s", args[0], id)
	}
	return id
}

func (f *realFixture) Volume(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() { _, _ = dockerCLI(t, "volume", "rm", "-f", name) })
	if out, err := dockerCLI(t, "volume", "create", name); err != nil {
		t.Fatal(out)
	}
}

// CacheRecord builds a throwaway image (newThrowaway does), and returns
// one of the build cache records naming its token.
func (f *realFixture) CacheRecord(t *testing.T) string {
	t.Helper()
	w := newThrowaway(t, f.e)
	if len(w.cache) == 0 {
		t.Fatal("the build left no build cache record naming its file")
	}
	return w.cache[0]
}

// The in-memory Docker of the unit tests and the real one behave the same
// on what Orca relies on: the shared contract, on throwaway resources only.
func TestDockerContractOnRealDocker(t *testing.T) {
	e := connect(t)
	r, ok := e.(remover.Remover)
	if !ok {
		t.Fatalf("%T does not implement remover.Remover", e)
	}
	f := newRealFixture(t, e)
	dockertest.Contract(t, e, r, f, f.token)
}
