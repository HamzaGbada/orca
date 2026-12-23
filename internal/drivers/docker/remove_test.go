package docker

import "testing"

func TestRepository(t *testing.T) {
	for ref, want := range map[string]string{
		"nginx:1.27":                    "nginx",
		"nginx@sha256:abc":              "nginx",
		"nginx":                         "nginx",
		"localhost:5000/app:1":          "localhost:5000/app",
		"localhost:5000/app":            "localhost:5000/app",
		"localhost:5000/app@sha256:abc": "localhost:5000/app",
		"ghcr.io/org/tool:v2":           "ghcr.io/org/tool",
	} {
		if got := repository(ref); got != want {
			t.Errorf("repository(%q) = %q, want %q", ref, got, want)
		}
	}
}
