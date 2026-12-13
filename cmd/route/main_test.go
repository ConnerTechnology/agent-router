package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentrouter "github.com/ConnerTechnology/agent-router"
)

const testKey = "test-key-not-real"

// fakeJev answers like Jev and keeps the last request it got.
type fakeJev struct {
	status  int
	reply   string
	request map[string]any
	auth    string
	block   bool
}

func (inst *fakeJev) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	inst.auth = r.Header.Get("Authorization")
	body, _ := io.ReadAll(r.Body)
	inst.request = nil
	json.Unmarshal(body, &inst.request)
	if inst.block {
		<-r.Context().Done()
		return
	}
	w.WriteHeader(inst.status)
	io.WriteString(w, inst.reply)
}

// answer sets the reply Jev gives: a change kind with its confidence, and the
// low, medium and high risk probabilities with the risk confidence.
func (inst *fakeJev) answer(kind string, kindConfidence float64, risk [3]float64, riskConfidence float64) {
	inst.status = http.StatusOK
	inst.reply = fmt.Sprintf(`{"model":"jev-1.14.0","answers":{
		"kind":{"type":"choice","choice":%q,"confidence":%v,"probabilities":{%q:%v}},
		"risk":{"type":"score","score":0.5,"confidence":%v,"legend":{"0":"low","1":"medium","2":"high"},
			"probabilities":{"0":%v,"1":%v,"2":%v}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		kind, kindConfidence, kind, kindConfidence, riskConfidence, risk[0], risk[1], risk[2])
}

var (
	lowRisk    = [3]float64{1, 0, 0}
	mediumRisk = [3]float64{0, 1, 0}
	highRisk   = [3]float64{0, 0, 1}
)

type env struct {
	jev        *fakeJev
	project    string
	routing    string
	keyFile    string
	stateDir   string
	routingSrc string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	jev := &fakeJev{}
	jev.answer("additive", 1, lowRisk, 1)
	server := httptest.NewServer(jev)
	t.Cleanup(server.Close)

	dir := t.TempDir()
	e := &env{jev: jev, project: filepath.Join(dir, "project"), stateDir: filepath.Join(dir, "state")}
	for _, args := range [][]string{{"init", "-q", e.project}, {"-C", e.project, "remote", "add", "origin", "git@github.com:ConnerTechnology/star-railroad.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	e.routingSrc = strings.Replace(string(agentrouter.GlobalRouting), "https://api.typesafe.ai/v1/systemone", server.URL, 1)
	e.routing = filepath.Join(dir, "routing.toml")
	e.writeRouting(t)
	e.keyFile = filepath.Join(dir, "jev_api_key")
	if err := os.WriteFile(e.keyFile, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", e.stateDir)
	return e
}

func (inst *env) writeRouting(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(inst.routing, []byte(inst.routingSrc), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (inst *env) decide(t *testing.T, part string, extra ...string) (map[string]any, error) {
	t.Helper()
	args := append([]string{"decide", "--project", inst.project, "--part", part,
		"--routing", inst.routing, "--jev-key-file", inst.keyFile}, extra...)
	var stdout bytes.Buffer
	if err := run(t.Context(), args, &stdout); err != nil {
		return nil, err
	}
	var record map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &record); err != nil {
		t.Fatalf("stdout is not a JSON record: %v\n%s", err, stdout.String())
	}
	return record, nil
}

func (inst *env) mustDecide(t *testing.T, part string, extra ...string) map[string]any {
	t.Helper()
	record, err := inst.decide(t, part, extra...)
	if err != nil {
		t.Fatalf("route decide: %v", err)
	}
	return record
}

func (inst *env) logLines(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(inst.stateDir, "agent-router", "ConnerTechnology-star-railroad.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []map[string]any
	for line := range strings.Lines(string(data)) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, line)
		}
		lines = append(lines, record)
	}
	return lines
}

func reviewers(record map[string]any) []string {
	var names []string
	for _, name := range record["reviewers"].([]any) {
		names = append(names, name.(string))
	}
	return names
}

type want struct {
	builder      string
	effort       string
	risk         string
	reviewers    []string
	fallback     any
	riskFallback any
}

func check(t *testing.T, record map[string]any, w want) {
	t.Helper()
	got := want{
		builder:      record["builder"].(string),
		effort:       record["effort"].(string),
		risk:         record["risk"].(string),
		reviewers:    reviewers(record),
		fallback:     record["fallback"],
		riskFallback: record["risk_fallback"],
	}
	if got.builder != w.builder || got.effort != w.effort || got.risk != w.risk ||
		!slices.Equal(got.reviewers, w.reviewers) || got.fallback != w.fallback || got.riskFallback != w.riskFallback {
		t.Errorf("decision\n got  %+v\n want %+v", got, w)
	}
}

func TestChangeKindPicksTheBuilderFromTheSpecTable(t *testing.T) {
	e := newEnv(t)
	for kind, builder := range map[string]string{
		"additive":      "claude-sonnet-5-5",
		"refactor":      "gpt-6.2-sol",
		"behavior_one":  "gpt-6.3-astra",
		"behavior_many": "claude-opus-5-5",
	} {
		e.jev.answer(kind, 0.9, lowRisk, 1)
		record := e.mustDecide(t, "a part")
		check(t, record, want{builder: builder, effort: "medium", risk: "low", reviewers: nil, fallback: nil, riskFallback: nil})
	}
}

func TestChangeKindConfidenceBelowThresholdUsesFallbackOpusAtHigh(t *testing.T) {
	e := newEnv(t)
	e.jev.answer("refactor", 0.59, lowRisk, 1)
	check(t, e.mustDecide(t, "a part"), want{
		builder: "claude-opus-5-5", effort: "high", risk: "low", reviewers: nil, fallback: "low_confidence", riskFallback: nil,
	})

	e.jev.answer("refactor", 0.6, lowRisk, 1)
	check(t, e.mustDecide(t, "a part"), want{
		builder: "gpt-6.2-sol", effort: "medium", risk: "low", reviewers: nil, fallback: nil, riskFallback: nil,
	})
}

func TestRiskConfidenceBelowThresholdCountsAsHighAndIsMarked(t *testing.T) {
	e := newEnv(t)
	e.jev.answer("additive", 1, [3]float64{0.68, 0.32, 0}, 0.52)
	record := e.mustDecide(t, "a part")
	check(t, record, want{
		builder: "claude-sonnet-5-5", effort: "high", risk: "high",
		reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: nil, riskFallback: "low_confidence",
	})
	if jevRisk := record["jev"].(map[string]any)["risk"]; jevRisk != "low" {
		t.Errorf("jev.risk = %v, want Jev's own answer low", jevRisk)
	}
}

func TestReviewersComeFromOtherFamiliesStrongestFirst(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		kind      string
		risk      [3]float64
		effort    string
		reviewers []string
	}{
		{"additive", lowRisk, "medium", nil},
		{"additive", mediumRisk, "medium", []string{"gpt-6.3-astra"}},
		{"additive", highRisk, "high", []string{"gpt-6.3-astra", "gemini-4-neon-high"}},
		{"behavior_one", mediumRisk, "medium", []string{"claude-opus-5-5"}},
		{"behavior_one", highRisk, "high", []string{"claude-opus-5-5", "gemini-4-neon-high"}},
		{"refactor", highRisk, "high", []string{"claude-opus-5-5", "gemini-4-neon-high"}},
	}
	for _, c := range cases {
		e.jev.answer(c.kind, 1, c.risk, 1)
		record := e.mustDecide(t, "a part")
		if got := reviewers(record); !slices.Equal(got, c.reviewers) || record["effort"] != c.effort {
			t.Errorf("%s at risk %v: reviewers %v effort %v, want %v %v", c.kind, c.risk, got, record["effort"], c.reviewers, c.effort)
		}
	}
}

func TestJevErrorFallsBackAndCountsAsHighRisk(t *testing.T) {
	e := newEnv(t)
	e.jev.status, e.jev.reply = http.StatusInternalServerError, `{"detail":"boom"}`
	record := e.mustDecide(t, "a part")
	check(t, record, want{
		builder: "claude-opus-5-5", effort: "high", risk: "high",
		reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: "jev_error", riskFallback: "jev_error",
	})
	jev := record["jev"].(map[string]any)
	if jev["error"] == nil || jev["kind"] != nil {
		t.Errorf("jev = %v, want an error and no answer", jev)
	}
}

func TestJevTimeoutFallsBack(t *testing.T) {
	e := newEnv(t)
	e.routingSrc = strings.Replace(e.routingSrc, "timeout_seconds = 10", "timeout_seconds = 1", 1)
	e.writeRouting(t)
	e.jev.block = true
	record := e.mustDecide(t, "a part")
	if record["fallback"] != "jev_error" || record["builder"] != "claude-opus-5-5" {
		t.Errorf("fallback %v builder %v, want jev_error claude-opus-5-5", record["fallback"], record["builder"])
	}
}

func TestJevSeesOnlyThePartDescriptionWithThePinnedModel(t *testing.T) {
	e := newEnv(t)
	e.mustDecide(t, "Add a GET /files/{id}/status endpoint")
	if e.jev.request["state"] != "Add a GET /files/{id}/status endpoint" {
		t.Errorf("state = %v", e.jev.request["state"])
	}
	if e.jev.request["model"] != "jev-1.14.0" {
		t.Errorf("model = %v, want the pinned jev-1.14.0", e.jev.request["model"])
	}
	if e.jev.auth != "Bearer "+testKey {
		t.Errorf("Authorization header is not the key from the key file")
	}
	criteria := e.jev.request["questions"].(map[string]any)["kind"].(map[string]any)["criteria"].(map[string]any)
	for _, text := range criteria {
		for _, model := range []string{"claude", "gpt", "gemini", "opus", "sonnet"} {
			if strings.Contains(strings.ToLower(text.(string)), model) {
				t.Errorf("change-kind criteria name a model: %q", text)
			}
		}
	}
}

func TestRecordLogsTheVersionJevAnsweredWith(t *testing.T) {
	e := newEnv(t)
	e.jev.reply = strings.Replace(e.jev.reply, `"model":"jev-1.14.0"`, `"model":"jev-1.15.2"`, 1)
	record := e.mustDecide(t, "a part")
	if got := record["jev"].(map[string]any)["model"]; got != "jev-1.15.2" {
		t.Errorf("jev.model = %v, want the version in the response", got)
	}
}

func TestProjectOverrideChangesOnlyWhatItSets(t *testing.T) {
	e := newEnv(t)
	override := "[kinds.additive]\nbuilder = \"gpt-6.3-astra\"\n"
	if err := os.WriteFile(filepath.Join(e.project, ".agent-router.toml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	e.jev.answer("additive", 1, mediumRisk, 1)
	record := e.mustDecide(t, "a part")
	check(t, record, want{builder: "gpt-6.3-astra", effort: "medium", risk: "medium", reviewers: []string{"claude-opus-5-5"}, fallback: nil, riskFallback: nil})
	if !strings.HasPrefix(record["routing_file"].(string), "global@v0.1.0+project@") {
		t.Errorf("routing_file = %v, want it to name the project override", record["routing_file"])
	}
	criteria := e.jev.request["questions"].(map[string]any)["kind"].(map[string]any)["criteria"].(map[string]any)
	if !strings.HasPrefix(criteria["additive"].(string), "Adds something new") {
		t.Errorf("the override dropped the global additive criteria: %q", criteria["additive"])
	}
}

func TestProjectOverrideWithUnknownKeyIsRejected(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(filepath.Join(e.project, ".agent-router.toml"), []byte("[kinds.additive]\nbuildr = \"gpt-6.3-astra\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.decide(t, "a part"); err == nil {
		t.Fatal("a misspelled key in the override was accepted")
	}
}

func TestEachDecisionAppendsOneLineToTheProjectLog(t *testing.T) {
	e := newEnv(t)
	first := e.mustDecide(t, "first part", "--feature-issue", "12", "--part-issue", "15")
	second := e.mustDecide(t, "second part")

	lines := e.logLines(t)
	if len(lines) != 2 {
		t.Fatalf("log has %d lines, want 2", len(lines))
	}
	if lines[0]["description"] != "first part" || lines[1]["description"] != "second part" {
		t.Errorf("log descriptions %v, %v", lines[0]["description"], lines[1]["description"])
	}
	if lines[0]["id"] != first["id"] || lines[1]["id"] != second["id"] || first["id"] == second["id"] {
		t.Errorf("ids: stdout %v %v, log %v %v", first["id"], second["id"], lines[0]["id"], lines[1]["id"])
	}
	if !strings.HasSuffix(first["id"].(string), "-0001") || !strings.HasSuffix(second["id"].(string), "-0002") {
		t.Errorf("ids %v %v, want the day's sequence 0001 and 0002", first["id"], second["id"])
	}
	if lines[0]["project"] != "ConnerTechnology/star-railroad" || lines[0]["feature_issue"] != 12.0 || lines[0]["part_issue"] != 15.0 {
		t.Errorf("first line: project %v feature %v part %v", lines[0]["project"], lines[0]["feature_issue"], lines[0]["part_issue"])
	}
	if lines[1]["feature_issue"] != nil {
		t.Errorf("feature_issue = %v, want null when not given", lines[1]["feature_issue"])
	}
	outcome := lines[0]["outcome"].(map[string]any)
	for field, value := range outcome {
		if value != nil {
			t.Errorf("outcome.%s = %v, want null until route outcome", field, value)
		}
	}
	for _, line := range lines {
		data, _ := json.Marshal(line)
		if strings.Contains(string(data), testKey) {
			t.Error("the log holds the Jev key")
		}
	}
}
