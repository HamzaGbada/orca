package tests

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/controller/cli"
)

// The agent skill (07-a §4, step 108.1) ships with Orca: these tests keep
// it a valid Agent Skill (agentskills.io/specification) and in step with
// the CLI it describes.

const skillDir = "../skills/docker-disk-cleanup"

type skillMeta struct {
	Name          string            `yaml:"name"`
	Description   string            `yaml:"description"`
	License       string            `yaml:"license"`
	Compatibility string            `yaml:"compatibility"`
	Metadata      map[string]string `yaml:"metadata"`
}

func readSkill(t *testing.T) (skillMeta, string) {
	b, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	front, body, ok := strings.Cut(strings.TrimPrefix(string(b), "---\n"), "\n---\n")
	if !ok || !strings.HasPrefix(string(b), "---\n") {
		t.Fatal("SKILL.md must start with YAML frontmatter between --- lines")
	}
	var m skillMeta
	dec := yaml.NewDecoder(strings.NewReader(front))
	dec.KnownFields(true) // only the specification's fields
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("frontmatter: %v", err)
	}
	return m, body
}

func TestSkillIsAValidAgentSkill(t *testing.T) {
	m, body := readSkill(t)
	if !regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`).MatchString(m.Name) || len(m.Name) > 64 || m.Name != filepath.Base(skillDir) {
		t.Errorf("name %q: 1-64 lowercase letters, digits and single hyphens, the folder's name", m.Name)
	}
	if n := len(m.Description); n == 0 || n > 1024 {
		t.Errorf("description: %d characters, want 1 to 1024", n)
	}
	if n := len(m.Compatibility); n > 500 {
		t.Errorf("compatibility: %d characters, want at most 500", n)
	}
	if n := strings.Count(body, "\n"); n >= 500 {
		t.Errorf("SKILL.md body: %d lines, keep it under 500", n)
	}
	// The minimum Orca version, in the metadata, is the one the skill
	// checks and the one it claims to need.
	v := m.Metadata["orca-min-version"]
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) || !strings.Contains(m.Compatibility, v) || !strings.Contains(body, "Below "+v+": stop") {
		t.Errorf("orca-min-version %q must be checked in the body and named in compatibility", v)
	}

	// References: one level deep, every link resolves, every file linked.
	refs, err := filepath.Glob(filepath.Join(skillDir, "references", "*.md"))
	if err != nil || len(refs) == 0 {
		t.Fatalf("references: %v %v", refs, err)
	}
	links := regexp.MustCompile(`\]\(([^)#]+)\)`).FindAllStringSubmatch(body, -1)
	var linked []string
	for _, l := range links {
		if strings.Contains(l[1], "://") {
			continue
		}
		linked = append(linked, l[1])
		if _, err := os.Stat(filepath.Join(skillDir, l[1])); err != nil || strings.Count(l[1], "/") > 1 {
			t.Errorf("link %s: %v (one level deep from SKILL.md)", l[1], err)
		}
	}
	for _, r := range refs {
		if rel := "references/" + filepath.Base(r); !slices.Contains(linked, rel) {
			t.Errorf("%s is not linked from SKILL.md", rel)
		}
	}
}

// orcaCommands are the orca command lines the skill's files name: in
// inline code and in code blocks, up to a shell operator.
func orcaCommands(t *testing.T) map[string][]string {
	files, _ := filepath.Glob(filepath.Join(skillDir, "references", "*.md"))
	files = append(files, filepath.Join(skillDir, "SKILL.md"))
	code := regexp.MustCompile("(?s)```[a-z]*\n(.*?)```|`([^`\n]+)`")
	cmd := regexp.MustCompile(`(?:^|[\s(])orca((?: [^\s|&;]+)*)`)
	out := map[string][]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range code.FindAllStringSubmatch(string(b), -1) {
			for _, line := range strings.Split(c[1]+c[2], "\n") {
				for _, m := range cmd.FindAllStringSubmatch(line, -1) {
					out[strings.TrimSpace(m[1])] = append(out[strings.TrimSpace(m[1])], filepath.Base(f))
				}
			}
		}
	}
	return out
}

// releasedCommands are the commands of each Orca release a skill may
// require (git show v0.5.0:internal/controller/cli/cli.go). Flags the
// skill uses were checked against the same release by hand.
var releasedCommands = map[string][]string{
	"0.5.0": {"info", "containers", "images", "volumes", "networks", "layers", "storage", "report", "inventory",
		"graph", "plan", "plan diff", "gc", "explain", "daemon", "metrics", "recover", "version"},
}

// Every orca command and flag the skill names exists, and every --set it
// suggests is a valid configuration key and value.
func TestSkillCommandsExist(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	noDocker := func(context.Context, cli.Options) (*cli.Services, error) {
		t.Fatal("orca -h connected to Docker")
		return nil, nil
	}
	usage := func(args ...string) (string, bool) {
		var out bytes.Buffer
		code := cli.Run(context.Background(), append(args, "-h"), nil, &out, &out, noDocker)
		return out.String(), code == 0 && strings.HasPrefix(out.String(), "Usage of orca "+strings.Join(args, " ")+":")
	}
	cmds := orcaCommands(t)
	m, _ := readSkill(t)
	released, ok := releasedCommands[m.Metadata["orca-min-version"]]
	if !ok {
		t.Fatalf("orca-min-version %s: add its command list to releasedCommands", m.Metadata["orca-min-version"])
	}
	for _, want := range []string{"version", "metrics --json", "report --summary", "gc --plan", "explain <resource>", "gc --execute <absolute path of the plan file>"} {
		if _, ok := cmds[want]; !ok {
			t.Errorf("the skill should name orca %s", want)
		}
	}
	for line, where := range cmds {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue // the word orca alone
		}
		if words[0] == "version" || line == "<version> (commit <commit>)" || line == "dev" {
			continue // no flags; orca version's output, quoted
		}
		n := 1
		text, ok := "", false
		if len(words) > 1 && !strings.HasPrefix(words[1], "-") && !strings.HasPrefix(words[1], "<") {
			if text, ok = usage(words[0], words[1]); ok {
				n = 2
			}
		}
		if !ok {
			if text, ok = usage(words[0]); !ok {
				t.Errorf("%v: orca %s: no such command", where, line)
				continue
			}
		}
		if name := strings.Join(words[:n], " "); !slices.Contains(released, name) {
			t.Errorf("%v: orca %s: not in Orca %s, the skill's minimum version", where, name, m.Metadata["orca-min-version"])
		}
		var sets []string
		for i, w := range words[n:] {
			if !strings.HasPrefix(w, "--") {
				continue
			}
			flag := strings.SplitN(strings.TrimPrefix(w, "--"), "=", 2)[0]
			if !regexp.MustCompile(`(?m)^  -` + regexp.QuoteMeta(flag) + `( |$)`).MatchString(text) {
				t.Errorf("%v: orca %s: no flag --%s", where, line, flag)
			}
			if flag == "set" && n+i+1 < len(words) {
				sets = append(sets, words[n+i+1])
			}
		}
		if len(sets) > 0 {
			if _, err := config.Load("", sets...); err != nil {
				t.Errorf("%v: orca %s: %v", where, line, err)
			}
		}
	}
}

// Every --set the skill suggests, also outside a full command line, is a
// valid configuration key and value.
func TestSkillSettingsAreValid(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	files, _ := filepath.Glob(filepath.Join(skillDir, "references", "*.md"))
	files = append(files, filepath.Join(skillDir, "SKILL.md"))
	set := regexp.MustCompile("--set ([^\\s`]+)")
	n := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range set.FindAllStringSubmatch(string(b), -1) {
			n++
			if _, err := config.Load("", m[1]); err != nil {
				t.Errorf("%s: --set %s: %v", filepath.Base(f), m[1], err)
			}
		}
	}
	if n < 3 {
		t.Errorf("found %d --set values, expected the skill's options", n)
	}
}
