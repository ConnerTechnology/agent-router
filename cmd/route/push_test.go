package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const checkpointURL = "https://github.com/ConnerTechnology/star-railroad-entire.git"

type pushEnv struct {
	*env
	remote string // a bare repo standing in for the checkpoint repo
}

// newPushEnv gives the project a checkpoint remote and points its GitHub URL
// at a local bare repo through git's own url.<base>.insteadOf, so route push
// runs exactly as it does against GitHub.
func newPushEnv(t *testing.T) *pushEnv {
	t.Helper()
	e := &pushEnv{env: newEnv(t), remote: filepath.Join(t.TempDir(), "remote.git")}
	gitT(t, "", "init", "-q", "--bare", e.remote)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+e.remote+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", checkpointURL)
	e.writeSettings(t, `{"enabled":true,"strategy_options":{"checkpoint_remote":{"provider":"github","repo":"ConnerTechnology/star-railroad-entire"}}}`)
	return e
}

func (inst *pushEnv) writeSettings(t *testing.T, settings string) {
	t.Helper()
	os.MkdirAll(filepath.Join(inst.project, ".entire"), 0o700)
	if err := os.WriteFile(filepath.Join(inst.project, ".entire", "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (inst *pushEnv) appendLog(t *testing.T, lines ...string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(inst.logPath()), 0o700)
	file, err := os.OpenFile(inst.logPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, line := range lines {
		file.WriteString(line + "\n")
	}
}

func (inst *pushEnv) push(t *testing.T) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := run(t.Context(), []string{"push", "--project", inst.project}, &stdout)
	return stdout.String(), err
}

// branch returns the remote log branch's tip and its one file, or "" when the
// branch does not exist.
func (inst *pushEnv) branch(t *testing.T) (tip string, files []string, content string) {
	t.Helper()
	tip, err := gitOut(inst.remote, "rev-parse", "--verify", "-q", "refs/heads/agent-router/log")
	if err != nil {
		return "", nil, ""
	}
	files = strings.Fields(gitT(t, inst.remote, "ls-tree", "--name-only", tip))
	content = gitT(t, inst.remote, "show", tip+":ConnerTechnology-star-railroad.jsonl")
	return tip, files, content
}

func gitOut(dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitOut(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func TestPushCreatesTheLogBranchWithTheLogAsItsOneFile(t *testing.T) {
	e := newPushEnv(t)
	e.appendLog(t, `{"id":"2026-12-14-0001"}`, `{"record":"run","decision":"2026-12-14-0001"}`)
	out, err := e.push(t)
	if err != nil {
		t.Fatal(err)
	}
	tip, files, content := e.branch(t)
	if tip == "" {
		t.Fatalf("no agent-router/log branch on the remote; route printed %q", out)
	}
	if strings.Join(files, ",") != "ConnerTechnology-star-railroad.jsonl" {
		t.Errorf("branch files = %v, want only the log", files)
	}
	local, _ := os.ReadFile(e.logPath())
	if content != strings.TrimSpace(string(local)) {
		t.Errorf("branch log = %q, want %q", content, local)
	}
	if !strings.Contains(out, "pushed 2 new lines") {
		t.Errorf("output = %q, want it to say 2 lines were pushed", out)
	}
	cache := filepath.Join(e.stateDir, "agent-router", "push", "ConnerTechnology-star-railroad.git")
	if _, err := os.Stat(cache); err != nil {
		t.Errorf("no push cache under the state dir: %v", err)
	}
	if entries, _ := os.ReadDir(e.project); len(entries) != 2 { // .git and .entire
		t.Errorf("push wrote into the project: %v", entries)
	}
}

func TestSecondPushFastForwards(t *testing.T) {
	e := newPushEnv(t)
	e.appendLog(t, `{"id":"2026-12-14-0001"}`)
	if _, err := e.push(t); err != nil {
		t.Fatal(err)
	}
	first, _, _ := e.branch(t)
	e.appendLog(t, `{"id":"2026-12-14-0002"}`)
	out, err := e.push(t)
	if err != nil {
		t.Fatal(err)
	}
	second, _, content := e.branch(t)
	if parent := gitT(t, e.remote, "rev-parse", second+"^"); parent != first {
		t.Errorf("new tip's parent = %s, want the first push %s", parent, first)
	}
	if content != "{\"id\":\"2026-12-14-0001\"}\n{\"id\":\"2026-12-14-0002\"}" {
		t.Errorf("branch log = %q", content)
	}
	if !strings.Contains(out, "pushed 1 new lines") {
		t.Errorf("output = %q, want 1 new line", out)
	}
}

func TestPushWithNoNewLinesChangesNothing(t *testing.T) {
	e := newPushEnv(t)
	e.appendLog(t, `{"id":"2026-12-14-0001"}`)
	if _, err := e.push(t); err != nil {
		t.Fatal(err)
	}
	before, _, _ := e.branch(t)
	out, err := e.push(t)
	if err != nil {
		t.Fatal(err)
	}
	if after, _, _ := e.branch(t); after != before {
		t.Errorf("tip moved from %s to %s with no new lines", before, after)
	}
	if !strings.Contains(out, "up to date") {
		t.Errorf("output = %q, want up to date", out)
	}
}

func TestPushWithoutACheckpointRemoteFails(t *testing.T) {
	for name, settings := range map[string]string{
		"no settings file":         "",
		"no checkpoint remote":     `{"enabled":true}`,
		"empty checkpoint remote":  `{"strategy_options":{"checkpoint_remote":{}}}`,
		"unsupported provider set": `{"strategy_options":{"checkpoint_remote":{"provider":"gitlab","repo":"a/b"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newPushEnv(t)
			if settings == "" {
				os.Remove(filepath.Join(e.project, ".entire", "settings.json"))
			} else {
				e.writeSettings(t, settings)
			}
			e.appendLog(t, `{"id":"2026-12-14-0001"}`)
			_, err := e.push(t)
			if err == nil || !strings.Contains(err.Error(), "checkpoint remote") {
				t.Fatalf("err = %v, want one naming the missing checkpoint remote", err)
			}
			if tip, _, _ := e.branch(t); tip != "" {
				t.Errorf("pushed %s anyway", tip)
			}
		})
	}
}

func TestPushRefusesWhenTheRemoteBranchMoved(t *testing.T) {
	e := newPushEnv(t)
	e.appendLog(t, `{"id":"2026-12-14-0001"}`)
	if _, err := e.push(t); err != nil {
		t.Fatal(err)
	}
	// Another machine pushes its own line on top.
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, "", "clone", "-q", "-b", "agent-router/log", e.remote, other)
	os.WriteFile(filepath.Join(other, "ConnerTechnology-star-railroad.jsonl"), []byte("{\"id\":\"2026-12-14-0001\"}\n{\"id\":\"from-another-machine\"}\n"), 0o600)
	gitT(t, other, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "other")
	gitT(t, other, "push", "-q", "origin", "agent-router/log")
	moved, _, _ := e.branch(t)

	e.appendLog(t, `{"id":"2026-12-14-0002"}`)
	_, err := e.push(t)
	if err == nil || !strings.Contains(err.Error(), "Nothing was pushed") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if tip, _, _ := e.branch(t); tip != moved {
		t.Errorf("remote tip changed from %s to %s", moved, tip)
	}
}

func TestPushLeavesOtherRemoteRefsAlone(t *testing.T) {
	e := newPushEnv(t)
	// The remote already holds an Entire checkpoint and a main branch.
	seed := filepath.Join(t.TempDir(), "seed")
	gitT(t, "", "init", "-q", seed)
	os.WriteFile(filepath.Join(seed, "a"), []byte("a"), 0o600)
	gitT(t, seed, "add", "a")
	gitT(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "seed")
	gitT(t, seed, "push", "-q", e.remote, "HEAD:refs/heads/main", "HEAD:refs/entire/checkpoints/00/01ABC")
	refs := func() string {
		return gitT(t, e.remote, "for-each-ref", "--format=%(refname) %(objectname)", "--exclude=refs/heads/agent-router/log")
	}
	before := refs()

	e.appendLog(t, `{"id":"2026-12-14-0001"}`)
	if _, err := e.push(t); err != nil {
		t.Fatal(err)
	}
	e.appendLog(t, `{"id":"2026-12-14-0002"}`)
	if _, err := e.push(t); err != nil {
		t.Fatal(err)
	}
	if after := refs(); after != before {
		t.Errorf("other refs changed:\nbefore %s\nafter  %s", before, after)
	}
}

func TestPlanPush(t *testing.T) {
	for _, c := range []struct {
		remote string
		exists bool
		local  string
		want   logPush
	}{
		{"", false, "a\n", createBranch},
		{"a\n", true, "a\n", upToDate},
		{"a\n", true, "a\nb\n", fastForward},
		{"a\nx\n", true, "a\nb\n", diverged},
		{"a\nb\n", true, "a\n", diverged},
	} {
		if got := planPush([]byte(c.remote), c.exists, []byte(c.local)); got != c.want {
			t.Errorf("planPush(%q, %v, %q) = %v, want %v", c.remote, c.exists, c.local, got, c.want)
		}
	}
}
