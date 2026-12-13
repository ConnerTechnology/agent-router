package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func (inst *env) override(t *testing.T, extra ...string) (map[string]any, error) {
	t.Helper()
	args := append([]string{"override", "--project", inst.project, "--routing", inst.routing}, extra...)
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

func (inst *env) mustOverride(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	record, err := inst.override(t, extra...)
	if err != nil {
		t.Fatalf("route override %v: %v", extra, err)
	}
	return record
}

func (inst *env) overrideLines(t *testing.T) []map[string]any {
	t.Helper()
	var overrides []map[string]any
	for _, line := range inst.logLines(t) {
		if line["record"] == "override" {
			overrides = append(overrides, line)
		}
	}
	return overrides
}

// checkPicks checks that the folded record keeps the router's picks and
// carries the lead's current ones in its override.
func checkPicks(t *testing.T, record map[string]any, routerBuilder string, routerReviewers []string, builder string, reviewers []string) {
	t.Helper()
	if record["builder"] != routerBuilder || !reflect.DeepEqual(toStrings(record["reviewers"]), routerReviewers) {
		t.Errorf("router's picks %v %v, want %s %v", record["builder"], record["reviewers"], routerBuilder, routerReviewers)
	}
	override, _ := record["override"].(map[string]any)
	if override == nil || override["builder"] != builder || !reflect.DeepEqual(toStrings(override["reviewers"]), reviewers) {
		t.Errorf("override %v, want builder %s reviewers %v", record["override"], builder, reviewers)
	}
}

// changes is the override's changes without their recorded_at.
func changes(t *testing.T, record map[string]any) []any {
	t.Helper()
	list, _ := record["override"].(map[string]any)["changes"].([]any)
	for _, change := range list {
		change := change.(map[string]any)
		if _, err := time.Parse(time.RFC3339Nano, change["recorded_at"].(string)); err != nil {
			t.Errorf("change %v: recorded_at: %v", change, err)
		}
		delete(change, "recorded_at")
	}
	return list
}

func TestBuilderOverrideIsFoldedAndRun(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive) // Sonnet builds, Astra reviews
	if record := e.mustOutcome(t, "--id", id, "--checks-passed", "true", "--fix-rounds", "0"); record["override"] != nil {
		t.Errorf("override %v before any override line, want null", record["override"])
	}
	decisionLine := e.rawLines(t)[0]
	before := time.Now().UTC().Add(-time.Second)

	record := e.mustOverride(t, "--id", id, "--builder", "claude-opus-5-5", "--reason", "Sonnet failed twice on this parser")
	checkPicks(t, record, "claude-sonnet-5-5", []string{"gpt-6.3-astra"}, "claude-opus-5-5", []string{"gpt-6.3-astra"})
	if got, want := changes(t, record), []any{map[string]any{"builder": "claude-opus-5-5", "reason": "Sonnet failed twice on this parser"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("changes %v, want %v", got, want)
	}
	if record["outcome"].(map[string]any)["checks_passed"] != true {
		t.Errorf("outcome %v: the override dropped the earlier outcome", record["outcome"])
	}

	lines := e.rawLines(t)
	if len(lines) != 3 || lines[0] != decisionLine {
		t.Fatalf("log %q: want the decision line unchanged, then the outcome and override lines", lines)
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &line); err != nil {
		t.Fatal(err)
	}
	recordedAt, err := time.Parse(time.RFC3339Nano, line["recorded_at"].(string))
	if err != nil || recordedAt.Before(before) {
		t.Errorf("recorded_at %v (%v)", line["recorded_at"], err)
	}
	delete(line, "recorded_at")
	if want := map[string]any{"record": "override", "decision": id, "builder": "claude-opus-5-5", "reason": "Sonnet failed twice on this parser"}; !reflect.DeepEqual(line, want) {
		t.Errorf("override line %v, want %v", line, want)
	}

	if _, err := e.run(t, "--id", id, "--role", "build"); err != nil {
		t.Fatalf("route run: %v", err)
	}
	if args := e.argv(t, "claude"); !has(args, "--model", "claude-opus-5-5") {
		t.Errorf("claude args %q, want the overriding builder", args)
	}
	if runs := e.runRecords(t); len(runs) != 1 || runs[0]["model"] != "claude-opus-5-5" {
		t.Errorf("run records %v, want one for claude-opus-5-5", runs)
	}
	if next := e.decision(t, "additive", nil); !strings.HasSuffix(next, "-0002") {
		t.Errorf("next decision id %s: override lines must not count as decisions", next)
	}
}

func TestReplacedReviewerIsRefusedAndItsReplacementRuns(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive) // Sonnet builds, Astra reviews
	record := e.mustOverride(t, "--id", id, "--reviewer", "gpt-6.3-astra=gemini-4-neon-high", "--reason", "usage_limit: gpt-6.3-astra")
	checkPicks(t, record, "claude-sonnet-5-5", []string{"gpt-6.3-astra"}, "claude-sonnet-5-5", []string{"gemini-4-neon-high"})
	want := []any{map[string]any{"reviewers": []any{map[string]any{"old": "gpt-6.3-astra", "new": "gemini-4-neon-high"}}, "reason": "usage_limit: gpt-6.3-astra"}}
	if got := changes(t, record); !reflect.DeepEqual(got, want) {
		t.Errorf("changes %v, want %v", got, want)
	}

	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gpt-6.3-astra"); err == nil || !strings.Contains(err.Error(), "an override replaced it") {
		t.Errorf("replaced reviewer: err %v, want a refusal", err)
	}
	if e.argv(t, "codex") != nil {
		t.Error("codex started for a replaced reviewer")
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gemini-4-neon-high"); err != nil {
		t.Fatalf("route run --reviewer gemini-4-neon-high: %v", err)
	}
	if args := e.argv(t, "agy"); !has(args, "--model", "gemini-4-neon-high", "--add-dir", e.project) {
		t.Errorf("agy args %q, want the replacement reviewer", args)
	}
	// The builder is still the router's.
	if _, err := e.run(t, "--id", id, "--role", "build"); err != nil || !has(e.argv(t, "claude"), "--model", "claude-sonnet-5-5") {
		t.Errorf("build after a reviewer override: err %v, claude args %q", err, e.argv(t, "claude"))
	}
}

func TestTwoOverridesInARow(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive) // Sonnet builds, Astra reviews
	decisionLine := e.rawLines(t)[0]

	// Astra cannot build while it reviews, unless the same call replaces it.
	if _, err := e.override(t, "--id", id, "--builder", "gpt-6.3-astra", "--reason", "Claude is at its limit"); err == nil || !strings.Contains(err.Error(), "replace or drop it in the same call") {
		t.Fatalf("builder from the reviewer's family: err %v", err)
	}
	e.mustOverride(t, "--id", id, "--reviewer", "gpt-6.3-astra=gemini-4-neon-high", "--reason", "Astra builds instead")
	record := e.mustOverride(t, "--id", id, "--builder", "gpt-6.3-astra", "--reason", "usage_limit: claude-sonnet-5-5")
	checkPicks(t, record, "claude-sonnet-5-5", []string{"gpt-6.3-astra"}, "gpt-6.3-astra", []string{"gemini-4-neon-high"})
	want := []any{
		map[string]any{"reviewers": []any{map[string]any{"old": "gpt-6.3-astra", "new": "gemini-4-neon-high"}}, "reason": "Astra builds instead"},
		map[string]any{"builder": "gpt-6.3-astra", "reason": "usage_limit: claude-sonnet-5-5"},
	}
	if got := changes(t, record); !reflect.DeepEqual(got, want) {
		t.Errorf("changes %v, want %v", got, want)
	}
	// With Astra building, a Claude model may now review.
	record = e.mustOverride(t, "--id", id, "--reviewer", "gemini-4-neon-high=claude-opus-5-5", "--reason", "agy is not signed in")
	checkPicks(t, record, "claude-sonnet-5-5", []string{"gpt-6.3-astra"}, "gpt-6.3-astra", []string{"claude-opus-5-5"})
	if got := changes(t, record); len(got) != 3 {
		t.Errorf("%d changes, want 3", len(got))
	}

	if _, err := e.run(t, "--id", id, "--role", "build"); err != nil {
		t.Fatalf("route run build: %v", err)
	}
	if args := e.argv(t, "codex"); !has(args, "-m", "gpt-6.3-astra") || !has(args, "-s", "workspace-write") {
		t.Errorf("codex args %q, want Astra building", args)
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "claude-opus-5-5"); err != nil {
		t.Fatalf("route run review: %v", err)
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gemini-4-neon-high"); err == nil {
		t.Error("a reviewer replaced by a later override ran")
	}

	if lines := e.rawLines(t); lines[0] != decisionLine {
		t.Errorf("decision line changed:\n%s\nwas\n%s", lines[0], decisionLine)
	}
	if overrides := e.overrideLines(t); len(overrides) != 3 {
		t.Errorf("%d override lines, want one per route override", len(overrides))
	}
}

func TestOverrideRejections(t *testing.T) {
	e := newRunEnv(t)
	medium := e.decision(t, "additive", mediumAdditive) // Sonnet builds, Astra reviews
	high := e.decision(t, "additive", highRisk)         // Opus builds, Astra and Neon review
	before := e.rawLines(t)

	reason := []string{"--reason", "a reason"}
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown id", append([]string{"--id", "2026-01-01-0042", "--builder", "claude-opus-5-5"}, reason...), "no decision"},
		{"unknown builder", append([]string{"--id", medium, "--builder", "gpt-4"}, reason...), "gpt-4 is not a model in the routing file"},
		{"unknown reviewer", append([]string{"--id", medium, "--reviewer", "gpt-6.3-astra=gpt-4"}, reason...), "gpt-4 is not a model in the routing file"},
		{"builder that cannot build", append([]string{"--id", medium, "--builder", "gemini-4-neon-high"}, reason...), "gemini-4-neon-high cannot build"},
		{"builder from a reviewer's family", append([]string{"--id", medium, "--builder", "gpt-6.2-sol"}, reason...), "reviewer gpt-6.3-astra is in the openai family, as the builder gpt-6.2-sol is; a reviewer must be from another family; replace or drop it in the same call"},
		{"builder that already builds", append([]string{"--id", medium, "--builder", "claude-sonnet-5-5"}, reason...), "already builds"},
		{"old reviewer not a reviewer", append([]string{"--id", medium, "--reviewer", "gemini-4-neon-high=gpt-6.2-sol"}, reason...), `has no reviewer "gemini-4-neon-high"`},
		{"new reviewer from the builder's family", append([]string{"--id", medium, "--reviewer", "gpt-6.3-astra=claude-opus-5-5"}, reason...), "as the builder claude-sonnet-5-5 is"},
		{"new reviewer from another reviewer's family", append([]string{"--id", high, "--reviewer", "gemini-4-neon-high=gpt-6.2-sol"}, reason...), "reviewers gpt-6.3-astra and gpt-6.2-sol are both in the openai family"},
		{"new reviewer already reviews", append([]string{"--id", high, "--reviewer", "gpt-6.3-astra=gemini-4-neon-high"}, reason...), "gemini-4-neon-high would review decision " + high + " twice"},
		{"reviewer replaced with itself", append([]string{"--id", high, "--reviewer", "gpt-6.3-astra=gpt-6.3-astra"}, reason...), "replaces gpt-6.3-astra with itself"},
		{"reviewer named twice", append([]string{"--id", high, "--reviewer", "gpt-6.3-astra=gpt-6.2-sol", "--reviewer", "gpt-6.3-astra=none"}, reason...), "reviewer gpt-6.3-astra is named twice"},
		{"drop of a reviewer the decision lacks", append([]string{"--id", medium, "--reviewer", "gemini-4-neon-high=none"}, reason...), `has no reviewer "gemini-4-neon-high"`},
		{"no reason", []string{"--id", medium, "--builder", "claude-opus-5-5"}, "needs a --reason"},
		{"blank reason", []string{"--id", medium, "--builder", "claude-opus-5-5", "--reason", "  "}, "needs a --reason"},
		{"neither", append([]string{"--id", medium}, reason...), "needs --builder, --reviewer, or both"},
		{"reviewer without =", append([]string{"--id", medium, "--reviewer", "gpt-6.3-astra"}, reason...), "<old model>=<new model>"},
		{"reviewer without new", append([]string{"--id", medium, "--reviewer", "gpt-6.3-astra="}, reason...), "<old model>=<new model>"},
		{"no id", append([]string{"--builder", "claude-opus-5-5"}, reason...), "usage"},
	} {
		if _, err := e.override(t, test.args...); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err %v, want %q", test.name, err, test.want)
		}
	}
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"override", "--id", medium, "--builder", "claude-opus-5-5", "--reason", "x"}, &stdout); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no --project: err %v, want usage", err)
	}
	args := []string{"override", "--project", collidingProject(t), "--routing", e.routing, "--id", medium, "--builder", "claude-opus-5-5", "--reason", "x"}
	if err := run(t.Context(), args, &stdout); err == nil || !strings.Contains(err.Error(), wrongProject) {
		t.Errorf("another project's decision: err %v, want %q", err, wrongProject)
	}
	if after := e.rawLines(t); !reflect.DeepEqual(after, before) {
		t.Errorf("refused overrides changed the log:\n%q\nwas\n%q", after, before)
	}
}

func TestOverrideRefusesAReviewerWhoseFamilyCannotReview(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive) // Sonnet builds, Astra reviews
	before := e.rawLines(t)

	// A routing file where Neon is still a model but agy is gone.
	start, end := strings.Index(e.routingSrc, "[clis.google]"), strings.Index(e.routingSrc, "# The change kinds")
	e.editRouting(t, e.routingSrc[start:end], "")
	e.editRouting(t, `reviewers = ["claude-opus-5-5", "gpt-6.3-astra", "gemini-4-neon-high"]`, `reviewers = ["claude-opus-5-5", "gpt-6.3-astra"]`)
	e.editRouting(t, "reviewers = 2\nbuilder", "reviewers = 1\nbuilder")

	if _, err := e.override(t, "--id", id, "--reviewer", "gpt-6.3-astra=gemini-4-neon-high", "--reason", "x"); err == nil || !strings.Contains(err.Error(), "gemini-4-neon-high cannot review: clis.google has no review") {
		t.Errorf("err %v, want a refusal", err)
	}
	if after := e.rawLines(t); !reflect.DeepEqual(after, before) {
		t.Errorf("refused override changed the log:\n%q\nwas\n%q", after, before)
	}
}

func TestHighRiskBuilderMovesToAReviewersFamilyInOneCall(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", highRisk) // Opus builds, Astra and Neon review
	before := e.rawLines(t)

	// Every family is taken, so neither change alone leaves a legal state.
	reason := []string{"--reason", "usage_limit: claude-opus-5-5"}
	if _, err := e.override(t, append([]string{"--id", id, "--builder", "gpt-6.3-astra"}, reason...)...); err == nil || !strings.Contains(err.Error(), "--reviewer gpt-6.3-astra=<model> or gpt-6.3-astra=none") {
		t.Errorf("builder alone: err %v, want a refusal that names the one-call form", err)
	}
	if _, err := e.override(t, append([]string{"--id", id, "--reviewer", "gpt-6.3-astra=claude-sonnet-5-5"}, reason...)...); err == nil || !strings.Contains(err.Error(), "as the builder claude-opus-5-5 is") {
		t.Errorf("reviewer alone: err %v, want a refusal", err)
	}
	if after := e.rawLines(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("refused overrides changed the log:\n%q\nwas\n%q", after, before)
	}

	record := e.mustOverride(t, append([]string{"--id", id, "--builder", "gpt-6.3-astra", "--reviewer", "gpt-6.3-astra=claude-sonnet-5-5"}, reason...)...)
	checkPicks(t, record, "claude-opus-5-5", []string{"gpt-6.3-astra", "gemini-4-neon-high"}, "gpt-6.3-astra", []string{"claude-sonnet-5-5", "gemini-4-neon-high"})
	want := []any{map[string]any{
		"builder":   "gpt-6.3-astra",
		"reviewers": []any{map[string]any{"old": "gpt-6.3-astra", "new": "claude-sonnet-5-5"}},
		"reason":    "usage_limit: claude-opus-5-5",
	}}
	if got := changes(t, record); !reflect.DeepEqual(got, want) {
		t.Errorf("changes %v, want %v", got, want)
	}
	if overrides := e.overrideLines(t); len(overrides) != 1 {
		t.Errorf("%d override lines, want one for the whole call", len(overrides))
	}

	if _, err := e.run(t, "--id", id, "--role", "build"); err != nil {
		t.Fatalf("route run build: %v", err)
	}
	if args := e.argv(t, "codex"); !has(args, "-m", "gpt-6.3-astra") || !has(args, "-s", "workspace-write") {
		t.Errorf("codex args %q, want Astra building", args)
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "claude-sonnet-5-5"); err != nil {
		t.Fatalf("route run review: %v", err)
	}
	if args := e.argv(t, "claude"); !has(args, "--model", "claude-sonnet-5-5") {
		t.Errorf("claude args %q, want Sonnet reviewing", args)
	}
}

func TestDroppedReviewerIsRefusedByRun(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", highRisk) // Opus builds, Astra and Neon review

	record := e.mustOverride(t, "--id", id, "--reviewer", "gemini-4-neon-high=none", "--reason", "auth_failed: agy, and no family is free")
	checkPicks(t, record, "claude-opus-5-5", []string{"gpt-6.3-astra", "gemini-4-neon-high"}, "claude-opus-5-5", []string{"gpt-6.3-astra"})
	want := []any{map[string]any{"reviewers": []any{map[string]any{"old": "gemini-4-neon-high", "new": nil}}, "reason": "auth_failed: agy, and no family is free"}}
	if got := changes(t, record); !reflect.DeepEqual(got, want) {
		t.Errorf("changes %v, want %v", got, want)
	}
	line := e.overrideLines(t)[0]
	if got, want := line["reviewers"], []any{map[string]any{"old": "gemini-4-neon-high", "new": nil}}; !reflect.DeepEqual(got, want) {
		t.Errorf("override line reviewers %v, want %v", got, want)
	}

	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gemini-4-neon-high"); err == nil || !strings.Contains(err.Error(), "an override dropped it") {
		t.Errorf("dropped reviewer: err %v, want a refusal", err)
	}
	if e.argv(t, "agy") != nil {
		t.Error("agy started for a dropped reviewer")
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gpt-6.3-astra"); err != nil {
		t.Fatalf("route run --reviewer gpt-6.3-astra: %v", err)
	}
	// A dropped reviewer cannot be named again as the old side of a swap.
	if _, err := e.override(t, "--id", id, "--reviewer", "gemini-4-neon-high=gpt-6.2-sol", "--reason", "x"); err == nil || !strings.Contains(err.Error(), `has no reviewer "gemini-4-neon-high"`) {
		t.Errorf("swap of a dropped reviewer: err %v", err)
	}
}

func TestRepeatedReviewerFlagsApplyAtOnce(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", highRisk) // Opus builds, Astra and Neon review

	// One at a time, Astra=Neon would leave two Google reviewers; together,
	// Neon moves to Sol in the same line and the end state is legal.
	record := e.mustOverride(t, "--id", id, "--reviewer", "gpt-6.3-astra=gemini-4-neon-high", "--reviewer", "gemini-4-neon-high=gpt-6.2-sol", "--reason", "Sol knows this parser")
	checkPicks(t, record, "claude-opus-5-5", []string{"gpt-6.3-astra", "gemini-4-neon-high"}, "claude-opus-5-5", []string{"gemini-4-neon-high", "gpt-6.2-sol"})
	want := []any{map[string]any{
		"reviewers": []any{
			map[string]any{"old": "gpt-6.3-astra", "new": "gemini-4-neon-high"},
			map[string]any{"old": "gemini-4-neon-high", "new": "gpt-6.2-sol"},
		},
		"reason": "Sol knows this parser",
	}}
	if got := changes(t, record); !reflect.DeepEqual(got, want) {
		t.Errorf("changes %v, want %v", got, want)
	}
	if overrides := e.overrideLines(t); len(overrides) != 1 {
		t.Errorf("%d override lines, want one", len(overrides))
	}
	for _, reviewer := range []string{"gemini-4-neon-high", "gpt-6.2-sol"} {
		if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", reviewer); err != nil {
			t.Errorf("route run --reviewer %s: %v", reviewer, err)
		}
	}
	if _, err := e.run(t, "--id", id, "--role", "review", "--reviewer", "gpt-6.3-astra"); err == nil || !strings.Contains(err.Error(), "an override replaced it") {
		t.Errorf("replaced reviewer: err %v, want a refusal", err)
	}
}

func TestOverrideLineWhoseEndStateBreaksARuleWritesNothing(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", highRisk) // Opus builds, Astra and Neon review
	before := e.rawLines(t)

	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		// Each flag is legal on its own state; together Astra builds while it reviews.
		{"builder in a kept reviewer's family", []string{"--builder", "gpt-6.3-astra", "--reviewer", "gemini-4-neon-high=claude-sonnet-5-5"}, "reviewer gpt-6.3-astra is in the openai family, as the builder gpt-6.3-astra is"},
		{"two reviewers into one family", []string{"--reviewer", "gpt-6.3-astra=gpt-6.2-sol", "--reviewer", "gemini-4-neon-high=gpt-6.3-astra"}, "reviewers gpt-6.2-sol and gpt-6.3-astra are both in the openai family"},
		{"new builder that cannot build, with a legal swap", []string{"--builder", "gemini-4-neon-high", "--reviewer", "gemini-4-neon-high=none"}, "gemini-4-neon-high cannot build"},
	} {
		args := append([]string{"--id", id}, test.args...)
		if _, err := e.override(t, append(args, "--reason", "x")...); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err %v, want %q", test.name, err, test.want)
		}
	}
	if after := e.rawLines(t); !reflect.DeepEqual(after, before) {
		t.Errorf("refused overrides changed the log:\n%q\nwas\n%q", after, before)
	}
}

func TestProjectOverrideCannotChangeTheModels(t *testing.T) {
	e := newRunEnv(t)
	id := e.decision(t, "additive", mediumAdditive) // Sonnet builds, Astra reviews
	before := e.rawLines(t)

	// Sol is OpenAI in the global file; calling it Google would let it review
	// beside Astra, and route run, which reads only the global file, would
	// then start two OpenAI models.
	override := "[models.\"gpt-6.2-sol\"]\nfamily = \"google\"\n"
	if err := os.WriteFile(filepath.Join(e.project, ".agent-router.toml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "models can be set only in the global routing file"
	if _, err := e.override(t, "--id", id, "--builder", "gpt-6.2-sol", "--reviewer", "gpt-6.3-astra=gemini-4-neon-high", "--reason", "x"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("override with models in the project file: err %v, want %q", err, want)
	}
	if _, err := e.override(t, "--id", id, "--reviewer", "gpt-6.3-astra=gpt-6.2-sol", "--reason", "x"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("override with models in the project file: err %v, want %q", err, want)
	}
	if _, err := e.decide(t, "a part"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("decide with models in the project file: err %v, want %q", err, want)
	}
	if after := e.rawLines(t); !reflect.DeepEqual(after, before) {
		t.Errorf("refused commands changed the log:\n%q\nwas\n%q", after, before)
	}
}
