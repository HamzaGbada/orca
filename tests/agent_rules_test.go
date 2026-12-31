package tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The harness rules in integrations/ (07-a §6, step 108.3) enforce the
// skill's rules: each harness's matching is reimplemented here from its
// documentation, and the same commands are checked against both files.
// Checked by hand against the harnesses: codex execpolicy check (Codex
// 0.166.0) gives the same decisions.

const (
	claudeSettings = "../integrations/claude-code/settings.json"
	codexRules     = "../integrations/codex/orca.rules"
)

// A command's outcome under a harness's rules.
const (
	blocked = "blocked" // Claude Code deny, Codex forbidden
	asks    = "asks"    // Claude Code ask, Codex prompt
	runs    = "runs"    // allow: no prompt
	noRule  = "no rule" // the harness's default: it asks
)

// claudeDecision applies Claude Code's Bash rules: deny, then ask, then
// allow; "x *" matches x and x followed by a space, "x*" any text after
// x, and a rule without * the exact command.
func claudeDecision(t *testing.T, cmd string) string {
	b, err := os.ReadFile(claudeSettings)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Permissions struct{ Allow, Ask, Deny []string }
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("%s: %v", claudeSettings, err)
	}
	matches := func(rules []string) bool {
		for _, r := range rules {
			body, ok := strings.CutPrefix(r, "Bash(")
			if body, ok = strings.CutSuffix(body, ")"); !ok {
				t.Fatalf("%s: %q is not a Bash(...) rule", claudeSettings, r)
			}
			if p, ok := strings.CutSuffix(body, " *"); ok && (cmd == p || strings.HasPrefix(cmd, p+" ")) {
				return true
			}
			if p, ok := strings.CutSuffix(body, "*"); ok && !strings.HasSuffix(body, " *") && strings.HasPrefix(cmd, p) {
				return true
			}
			if body == cmd {
				return true
			}
		}
		return false
	}
	switch {
	case matches(s.Permissions.Deny):
		return blocked
	case matches(s.Permissions.Ask):
		return asks
	case matches(s.Permissions.Allow):
		return runs
	}
	return noRule
}

// codexDecision applies Codex's prefix rules: each pattern element is a
// word or a list of alternatives, matched against the command's words
// from the start; the strictest matching decision wins.
func codexDecision(t *testing.T, cmd string) string {
	b, err := os.ReadFile(codexRules)
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`(?ms)^prefix_rule\(\n(.*?)^\)`)
	pattern := regexp.MustCompile(`(?m)^    pattern = (\[.*\]),$`)
	decision := regexp.MustCompile(`(?m)^    decision = "(\w+)",$`)
	words := strings.Fields(cmd)
	best := noRule
	rank := map[string]int{noRule: 0, runs: 1, asks: 2, blocked: 3}
	of := map[string]string{"allow": runs, "prompt": asks, "forbidden": blocked}
	rules := rule.FindAllStringSubmatch(string(b), -1)
	if len(rules) == 0 {
		t.Fatalf("%s: no prefix_rule", codexRules)
	}
	for _, r := range rules {
		p, d := pattern.FindStringSubmatch(r[1]), decision.FindStringSubmatch(r[1])
		if p == nil || d == nil || of[d[1]] == "" {
			t.Fatalf("%s: a rule without a one-line pattern or a known decision:\n%s", codexRules, r[1])
		}
		var elems []any
		if err := json.Unmarshal([]byte(p[1]), &elems); err != nil {
			t.Fatalf("%s: pattern %s: %v", codexRules, p[1], err)
		}
		ok := len(words) >= len(elems)
		for i := 0; ok && i < len(elems); i++ {
			switch e := elems[i].(type) {
			case string:
				ok = words[i] == e
			case []any:
				ok = slices.Contains(e, any(words[i]))
			default:
				t.Fatalf("%s: pattern %s", codexRules, p[1])
			}
		}
		if ok && rank[of[d[1]]] > rank[best] {
			best = of[d[1]]
		}
	}
	return best
}

// forbiddenDocker are the docker commands a file tells the agent never to
// run: the inline code spans "docker ..." in its "Never delete" paragraph.
func forbiddenDocker(t *testing.T, file string) []string {
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, block := range skillBlocks(string(b)) {
		if !strings.Contains(block, "delete Docker resources any other way") {
			continue
		}
		for _, m := range regexp.MustCompile("`(docker [a-z ]+)`").FindAllStringSubmatch(block, -1) {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

func TestAgentRules(t *testing.T) {
	docker := forbiddenDocker(t, filepath.Join(skillDir, "SKILL.md"))
	if len(docker) < 9 {
		t.Fatalf("SKILL.md forbids %d docker commands: %v", len(docker), docker)
	}
	if got := forbiddenDocker(t, agentsSnippet); !slices.Equal(got, docker) {
		t.Errorf("the AGENTS.md snippet forbids %v, the skill %v", got, docker)
	}

	// want: the outcome under both harnesses; "not runs" accepts blocked,
	// asks or no rule.
	cases := map[string]string{
		"orca gc --execute /tmp/x/gc-plan.yaml":                               blocked,
		"orca gc -execute /tmp/x/gc-plan.yaml":                                blocked,
		"orca gc --interactive":                                               blocked,
		"orca gc -interactive":                                                blocked,
		"orca gc --plan":                                                      asks,
		"orca gc --plan --all --include-review":                               asks,
		"orca gc -execute=/tmp/x/gc-plan.yaml":                                "not runs",
		"orca gc --set gc.volumes.enabled=true --execute /tmp/x/gc-plan.yaml": "not runs",
		"orca recover":                                                        "not runs",
		"orca daemon run":                                                     "not runs",
		"docker ps -a":                                                        noRule,
		"docker images":                                                       noRule,
		"docker volume ls":                                                    noRule,
		"docker system df":                                                    noRule,
		"docker system":                                                       noRule,
	}
	for _, d := range docker {
		cases[d] = blocked
		cases[d+" -f"] = blocked
	}
	// Every read-only orca command the agent is told to run runs without
	// a prompt.
	for _, u := range orcaUses(t) {
		if w := strings.Fields(u.args); len(w) > 0 && slices.Contains([]string{"version", "info", "metrics", "report", "plan", "explain"}, w[0]) {
			cases["orca "+u.args] = runs
		}
	}
	for cmd, want := range cases {
		for harness, got := range map[string]string{"Claude Code": claudeDecision(t, cmd), "Codex": codexDecision(t, cmd)} {
			if got != want && (want != "not runs" || got == runs) {
				t.Errorf("%s: %s: %s, want %s", harness, cmd, got, want)
			}
		}
	}
}
