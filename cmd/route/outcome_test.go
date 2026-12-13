package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func (inst *env) outcome(t *testing.T, extra ...string) (map[string]any, error) {
	t.Helper()
	args := append([]string{"outcome", "--project", inst.project, "--routing", inst.routing}, extra...)
	var stdout bytes.Buffer
	if err := run(t.Context(), args, &stdout); err != nil {
		return nil, err
	}
	var record map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &record); err != nil {
		t.Fatalf("stdout is not a JSON record: %v\n%s", err, stdout.String())
	}
	if !strings.Contains(stdout.String(), "\n  \"id\"") {
		t.Errorf("stdout is not indented JSON:\n%s", stdout.String())
	}
	return record, nil
}

func (inst *env) mustOutcome(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	record, err := inst.outcome(t, extra...)
	if err != nil {
		t.Fatalf("route outcome %v: %v", extra, err)
	}
	return record
}

// rawLines is the log as written, one string per line.
func (inst *env) rawLines(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(inst.logPath())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (inst *env) outcomeLines(t *testing.T) []map[string]any {
	t.Helper()
	var outcomes []map[string]any
	for _, line := range inst.logLines(t) {
		if line["record"] == "outcome" {
			outcomes = append(outcomes, line)
		}
	}
	return outcomes
}

// collidingProject is a repo whose project, ConnerTechnology-star/railroad,
// shares the env project's log file, ConnerTechnology-star-railroad.jsonl.
func collidingProject(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "other")
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", "git@github.com:ConnerTechnology-star/railroad.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

const wrongProject = "belongs to project ConnerTechnology/star-railroad, not ConnerTechnology-star/railroad"

func checkOutcome(t *testing.T, record map[string]any, want map[string]any) {
	t.Helper()
	if got := record["outcome"]; !reflect.DeepEqual(got, want) {
		t.Errorf("outcome %v, want %v", got, want)
	}
}

func TestFirstOutcomeIsAppendedAndFolded(t *testing.T) {
	e := newEnv(t)
	id := e.mustDecide(t, "a part")["id"].(string)
	decisionLine := e.rawLines(t)[0]
	before := time.Now().UTC().Add(-time.Second)

	record := e.mustOutcome(t, "--id", id, "--checks-passed", "true", "--fix-rounds", "0")
	if record["id"] != id || record["builder"] != "claude-sonnet-5-5" {
		t.Errorf("printed %v, want decision %s", record, id)
	}
	checkOutcome(t, record, map[string]any{"checks_passed": true, "fix_rounds": 0.0, "redone_by": nil, "rework_after_merge": nil})

	lines := e.rawLines(t)
	if len(lines) != 2 || lines[0] != decisionLine {
		t.Fatalf("log %q: want the decision line unchanged and one outcome line after it", lines)
	}
	var outcome map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &outcome); err != nil {
		t.Fatal(err)
	}
	recordedAt, err := time.Parse(time.RFC3339Nano, outcome["recorded_at"].(string))
	if err != nil || recordedAt.Before(before) {
		t.Errorf("recorded_at %v (%v)", outcome["recorded_at"], err)
	}
	delete(outcome, "recorded_at")
	if want := map[string]any{"record": "outcome", "decision": id, "checks_passed": true, "fix_rounds": 0.0}; !reflect.DeepEqual(outcome, want) {
		t.Errorf("outcome line %v, want %v", outcome, want)
	}

	if next := e.mustDecide(t, "another part")["id"].(string); !strings.HasSuffix(next, "-0002") {
		t.Errorf("next decision id %s: outcome lines must not count as decisions", next)
	}
}

func TestLaterOutcomeSetsOnlyItsFields(t *testing.T) {
	e := newEnv(t)
	id := e.mustDecide(t, "a part")["id"].(string)
	other := e.mustDecide(t, "another part")["id"].(string)
	decisionLine := e.rawLines(t)[0]

	e.mustOutcome(t, "--id", id, "--checks-passed", "false", "--fix-rounds", "2", "--redone-by", "claude-opus-5-5")
	e.mustOutcome(t, "--id", other, "--checks-passed", "true", "--fix-rounds", "0")
	record := e.mustOutcome(t, "--id", id, "--rework-after-merge", "true")
	checkOutcome(t, record, map[string]any{"checks_passed": false, "fix_rounds": 2.0, "redone_by": "claude-opus-5-5", "rework_after_merge": true})

	record = e.mustOutcome(t, "--id", id, "--fix-rounds", "1")
	checkOutcome(t, record, map[string]any{"checks_passed": false, "fix_rounds": 1.0, "redone_by": "claude-opus-5-5", "rework_after_merge": true})

	if outcomes := e.outcomeLines(t); len(outcomes) != 4 {
		t.Errorf("%d outcome lines, want one per route outcome: %v", len(outcomes), outcomes)
	}
	if line := e.rawLines(t)[0]; line != decisionLine {
		t.Errorf("decision line changed:\n%s\nwas\n%s", line, decisionLine)
	}
	if last := e.outcomeLines(t)[3]; len(last) != 4 || last["fix_rounds"] != 1.0 {
		t.Errorf("last outcome line %v, want only the field it set", last)
	}
}

func TestOutcomeRejections(t *testing.T) {
	e := newEnv(t)
	id := e.mustDecide(t, "a part")["id"].(string)
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown id", []string{"--id", "2026-01-01-0042", "--checks-passed", "true", "--fix-rounds", "0"}, "no decision"},
		{"negative fix rounds", []string{"--id", id, "--checks-passed", "true", "--fix-rounds", "-1"}, "fix rounds"},
		{"unknown model", []string{"--id", id, "--checks-passed", "true", "--fix-rounds", "0", "--redone-by", "gpt-4"}, "not a model in the routing file"},
		{"first without fix rounds", []string{"--id", id, "--checks-passed", "true"}, "needs both"},
		{"first without checks", []string{"--id", id, "--fix-rounds", "0"}, "needs both"},
		{"first with rework only", []string{"--id", id, "--rework-after-merge", "true"}, "needs both"},
		{"not a bool", []string{"--id", id, "--checks-passed", "yes", "--fix-rounds", "0"}, "true or false"},
		{"no id", []string{"--checks-passed", "true", "--fix-rounds", "0"}, "usage"},
	} {
		if _, err := e.outcome(t, test.args...); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err %v, want %q", test.name, err, test.want)
		}
	}
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"outcome", "--id", id, "--checks-passed", "true", "--fix-rounds", "0"}, &stdout); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no --project: err %v, want usage", err)
	}
	if outcomes := e.outcomeLines(t); len(outcomes) != 0 {
		t.Errorf("rejected outcomes wrote %v", outcomes)
	}

	// After a first outcome, a line with one field is fine.
	e.mustOutcome(t, "--id", id, "--checks-passed", "true", "--fix-rounds", "0")
	e.mustOutcome(t, "--id", id, "--rework-after-merge", "true")
}

func TestOutcomeWithNoFieldsIsRefused(t *testing.T) {
	e := newEnv(t)
	id := e.mustDecide(t, "a part")["id"].(string)
	e.mustOutcome(t, "--id", id, "--checks-passed", "true", "--fix-rounds", "0")
	before := e.rawLines(t)

	if _, err := e.outcome(t, "--id", id); err == nil || !strings.Contains(err.Error(), "needs at least one of") || !strings.Contains(err.Error(), "usage") {
		t.Errorf("err %v, want a usage error naming the outcome flags", err)
	}
	if after := e.rawLines(t); !reflect.DeepEqual(after, before) {
		t.Errorf("refused outcome changed the log:\n%q\nwas\n%q", after, before)
	}
}

// A lookup of an unknown id in a project with no log leaves no log behind, so
// route push has no empty log to push.
func TestUnknownIdOnAMissingLogCreatesNoLog(t *testing.T) {
	e := newRunEnv(t)
	if _, err := e.outcome(t, "--id", "2026-01-01-0042", "--checks-passed", "true", "--fix-rounds", "0"); err == nil || !strings.Contains(err.Error(), "no decision") {
		t.Errorf("route outcome: err %v, want no decision", err)
	}
	if _, err := e.run(t, "--id", "2026-01-01-0042", "--role", "build"); err == nil || !strings.Contains(err.Error(), "no decision") {
		t.Errorf("route run: err %v, want no decision", err)
	}
	if e.argv(t, "claude") != nil {
		t.Error("claude started for an unknown id")
	}
	if _, err := os.Stat(filepath.Join(e.stateDir, "agent-router")); !os.IsNotExist(err) {
		t.Errorf("a lookup created the state dir or the log: %v", err)
	}
}

func TestOutcomeRefusesAnotherProjectsDecision(t *testing.T) {
	e := newEnv(t)
	id := e.mustDecide(t, "a part")["id"].(string)
	args := []string{"outcome", "--project", collidingProject(t), "--routing", e.routing, "--id", id, "--checks-passed", "true", "--fix-rounds", "0"}
	var stdout bytes.Buffer
	if err := run(t.Context(), args, &stdout); err == nil || !strings.Contains(err.Error(), wrongProject) {
		t.Errorf("err %v, want %q", err, wrongProject)
	}
	if outcomes := e.outcomeLines(t); len(outcomes) != 0 {
		t.Errorf("refused outcome wrote %v", outcomes)
	}
}

func TestOutcomeFillsEntireSessionsFromRuns(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", highRisk) // Opus builds, Astra and Neon review
	other := e.decision(t, "additive", highRisk)
	for _, args := range [][]string{
		{"--id", id, "--role", "build"},                                         // claude-session-1
		{"--id", id, "--role", "review", "--reviewer", "gpt-6.3-astra"},         // codex-thread-1
		{"--id", id, "--role", "build"},                                         // claude-session-1 again
		{"--id", other, "--role", "review", "--reviewer", "gemini-4-neon-high"}, // agy-conv-1, another decision's
	} {
		if _, err := e.run(t, args...); err != nil {
			t.Fatalf("route run %v: %v", args, err)
		}
	}
	t.Setenv("FAKE_MODE", "auth") // agy reports no conversation id
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gemini-4-neon-high"); err == nil {
		t.Fatal("agy auth failure ran ok")
	}

	record := e.mustOutcome(t, "--id", id, "--checks-passed", "true", "--fix-rounds", "0")
	if got, want := record["entire_sessions"], []any{"claude-session-1", "codex-thread-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("entire_sessions %v, want %v", got, want)
	}
	record = e.mustOutcome(t, "--id", other, "--checks-passed", "true", "--fix-rounds", "0")
	if got, want := record["entire_sessions"], []any{"agy-conv-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("other decision's entire_sessions %v, want %v", got, want)
	}
	// route run still reads a decision whose outcome is recorded.
	t.Setenv("FAKE_MODE", "ok")
	if _, err := e.run(t, "--id", id, "--role", "build"); err != nil {
		t.Errorf("route run after an outcome: %v", err)
	}
}
