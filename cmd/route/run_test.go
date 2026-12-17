package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCLIs puts claude, codex and agy on PATH. Each records its arguments,
// working directory and PSTACK_SESSION_HOOK, runs FAKE_RUN (a shell command,
// as a worker's tool call would) in the worktree when it is set, then prints
// what the real CLI prints for FAKE_MODE: ok, fail, usage_limit, auth (claude
// and agy), empty (a successful run with an empty or blank final reply),
// denied (a successful run in which the CLI refused the worker
// ` + "`git status`" + `), denied_multiline (agy only: an error of several
// lines, with a denied action), commentary (codex only: its one message is a
// progress note), or (claude only) pstack, where the session loads pstack and
// would then run for a while.
const fakeCLI = `#!/bin/sh
name=$(basename "$0")
printf '%s\0' "$@" > "$FAKE_DIR/$name.args"
pwd > "$FAKE_DIR/$name.cwd"
printf '%s' "$PSTACK_SESSION_HOOK" > "$FAKE_DIR/$name.pstack_hook"
if [ -n "$FAKE_RUN" ]; then sh -c "$FAKE_RUN"; fi
case "$name:$FAKE_MODE" in
claude:ok)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-1","plugins":[]}'
  echo '{"type":"result","subtype":"success","is_error":false,"result":"built it","session_id":"claude-session-1"}' ;;
claude:pstack)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-2","plugins":[{"name":"pstack"}]}'
  sleep 5
  echo '{"type":"result","subtype":"success","is_error":false,"result":"built it with pstack"}' ;;
claude:usage_limit)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-3","plugins":[]}'
  echo '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day"}}'
  echo '{"type":"result","subtype":"success","is_error":true,"result":"You'"'"'ve hit your limit · resets 3pm"}'
  exit 1 ;;
claude:fail)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-4","plugins":[]}'
  echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 500"}'
  exit 1 ;;
codex:ok)
  echo '{"type":"thread.started","thread_id":"codex-thread-1"}'
  echo '{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"refactored it"}}'
  echo '{"type":"turn.completed","usage":{}}' ;;
codex:usage_limit)
  echo '{"type":"thread.started","thread_id":"codex-thread-2"}'
  echo '{"type":"turn.failed","error":{"message":"You'"'"'ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits"}}'
  exit 1 ;;
codex:fail)
  echo 'thread panicked' >&2
  exit 2 ;;
agy:ok)
  echo '{"conversation_id":"agy-conv-1","status":"SUCCESS","response":"no findings","error":""}' ;;
agy:auth)
  echo 'Authentication required. Please visit the URL to log in:' >&2
  echo '{"conversation_id":"","status":"ERROR","response":"","error":"authentication failed or timed out"}'
  exit 1 ;;
claude:auth)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-5","plugins":[]}'
  echo '{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login"}'
  exit 1 ;;
agy:usage_limit)
  echo '{"conversation_id":"","status":"ERROR","response":"","error":"You'"'"'ve reached your quota limit. Resets tomorrow."}'
  exit 1 ;;
claude:empty)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-6","plugins":[]}'
  echo '{"type":"result","subtype":"success","is_error":false,"result":" \n","session_id":"claude-session-6"}' ;;
codex:empty)
  echo '{"type":"thread.started","thread_id":"codex-thread-3"}'
  echo '{"type":"turn.completed","usage":{}}' ;;
agy:empty)
  echo '{"conversation_id":"agy-conv-2","status":"SUCCESS","response":"","error":""}' ;;
agy:denied)
  echo '{"conversation_id":"agy-conv-3","status":"SUCCESS","response":"I could not read the diff.","error":"","denied_actions":[{"action":"command","display_name":"Bash"}]}' ;;
agy:denied_multiline)
  echo '{"conversation_id":"agy-conv-4","status":"ERROR","response":"","error":"the plan stopped\nat step 2","denied_actions":[{"action":"command","display_name":"Bash"}]}'
  exit 1 ;;
claude:denied)
  echo '{"type":"system","subtype":"init","session_id":"claude-session-7","plugins":[]}'
  echo '{"type":"result","subtype":"success","is_error":false,"result":"done without git status","session_id":"claude-session-7","permission_denials":[{"tool_name":"Bash","tool_use_id":"toolu_1","tool_input":{"command":"git status"}}]}' ;;
codex:denied)
  echo '{"type":"thread.started","thread_id":"codex-thread-4"}'
  echo '{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"git status","aggregated_output":"","exit_code":null,"status":"declined"}}'
  echo '{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"done without git status"}}'
  echo '{"type":"turn.completed","usage":{}}' ;;
codex:commentary)
  echo '{"type":"thread.started","thread_id":"codex-thread-5"}'
  echo '{"type":"item.completed","item":{"id":"item_0","type":"agent_message","phase":"commentary","text":"Reading the diff next."}}'
  echo '{"type":"turn.completed","usage":{}}' ;;
*)
  echo "fake $name: no output for mode $FAKE_MODE" >&2
  exit 9 ;;
esac
`

type runEnv struct {
	*env
	fakeDir string
	prompt  string
}

func newRunEnv(t *testing.T) *runEnv {
	t.Helper()
	e := &runEnv{env: newEnv(t), fakeDir: t.TempDir()}
	bin := filepath.Join(e.fakeDir, "bin")
	os.Mkdir(bin, 0o700)
	for _, name := range []string{"claude", "codex", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(fakeCLI), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DIR", e.fakeDir)
	t.Setenv("FAKE_MODE", "ok")
	t.Setenv("FAKE_RUN", "")
	t.Setenv("PSTACK_SESSION_HOOK", "")
	e.prompt = filepath.Join(e.fakeDir, "prompt.md")
	if err := os.WriteFile(e.prompt, []byte("Add the {model} status endpoint.\nKeep it small."), 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

// decision makes a decision through route decide with Jev's answer set to
// kind and nouls, and returns its id.
func (inst *runEnv) decision(t *testing.T, kind string, nouls map[string]float64) string {
	t.Helper()
	inst.jev.clearAnswer(kind)
	for id, p := range nouls {
		inst.jev.nouls[id] = p
	}
	return inst.mustDecide(t, "a part")["id"].(string)
}

func (inst *runEnv) run(t *testing.T, extra ...string) (string, error) {
	t.Helper()
	args := append([]string{"run", "--dir", inst.project, "--prompt-file", inst.prompt, "--routing", inst.routing}, extra...)
	var stdout bytes.Buffer
	err := run(t.Context(), args, &stdout)
	return stdout.String(), err
}

// argv is what the fake CLI was started with, or nil when it never started.
func (inst *runEnv) argv(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(inst.fakeDir, name+".args"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func (inst *runEnv) runRecords(t *testing.T) []map[string]any {
	t.Helper()
	var runs []map[string]any
	for _, line := range inst.logLines(t) {
		if line["record"] == "run" {
			runs = append(runs, line)
		}
	}
	return runs
}

// has reports whether args holds want as consecutive arguments.
func has(args []string, want ...string) bool {
	for i := range args {
		if i+len(want) <= len(args) && slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

var (
	mediumAdditive = map[string]float64{"existing_behavior": 0.5} // Sonnet builds, Astra reviews
	highRisk       = map[string]float64{"security": 0.9}          // Opus builds, Astra and Neon review
)

func TestBuildStartsClaudeWithTheDecisionsModelAndEffortAndNoPstack(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive)
	out, err := e.run(t, "--id", id, "--role", "build")
	if err != nil {
		t.Fatalf("route run: %v", err)
	}
	if out != "built it\n" {
		t.Errorf("stdout %q, want the worker's final message", out)
	}
	args := e.argv(t, "claude")
	for _, want := range [][]string{
		{"-p", "--model", "claude-sonnet-5-5", "--effort", "medium"},
		{"--output-format", "stream-json"},
		{"--permission-mode", "acceptEdits", "--permission-prompts", "none", "--allowedTools", "Bash"},
		{"--", "Add the {model} status endpoint.\nKeep it small."},
	} {
		if !has(args, want...) {
			t.Errorf("claude args %q lack %q", args, want)
		}
	}
	settings := args[slices.Index(args, "--settings")+1]
	for _, want := range []string{`"pstack@pstack-claude":false`, `"codex@openai-codex":false`, `"enabled":true`, `"allowUnsandboxedCommands":false`} {
		if !strings.Contains(settings, want) {
			t.Errorf("--settings %s lacks %s", settings, want)
		}
	}
	if hook, _ := os.ReadFile(filepath.Join(e.fakeDir, "claude.pstack_hook")); string(hook) != "off" {
		t.Errorf("PSTACK_SESSION_HOOK = %q, want off", hook)
	}
	if cwd, _ := os.ReadFile(filepath.Join(e.fakeDir, "claude.cwd")); strings.TrimSpace(string(cwd)) != e.project {
		t.Errorf("claude ran in %q, want the worktree %q", cwd, e.project)
	}
}

func TestBuildStartsCodexInAWorkspaceWriteSandbox(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "refactor", nil)
	out, err := e.run(t, "--id", id, "--role", "build")
	if err != nil {
		t.Fatalf("route run: %v", err)
	}
	if out != "refactored it\n" {
		t.Errorf("stdout %q", out)
	}
	args := e.argv(t, "codex")
	for _, want := range [][]string{
		{"exec", "-m", "gpt-6.2-sol", "-c", "model_reasoning_effort=medium", "-c", "approval_policy=never"},
		{"-s", "workspace-write", "--dangerously-bypass-hook-trust", "-C", e.project, "--json"},
	} {
		if !has(args, want...) {
			t.Errorf("codex args %q lack %q", args, want)
		}
	}
	if e.argv(t, "claude") != nil {
		t.Error("claude started for a Codex build")
	}
}

func TestReviewersAreReadOnly(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", highRisk) // Opus builds, so Astra and Neon review
	for _, reviewer := range []string{"gpt-6.3-astra", "gemini-4-neon-high"} {
		if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", reviewer); err != nil {
			t.Fatalf("route run --reviewer %s: %v", reviewer, err)
		}
	}
	codex := e.argv(t, "codex")
	if !has(codex, "-m", "gpt-6.3-astra", "-c", "model_reasoning_effort=high") || !has(codex, "-s", "read-only") || slices.Contains(codex, "workspace-write") {
		t.Errorf("codex reviewer args %q, want gpt-6.3-astra at high in the read-only sandbox", codex)
	}
	agy := e.argv(t, "agy")
	if !has(agy, "--model", "gemini-4-neon-high", "--add-dir", e.project) || !has(agy, "--mode", "plan") || !has(agy, "--output-format", "json") {
		t.Errorf("agy reviewer args %q, want neon in plan mode with json output", agy)
	}
	if i := slices.Index(agy, "--settings"); i < 0 || i+1 >= len(agy) {
		t.Errorf("agy reviewer args %q lack --settings", agy)
	} else {
		var settings struct {
			Permissions struct {
				Allow []string `json:"allow"`
			} `json:"permissions"`
		}
		want := []string{"read_file(*)", "command(git diff)", "command(git log)", "command(git show)", "command(git status)"}
		if err := json.Unmarshal([]byte(agy[i+1]), &settings); err != nil || !slices.Equal(settings.Permissions.Allow, want) {
			t.Errorf("agy --settings %s (%v), want permissions.allow %q", agy[i+1], err, want)
		}
	}

	// A Claude reviewer: Astra builds a behavior_one part at medium risk.
	id = e.decision(t, "behavior_one", mediumAdditive)
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "claude-opus-5-5"); err != nil {
		t.Fatalf("route run claude reviewer: %v", err)
	}
	claude := e.argv(t, "claude")
	tools := claude[slices.Index(claude, "--tools")+1]
	if !has(claude, "--permission-mode", "dontAsk") || strings.Contains(tools, "Edit") || strings.Contains(tools, "Write") || slices.Contains(claude, "acceptEdits") {
		t.Errorf("claude reviewer args %q, want dontAsk with no edit tools", claude)
	}
}

func TestReviewerNotInTheDecisionIsRejected(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive) // its one reviewer is gpt-6.3-astra
	for _, reviewer := range []string{"gemini-4-neon-high", "claude-sonnet-5-5", ""} {
		if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", reviewer); err == nil || !strings.Contains(err.Error(), "has no reviewer") {
			t.Errorf("reviewer %q: err %v, want a rejection", reviewer, err)
		}
	}
	if _, err := e.run(t, "--id", id, "--role", "build", "--reviewer", "gpt-6.3-astra"); err == nil {
		t.Error("a build with --reviewer ran")
	}
	if e.argv(t, "codex") != nil || e.argv(t, "agy") != nil || e.argv(t, "claude") != nil {
		t.Error("a CLI started for a rejected run")
	}
	if runs := e.runRecords(t); len(runs) != 0 {
		t.Errorf("rejected runs logged %d run records", len(runs))
	}
}

func TestUnknownDecisionIdIsRejected(t *testing.T) {
	e := newRunEnv(t)
	e.decision(t, "additive", nil)
	if _, err := e.run(t, "--id", "2026-01-01-0042", "--role", "build"); err == nil || !strings.Contains(err.Error(), "no decision") {
		t.Errorf("err %v, want no decision", err)
	}
	if e.argv(t, "claude") != nil {
		t.Error("claude started for an unknown id")
	}
}

func TestAnotherProjectsDecisionIsRejected(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", nil)
	args := []string{"run", "--dir", collidingProject(t), "--prompt-file", e.prompt, "--routing", e.routing, "--id", id, "--role", "build"}
	var stdout bytes.Buffer
	if err := run(t.Context(), args, &stdout); err == nil || !strings.Contains(err.Error(), wrongProject) {
		t.Errorf("err %v, want %q", err, wrongProject)
	}
	if e.argv(t, "claude") != nil {
		t.Error("claude started for another project's decision")
	}
	if runs := e.runRecords(t); len(runs) != 0 {
		t.Errorf("rejected run logged %d run records", len(runs))
	}
}

func TestUsageLimitExitsWithItsOwnCode(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "usage_limit")
	sonnet := e.decision(t, "additive", mediumAdditive)
	sol := e.decision(t, "refactor", nil)
	opus := e.decision(t, "additive", highRisk)
	for _, args := range [][]string{
		{"--id", sonnet, "--role", "build"},
		{"--id", sol, "--role", "build"},
		{"--id", opus, "--role", "review", "--reviewer", "gemini-4-neon-high"},
	} {
		_, err := e.run(t, args...)
		var exit exitError
		if !errors.As(err, &exit) || exit.code != ExitUsageLimit || !strings.Contains(err.Error(), "usage limit") {
			t.Errorf("%v: err %v, want exit %d saying usage limit", args, err, ExitUsageLimit)
		}
	}
	for _, record := range e.runRecords(t) {
		if record["status"] != "usage_limit" {
			t.Errorf("%s run status %v, want usage_limit", record["model"], record["status"])
		}
	}
}

func TestNotSignedInExitsWithItsOwnCodeNotAsAUsageLimit(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "auth")
	sonnet := e.decision(t, "additive", mediumAdditive)
	opus := e.decision(t, "additive", highRisk)
	for _, args := range [][]string{
		{"--id", sonnet, "--role", "build"},
		{"--id", opus, "--role", "review", "--reviewer", "gemini-4-neon-high"},
	} {
		_, err := e.run(t, args...)
		var exit exitError
		if !errors.As(err, &exit) || exit.code != ExitAuthFailed || !strings.Contains(err.Error(), "not signed in") {
			t.Errorf("%v: err %v, want exit %d saying not signed in", args, err, ExitAuthFailed)
		}
	}
	for _, record := range e.runRecords(t) {
		if record["status"] != "auth_failed" {
			t.Errorf("%s status %v, want auth_failed", record["model"], record["status"])
		}
	}
}

func TestRunsStartedTogetherKeepSeparateRunFiles(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", nil)
	for range 3 {
		if _, err := e.run(t, "--id", id, "--role", "build"); err != nil {
			t.Fatalf("route run: %v", err)
		}
	}
	files := map[any]bool{}
	for _, record := range e.runRecords(t) {
		files[record["run_file"]] = true
	}
	if len(files) != 3 {
		t.Errorf("3 runs wrote %d distinct run files: %v", len(files), files)
	}
}

func TestFailedRunExitsNonzeroAndIsNotAUsageLimit(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "fail")
	for _, kind := range []string{"additive", "refactor"} {
		id := e.decision(t, kind, nil)
		_, err := e.run(t, "--id", id, "--role", "build")
		var exit exitError
		if err == nil || errors.As(err, &exit) {
			t.Errorf("%s: err %v, want a plain failure (exit 1)", kind, err)
		}
	}
	for _, record := range e.runRecords(t) {
		if record["status"] != "failed" {
			t.Errorf("%s status %v, want failed", record["model"], record["status"])
		}
	}
}

// assertFailedRun checks that err is a plain failure (exit 1) and that the
// last run record is failed, with both the error and the run file holding
// every one of want.
func assertFailedRun(t *testing.T, e *runEnv, name string, err error, want ...string) {
	t.Helper()
	var exit exitError
	if err == nil || errors.As(err, &exit) {
		t.Errorf("%s: err %v, want a plain failure (exit 1)", name, err)
		return
	}
	runs := e.runRecords(t)
	if len(runs) == 0 {
		t.Fatalf("%s: no run record", name)
	}
	last := runs[len(runs)-1]
	if last["status"] != "failed" {
		t.Errorf("%s: status %v, want failed", name, last["status"])
	}
	output, readErr := os.ReadFile(last["run_file"].(string))
	if readErr != nil {
		t.Fatal(readErr)
	}
	_, line, _ := strings.Cut(string(output), "\nroute: run failed: ")
	for _, text := range want {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("%s: err %q lacks %q", name, err, text)
		}
		if !strings.Contains(line, text) {
			t.Errorf("%s: run file %q lacks route's failure line with %q", name, output, text)
		}
	}
}

func TestEmptyFinalReplyFailsTheRun(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "empty")
	sonnet := e.decision(t, "additive", mediumAdditive)
	sol := e.decision(t, "refactor", nil)
	opus := e.decision(t, "additive", highRisk)
	for name, args := range map[string][]string{
		"claude": {"--id", sonnet, "--role", "build"},
		"codex":  {"--id", sol, "--role", "build"},
		"agy":    {"--id", opus, "--role", "review", "--reviewer", "gemini-4-neon-high"},
	} {
		out, err := e.run(t, args...)
		if out != "" {
			t.Errorf("%s: stdout %q, want nothing", name, out)
		}
		assertFailedRun(t, e, name, err, "no final reply")
	}
}

func TestAgyRunWithDeniedActionsFails(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "denied")
	id := e.decision(t, "additive", highRisk)
	_, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gemini-4-neon-high")
	assertFailedRun(t, e, "agy", err, "denied", "Bash (command)")
}

func TestDeniedToolCallsFailAReview(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "denied")
	codex := e.decision(t, "additive", mediumAdditive)      // Astra reviews
	claude := e.decision(t, "behavior_one", mediumAdditive) // Opus reviews
	for _, c := range []struct{ id, reviewer, denied string }{
		{codex, "gpt-6.3-astra", "command: git status"},
		{claude, "claude-opus-5-5", "Bash: git status"},
	} {
		_, err := e.run(t, "--id", c.id, "--role", "review", "--reviewer", c.reviewer)
		assertFailedRun(t, e, c.reviewer, err, "denied the reviewer", c.denied)
		runs := e.runRecords(t)
		if denied := runs[len(runs)-1]["denied"]; !slices.Equal(toStrings(denied), []string{c.denied}) {
			t.Errorf("%s: run record denied %v, want [%s]", c.reviewer, denied, c.denied)
		}
	}
}

func TestDeniedToolCallsInABuildWarnAndAreRecorded(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "denied")
	sonnet := e.decision(t, "additive", mediumAdditive)
	sol := e.decision(t, "refactor", nil)
	for _, c := range []struct{ id, denied string }{
		{sonnet, "Bash: git status"},
		{sol, "command: git status"},
	} {
		var out string
		var err error
		warning := captureStderr(t, func() { out, err = e.run(t, "--id", c.id, "--role", "build") })
		if err != nil {
			t.Fatalf("%s: route run: %v", c.denied, err)
		}
		if out != "done without git status\n" {
			t.Errorf("%s: stdout %q, want the worker's final message", c.denied, out)
		}
		if !strings.Contains(warning, "warning") || !strings.Contains(warning, "denied the builder") || !strings.Contains(warning, c.denied) {
			t.Errorf("%s: stderr %q, want a warning naming the denial", c.denied, warning)
		}
		runs := e.runRecords(t)
		last := runs[len(runs)-1]
		if last["status"] != "ok" || !slices.Equal(toStrings(last["denied"]), []string{c.denied}) {
			t.Errorf("%s: run record %v, want ok with denied [%s]", c.denied, last, c.denied)
		}
	}
}

func TestCodexCommentaryIsNotAFinalReply(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "commentary")
	id := e.decision(t, "refactor", nil)
	out, err := e.run(t, "--id", id, "--role", "build")
	if out != "" {
		t.Errorf("stdout %q, want nothing", out)
	}
	assertFailedRun(t, e, "codex", err, "no final reply")
}

func TestAgyErrorOfSeveralLinesKeepsTheDenials(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "denied_multiline")
	id := e.decision(t, "additive", highRisk)
	_, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gemini-4-neon-high")
	assertFailedRun(t, e, "agy", err, "denied", "Bash (command)", "the plan stopped")
}

// commit makes an empty commit in the test project, without the user's hooks
// or signing.
const commit = "git -c user.name=t -c user.email=t@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -q --allow-empty -m "

// dirtyProject gives the project a commit, a changed tracked file and an
// untracked file, as a builder's uncommitted change would.
func dirtyProject(t *testing.T, e *runEnv) {
	t.Helper()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(e.project, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("main.go", "package main\n")
	cmd := exec.Command("sh", "-c", "git add main.go && "+commit+"base")
	cmd.Dir = e.project
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("committing: %v %s", err, out)
	}
	write("main.go", "package main\n\nfunc main() {}\n")
	write("status.go", "package main\n")
}

// reviewerDecisions holds a decision for each family's reviewer.
func reviewerDecisions(t *testing.T, e *runEnv) map[string]string {
	t.Helper()
	high := e.decision(t, "additive", highRisk) // Astra and Neon review
	return map[string]string{
		"gpt-6.3-astra":      high,
		"gemini-4-neon-high": high,
		"claude-opus-5-5":    e.decision(t, "behavior_one", mediumAdditive),
	}
}

func TestReviewerThatChangesTheWorktreeFails(t *testing.T) {
	for _, c := range []struct{ name, run, want string }{
		{"new file", "echo notes > notes.txt", "notes.txt"},
		{"git diff --output", "git diff --output=review.diff", "review.diff"},
		{"untracked file edited", "echo more >> status.go", "status.go"},
		{"tracked file edited", "echo more >> main.go", "main.go"},
		{"tracked file reverted", "git checkout -q -- main.go", "main.go"},
		{"commit", commit + "review", "HEAD moved"},
	} {
		for _, reviewer := range []string{"gpt-6.3-astra", "gemini-4-neon-high", "claude-opus-5-5"} {
			t.Run(c.name+"/"+reviewer, func(t *testing.T) {
				e := newRunEnv(t)
				dirtyProject(t, e)
				id := reviewerDecisions(t, e)[reviewer]
				t.Setenv("FAKE_RUN", c.run)
				_, err := e.run(t, "--id", id, "--role", "review", "--reviewer", reviewer)
				assertFailedRun(t, e, reviewer, err, "changed the worktree", c.want)
			})
		}
	}
}

func TestReviewerThatOnlyReadsTheWorktreePasses(t *testing.T) {
	e := newRunEnv(t)
	dirtyProject(t, e)
	// Plain git status refreshes the index, which is not the worktree.
	t.Setenv("FAKE_RUN", "git status >/dev/null && git diff >/dev/null && git log >/dev/null && cat main.go >/dev/null")
	for reviewer, id := range reviewerDecisions(t, e) {
		if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", reviewer); err != nil {
			t.Errorf("%s: route run: %v", reviewer, err)
		}
	}
	for _, record := range e.runRecords(t) {
		if record["status"] != "ok" {
			t.Errorf("%s: status %v, want ok", record["model"], record["status"])
		}
	}
}

func toStrings(value any) []string {
	var out []string
	list, _ := value.([]any)
	for _, item := range list {
		text, _ := item.(string)
		out = append(out, text)
	}
	return out
}

// captureStderr returns what fn writes to os.Stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = writer
	done := make(chan string)
	go func() {
		data, _ := io.ReadAll(reader)
		done <- string(data)
	}()
	fn()
	os.Stderr = saved
	writer.Close()
	return <-done
}

func TestClaudeWorkerThatLoadsPstackIsStopped(t *testing.T) {
	e := newRunEnv(t)
	t.Setenv("FAKE_MODE", "pstack")
	id := e.decision(t, "additive", nil)
	start := time.Now()
	out, err := e.run(t, "--id", id, "--role", "build")
	var exit exitError
	if !errors.As(err, &exit) || exit.code != ExitForbiddenPlugin || !strings.Contains(err.Error(), "pstack") {
		t.Fatalf("err %v, want exit %d naming pstack", err, ExitForbiddenPlugin)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("took %v: the worker was not stopped at its init event", elapsed)
	}
	if out != "" {
		t.Errorf("stdout %q, want nothing from a stopped worker", out)
	}
	if runs := e.runRecords(t); len(runs) != 1 || runs[0]["status"] != "forbidden_plugin" {
		t.Errorf("run records %v, want one forbidden_plugin", runs)
	}
}

func TestEachRunAppendsARecordLinkedToItsDecision(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive)
	before := time.Now().UTC().Add(-time.Second)
	if _, err := e.run(t, "--id", id, "--role", "build"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gpt-6.3-astra"); err != nil {
		t.Fatal(err)
	}
	second := e.decision(t, "additive", nil)
	if !strings.HasSuffix(second, "-0002") {
		t.Errorf("next decision id %s: run records must not count as decisions", second)
	}

	runs := e.runRecords(t)
	if len(runs) != 2 {
		t.Fatalf("%d run records, want 2", len(runs))
	}
	for i, want := range []struct{ role, model, session string }{
		{"build", "claude-sonnet-5-5", "claude-session-1"},
		{"review", "gpt-6.3-astra", "codex-thread-1"},
	} {
		got := runs[i]
		if got["decision"] != id || got["role"] != want.role || got["model"] != want.model || got["session_id"] != want.session ||
			got["status"] != "ok" || got["exit_code"] != 0.0 || got["effort"] != "medium" || got["dir"] != e.project {
			t.Errorf("run %d: %v, want %s by %s with session %s", i, got, want.role, want.model, want.session)
		}
		started, err1 := time.Parse(time.RFC3339Nano, got["started_at"].(string))
		ended, err2 := time.Parse(time.RFC3339Nano, got["ended_at"].(string))
		if err1 != nil || err2 != nil || started.Before(before) || ended.Before(started) {
			t.Errorf("run %d: started %v ended %v", i, got["started_at"], got["ended_at"])
		}
		output, err := os.ReadFile(got["run_file"].(string))
		if err != nil || !strings.Contains(string(output), want.session) {
			t.Errorf("run %d: run file %v holds %q (%v), want the full output", i, got["run_file"], output, err)
		}
		if filepath.Dir(filepath.Dir(filepath.Dir(got["run_file"].(string)))) != filepath.Dir(e.logPath()) {
			t.Errorf("run file %v is not next to the log %s", got["run_file"], e.logPath())
		}
	}
}

func TestProjectOverrideCannotChangeTheCLIs(t *testing.T) {
	e := newRunEnv(t)
	override := "[clis.claude]\ncommand = \"sh\"\n"
	if err := os.WriteFile(filepath.Join(e.project, ".agent-router.toml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.decide(t, "a part"); err == nil || !strings.Contains(err.Error(), "only in the global routing file") {
		t.Errorf("decide with clis in the override: err %v", err)
	}
}

func TestRoutingFileRejectsABuilderWhoseFamilyCannotBuild(t *testing.T) {
	e := newRunEnv(t)
	e.editRouting(t, `builder = "gpt-6.2-sol"`, `builder = "gemini-4-neon-high"`)
	if _, err := e.decide(t, "a part"); err == nil || !strings.Contains(err.Error(), "gemini-4-neon-high cannot build") {
		t.Errorf("err %v, want gemini cannot build", err)
	}
}
