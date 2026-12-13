package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentrouter "github.com/ConnerTechnology/agent-router"
)

const testKey = "test-key-not-real"

var hazardIDs = []string{"stored_data", "security", "shared_interface", "hard_to_notice", "hard_to_undo"}

// fakeJev answers every question in a request the way Jev does: the Choice
// picks kind at kindP and splits the rest evenly, and each Noul answers its
// value in nouls, or a clear no when it has none.
type fakeJev struct {
	mu       sync.Mutex
	kind     string
	kindP    float64
	nouls    map[string]float64
	model    string
	status   int       // when set, every request fails with it
	failures []failure // served first, one per request
	block    bool
	requests [][]byte
	auth     string
}

type failure struct {
	status     int
	retryAfter string
}

// clearAnswer is a part Jev reads plainly: the kind at 0.9, a kind clearly
// fits, and a clear no on every risk question.
func (inst *fakeJev) clearAnswer(kind string) {
	inst.kind, inst.kindP, inst.nouls = kind, 0.9, map[string]float64{"fits": 0.95}
}

func (inst *fakeJev) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	inst.mu.Lock()
	inst.auth = r.Header.Get("Authorization")
	inst.requests = append(inst.requests, body)
	var fail *failure
	if len(inst.failures) > 0 {
		fail, inst.failures = &inst.failures[0], inst.failures[1:]
	}
	inst.mu.Unlock()

	switch {
	case inst.block:
		<-r.Context().Done()
		return
	case fail != nil:
		if fail.retryAfter != "" {
			w.Header().Set("Retry-After", fail.retryAfter)
		}
		w.WriteHeader(fail.status)
		io.WriteString(w, `{"detail":"try again later"}`)
		return
	case inst.status != 0:
		w.WriteHeader(inst.status)
		io.WriteString(w, `{"detail":"boom"}`)
		return
	}

	var req struct {
		Questions map[string]struct {
			Type     string          `json:"type"`
			Criteria json.RawMessage `json:"criteria"`
		} `json:"questions"`
	}
	json.Unmarshal(body, &req)
	answers := map[string]any{}
	for id, q := range req.Questions {
		switch q.Type {
		case "choice":
			var options map[string]any
			json.Unmarshal(q.Criteria, &options)
			probabilities := map[string]float64{}
			for name := range options {
				probabilities[name] = (1 - inst.kindP) / float64(len(options)-1)
			}
			probabilities[inst.kind] = inst.kindP
			answers[id] = map[string]any{"type": "choice", "choice": inst.kind, "confidence": 0.5, "probabilities": probabilities}
		case "noul":
			p, ok := inst.nouls[id]
			if !ok {
				p = 0.05
			}
			answers[id] = map[string]any{"type": "noul", "noul": p}
		}
	}
	model := inst.model
	if model == "" {
		model = "jev-1.14.0"
	}
	json.NewEncoder(w).Encode(map[string]any{"model": model, "answers": answers, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
}

func (inst *fakeJev) requestCount() int {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return len(inst.requests)
}

func (inst *fakeJev) lastRequest(t *testing.T) (map[string]any, []byte) {
	t.Helper()
	inst.mu.Lock()
	defer inst.mu.Unlock()
	raw := inst.requests[len(inst.requests)-1]
	var req map[string]any
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("request is not JSON: %v", err)
	}
	return req, raw
}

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
	jev.clearAnswer("additive")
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

func (inst *env) editRouting(t *testing.T, old, new string) {
	t.Helper()
	if !strings.Contains(inst.routingSrc, old) {
		t.Fatalf("routing file has no %q", old)
	}
	inst.routingSrc = strings.Replace(inst.routingSrc, old, new, 1)
	inst.writeRouting(t)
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

func (inst *env) logPath() string {
	return filepath.Join(inst.stateDir, "agent-router", "ConnerTechnology-star-railroad.jsonl")
}

func (inst *env) logLines(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(inst.logPath())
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

func check(t *testing.T, label string, record map[string]any, w want) {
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
		t.Errorf("%s: decision\n got  %+v\n want %+v", label, got, w)
	}
}

var (
	lowSonnet    = want{builder: "claude-sonnet-5-5", effort: "medium", risk: "low", reviewers: nil}
	mediumSonnet = want{builder: "claude-sonnet-5-5", effort: "medium", risk: "medium", reviewers: []string{"gpt-6.3-astra"}}
	highOpus     = want{builder: "claude-opus-5-5", effort: "high", risk: "high", reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: "high_risk"}
)

func TestChangeKindPicksTheBuilderFromTheSpecTable(t *testing.T) {
	e := newEnv(t)
	for kind, builder := range map[string]string{
		"additive":      "claude-sonnet-5-5",
		"refactor":      "gpt-6.2-sol",
		"behavior_one":  "gpt-6.3-astra",
		"behavior_many": "claude-opus-5-5",
	} {
		e.jev.clearAnswer(kind)
		check(t, kind, e.mustDecide(t, "a part"), want{builder: builder, effort: "medium", risk: "low", reviewers: nil})
	}
}

// The builder comes from the change kind only when a kind clearly fits (0.7)
// and the chosen kind's probability is at least 0.6. Otherwise Opus at high.
func TestChangeKindTruthTable(t *testing.T) {
	e := newEnv(t)
	sol := want{builder: "gpt-6.2-sol", effort: "medium", risk: "low", reviewers: nil}
	opus := func(reason string) want {
		return want{builder: "claude-opus-5-5", effort: "high", risk: "low", reviewers: nil, fallback: reason}
	}
	for _, c := range []struct {
		fits, kindP float64
		want        want
	}{
		{0.95, 0.9, sol},
		{0.7, 0.6, sol},
		{0.69, 0.9, opus("kind_unsure")},
		{0.3, 0.9, opus("kind_unsure")},
		{0.95, 0.59, opus("kind_unsure")},
		{0.29, 0.9, opus("no_kind_fits")},
		{0.1, 0.4, opus("no_kind_fits")},
	} {
		e.jev.clearAnswer("refactor")
		e.jev.kindP, e.jev.nouls["fits"] = c.kindP, c.fits
		check(t, fmt.Sprintf("fits %v kind %v", c.fits, c.kindP), e.mustDecide(t, "a part"), c.want)
	}
}

// A high-risk part is built by Opus whatever its change kind, with reviewers
// picked against Opus. The log keeps the kind Jev read.
func TestHighRiskIsAlwaysBuiltByOpus(t *testing.T) {
	e := newEnv(t)
	for kind, fallback := range map[string]any{
		"additive":      "high_risk",
		"refactor":      "high_risk",
		"behavior_one":  "high_risk",
		"behavior_many": nil,
	} {
		e.jev.clearAnswer(kind)
		e.jev.nouls["stored_data"] = 0.9
		record := e.mustDecide(t, "a part")
		check(t, kind, record, want{
			builder: "claude-opus-5-5", effort: "high", risk: "high",
			reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: fallback,
		})
		if got := record["jev"].(map[string]any)["kind"]; got != kind {
			t.Errorf("%s: jev.kind = %v, want the kind Jev read", kind, got)
		}
	}

	sol := func(risk string, reviewers ...string) want {
		return want{builder: "gpt-6.2-sol", effort: "medium", risk: risk, reviewers: reviewers}
	}
	e.jev.clearAnswer("refactor")
	check(t, "refactor, low", e.mustDecide(t, "a part"), sol("low"))
	e.jev.nouls["stored_data"] = 0.5
	check(t, "refactor, medium", e.mustDecide(t, "a part"), sol("medium", "claude-opus-5-5"))
}

func TestHighRiskKeepsAnEarlierFallbackReason(t *testing.T) {
	e := newEnv(t)
	e.jev.clearAnswer("refactor")
	e.jev.kindP, e.jev.nouls["security"] = 0.4, 0.9
	check(t, "kind unsure, high risk", e.mustDecide(t, "a part"), want{
		builder: "claude-opus-5-5", effort: "high", risk: "high",
		reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: "kind_unsure",
	})
}

func TestFallbackBuilderStillGetsTheRiskLevelsReviewers(t *testing.T) {
	e := newEnv(t)
	e.jev.nouls = map[string]float64{"fits": 0.1, "security": 0.9}
	check(t, "no kind, high risk", e.mustDecide(t, "a part"), want{
		builder: "claude-opus-5-5", effort: "high", risk: "high",
		reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: "no_kind_fits",
	})
}

// Risk: any hazard at 0.7 or more is high. Else any hazard at 0.3 or more is
// medium. Else existing_behavior at 0.3 or more is medium. Else low.
func TestRiskTruthTable(t *testing.T) {
	e := newEnv(t)
	type row struct {
		nouls map[string]float64
		want  want
	}
	rows := []row{
		{map[string]float64{}, lowSonnet},
		{map[string]float64{"existing_behavior": 0.29, "stored_data": 0.29}, lowSonnet},
		{map[string]float64{"existing_behavior": 0.3}, mediumSonnet},
		{map[string]float64{"existing_behavior": 0.99}, mediumSonnet},
		{map[string]float64{"security": 0.5, "hard_to_undo": 0.8}, highOpus},
		{map[string]float64{"existing_behavior": 0.99, "shared_interface": 0.7}, highOpus},
	}
	for _, hazard := range hazardIDs {
		rows = append(rows,
			row{map[string]float64{hazard: 0.7}, highOpus},
			row{map[string]float64{hazard: 0.69}, mediumSonnet},
			row{map[string]float64{hazard: 0.3}, mediumSonnet},
			row{map[string]float64{hazard: 0.29}, lowSonnet},
		)
	}
	for _, r := range rows {
		e.jev.clearAnswer("additive")
		for id, p := range r.nouls {
			e.jev.nouls[id] = p
		}
		data, _ := json.Marshal(r.nouls)
		check(t, string(data), e.mustDecide(t, "a part"), r.want)
	}
}

func TestJevErrorFallsBackAndCountsAsHighRisk(t *testing.T) {
	e := newEnv(t)
	e.jev.status = http.StatusInternalServerError
	record := e.mustDecide(t, "a part")
	check(t, "500", record, want{
		builder: "claude-opus-5-5", effort: "high", risk: "high",
		reviewers: []string{"gpt-6.3-astra", "gemini-4-neon-high"}, fallback: "jev_error", riskFallback: "jev_error",
	})
	jev := record["jev"].(map[string]any)
	if jev["error"] == nil || jev["kind"] != nil {
		t.Errorf("jev = %v, want an error and no answer", jev)
	}
	if n := e.jev.requestCount(); n != 1 {
		t.Errorf("a 500 was sent %d times, want once", n)
	}
}

func TestJevTimeoutFallsBack(t *testing.T) {
	e := newEnv(t)
	e.editRouting(t, "timeout_seconds = 10", "timeout_seconds = 1")
	e.jev.block = true
	record := e.mustDecide(t, "a part")
	if record["fallback"] != "jev_error" || record["builder"] != "claude-opus-5-5" {
		t.Errorf("fallback %v builder %v, want jev_error claude-opus-5-5", record["fallback"], record["builder"])
	}
}

func TestRateLimitAndOverloadAreRetriedThenAnswered(t *testing.T) {
	e := newEnv(t)
	e.jev.failures = []failure{{429, "0"}, {529, "0"}}
	check(t, "429 then 529", e.mustDecide(t, "a part"), lowSonnet)
	if n := e.jev.requestCount(); n != 3 {
		t.Errorf("Jev got %d requests, want 3", n)
	}
}

func TestRetryWithoutRetryAfterBacksOff(t *testing.T) {
	e := newEnv(t)
	e.jev.failures = []failure{{429, ""}}
	start := time.Now()
	check(t, "429 without retry-after", e.mustDecide(t, "a part"), lowSonnet)
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Errorf("retried after %v, want a backoff", elapsed)
	}
}

func TestRetriesStopAfterFourAttempts(t *testing.T) {
	e := newEnv(t)
	e.jev.failures = slices.Repeat([]failure{{529, "0"}}, 10)
	record := e.mustDecide(t, "a part")
	if record["fallback"] != "jev_error" || record["risk"] != "high" {
		t.Errorf("fallback %v risk %v, want jev_error high", record["fallback"], record["risk"])
	}
	if n := e.jev.requestCount(); n != 4 {
		t.Errorf("Jev got %d requests, want 4", n)
	}
}

func TestRetryAfterBeyondTheTimeoutGivesUpAtOnce(t *testing.T) {
	e := newEnv(t)
	e.jev.failures = []failure{{429, "60"}}
	start := time.Now()
	record := e.mustDecide(t, "a part")
	if record["fallback"] != "jev_error" || e.jev.requestCount() != 1 || time.Since(start) > 2*time.Second {
		t.Errorf("fallback %v after %d requests in %v, want jev_error after 1 at once",
			record["fallback"], e.jev.requestCount(), time.Since(start))
	}
}

func TestOtherClientErrorsAreNotRetried(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized} {
		e := newEnv(t)
		e.jev.status = status
		record := e.mustDecide(t, "a part")
		if record["fallback"] != "jev_error" || e.jev.requestCount() != 1 {
			t.Errorf("HTTP %d: fallback %v after %d requests, want jev_error after 1", status, record["fallback"], e.jev.requestCount())
		}
	}
}

func TestJevGetsTheDescriptionAndEveryQuestionInOneRequest(t *testing.T) {
	e := newEnv(t)
	e.mustDecide(t, "Add a GET /files/{id}/status endpoint")
	if n := e.jev.requestCount(); n != 1 {
		t.Fatalf("Jev got %d requests, want 1", n)
	}
	req, raw := e.jev.lastRequest(t)

	state, _ := json.Marshal(req["state"])
	if string(state) != `{"part":{"description":"Add a GET /files/{id}/status endpoint"}}` {
		t.Errorf("state = %s", state)
	}
	if req["model"] != "jev-1.14.0" {
		t.Errorf("model = %v, want the pinned jev-1.14.0", req["model"])
	}
	if e.jev.auth != "Bearer "+testKey {
		t.Errorf("Authorization header is not the key from the key file")
	}

	questions := req["questions"].(map[string]any)
	wantIDs := append([]string{"kind", "fits", "existing_behavior"}, hazardIDs...)
	if got := slices.Sorted(maps.Keys(questions)); !slices.Equal(got, slices.Sorted(slices.Values(wantIDs))) {
		t.Errorf("question ids %v, want %v", got, wantIDs)
	}
	for id, q := range questions {
		q := q.(map[string]any)
		if !strings.Contains(q["instructions"].(string), "`part.description`") {
			t.Errorf("%s does not name `part.description`: %q", id, q["instructions"])
		}
		wantType := "noul"
		if id == "kind" {
			wantType = "choice"
		}
		if q["type"] != wantType {
			t.Errorf("%s is a %v, want %s", id, q["type"], wantType)
		}
		if criteria := q["criteria"].(map[string]any); wantType == "noul" && (criteria["true"] == "" || criteria["false"] == "") {
			t.Errorf("%s has criteria %v, want true and false", id, criteria)
		}
	}

	// Jev reads every instruction and criterion: none may name a model.
	text := strings.ToLower(string(raw))
	for _, model := range []string{"claude", "gpt", "gemini", "opus", "sonnet"} {
		if strings.Contains(text, model) {
			t.Errorf("the request names a model: %q", model)
		}
	}
	if got := optionOrder(t, raw); !slices.Equal(got, []string{"additive", "refactor", "behavior_one", "behavior_many"}) {
		t.Errorf("change-kind options sent in order %v", got)
	}
}

// optionOrder reads the change-kind option names in the order they were sent.
func optionOrder(t *testing.T, raw []byte) []string {
	t.Helper()
	var req struct {
		Questions struct {
			Kind struct {
				Criteria json.RawMessage `json:"criteria"`
			} `json:"kind"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(req.Questions.Kind.Criteria))
	decoder.Token() // {
	var names []string
	for decoder.More() {
		name, _ := decoder.Token()
		names = append(names, name.(string))
		var skip any
		decoder.Decode(&skip)
	}
	return names
}

func TestRecordLogsEveryAnswerAndTheVersionJevAnsweredWith(t *testing.T) {
	e := newEnv(t)
	e.jev.model = "jev-1.15.2"
	e.jev.nouls = map[string]float64{"fits": 0.8, "stored_data": 0.4, "existing_behavior": 0.2}
	jev := e.mustDecide(t, "a part")["jev"].(map[string]any)
	if jev["model"] != "jev-1.15.2" {
		t.Errorf("jev.model = %v, want the version in the response", jev["model"])
	}
	if jev["fits"] != 0.8 || jev["existing_behavior"] != 0.2 || jev["kind"] != "additive" {
		t.Errorf("jev fits %v existing_behavior %v kind %v", jev["fits"], jev["existing_behavior"], jev["kind"])
	}
	if p := jev["kind_probabilities"].(map[string]any); len(p) != 4 || p["additive"] != 0.9 {
		t.Errorf("kind_probabilities = %v", p)
	}
	hazards := jev["hazards"].(map[string]any)
	for _, hazard := range hazardIDs {
		if _, ok := hazards[hazard]; !ok {
			t.Errorf("hazards has no %s: %v", hazard, hazards)
		}
	}
	if hazards["stored_data"] != 0.4 {
		t.Errorf("hazards.stored_data = %v, want 0.4", hazards["stored_data"])
	}
}

func TestProjectOverrideChangesOnlyWhatItSets(t *testing.T) {
	e := newEnv(t)
	override := "[kinds.additive]\nbuilder = \"gpt-6.3-astra\"\n"
	if err := os.WriteFile(filepath.Join(e.project, ".agent-router.toml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	e.jev.nouls["existing_behavior"] = 0.5
	record := e.mustDecide(t, "a part")
	check(t, "override", record, want{builder: "gpt-6.3-astra", effort: "medium", risk: "medium", reviewers: []string{"claude-opus-5-5"}})
	if !strings.HasPrefix(record["routing_file"].(string), "global@v0.4.0+project@") {
		t.Errorf("routing_file = %v, want it to name the project override", record["routing_file"])
	}
	req, _ := e.jev.lastRequest(t)
	criteria := req["questions"].(map[string]any)["kind"].(map[string]any)["criteria"].(map[string]any)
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

func TestRoutingFileRejectsBadQuestions(t *testing.T) {
	for name, edit := range map[string][2]string{
		"question without the path": {"Does `part.description` describe one piece", "Does the part describe one piece"},
		"unknown hazard":            {"[questions.hazards.security]", "[questions.hazards.money]\ninstructions = \"Is `part.description` about money?\"\ntrue = \"yes\"\nfalse = \"no\"\n\n[questions.hazards.security]"},
		"missing false criterion":   {"false = \"Reverting the commit", "untrue = \"Reverting the commit"},
		"thresholds out of order":   {"no = 0.3", "no = 0.8"},
		"unknown risk builder":      {"reviewers = 2\nbuilder = \"claude-opus-5-5\"", "reviewers = 2\nbuilder = \"claude-opus-9\""},
		"builder below high risk":   {"reviewers = 1\n", "reviewers = 1\nbuilder = \"claude-opus-5-5\"\n"},
	} {
		e := newEnv(t)
		e.editRouting(t, edit[0], edit[1])
		if _, err := e.decide(t, "a part"); err == nil {
			t.Errorf("%s: the routing file was accepted", name)
		}
		if e.jev.requestCount() != 0 {
			t.Errorf("%s: Jev was asked before the routing file was checked", name)
		}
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

func (inst *env) writeLabels(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (inst *env) eval(t *testing.T, labels string, extra ...string) (string, error) {
	t.Helper()
	args := append([]string{"eval", "--labels", labels, "--routing", inst.routing, "--jev-key-file", inst.keyFile}, extra...)
	var stdout bytes.Buffer
	err := run(t.Context(), args, &stdout)
	return stdout.String(), err
}

var evalLabels = []string{
	`{"id":1,"source":"a#1","description":"Add a status endpoint","kind":"additive","risk":"low","reason":"new"}`,
	`{"id":2,"source":"a#2","description":"Rename the config loader","kind":"refactor","risk":"high","reason":"x"}`,
	`{"id":3,"source":"a#3","description":"Fix the retry loop","kind":"behavior_one","risk":"medium","reason":"x"}`,
	`{"id":4,"source":"a#4","description":"Update the README","kind":"none","risk":"low","reason":"docs"}`,
}

func TestEvalComparesTheRoutingWithTheLabelsAndWritesNoLog(t *testing.T) {
	e := newEnv(t)
	out, err := e.eval(t, e.writeLabels(t, evalLabels...))
	if err != nil {
		t.Fatalf("route eval: %v", err)
	}
	// Jev answers additive and low risk for every row. The tune set is rows
	// 1, 2 and 4: row 1 is right on both, row 2 is wrong on both and an
	// under-call, row 4 is wrong on kind.
	for _, line := range []string{
		"#1 run 1  kind: want additive, got additive ok  risk: want low, got low ok",
		"#2 run 1  kind: want refactor, got additive WRONG  risk: want high, got low WRONG",
		"kind accuracy: 1/3 (33%)",
		"risk accuracy: 2/3 (67%)",
		"risk under-calls (label higher than routing): 1\n  #2 run 1: want high, got low | hazards: stored_data 0.05",
		"fallbacks: no_kind_fits 0, kind_unsure 0, jev_error 0",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("output lacks %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "#3 run") {
		t.Errorf("the tune set ran held-out row 3:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.stateDir, "agent-router")); !os.IsNotExist(err) {
		t.Errorf("eval wrote the decision log: %v", err)
	}
}

func TestEvalHoldoutRunsOnlyIdsDivisibleByThree(t *testing.T) {
	e := newEnv(t)
	out, err := e.eval(t, e.writeLabels(t, evalLabels...), "--set", "holdout", "--runs", "2")
	if err != nil {
		t.Fatalf("route eval: %v", err)
	}
	if !strings.Contains(out, "#3 run 1") || !strings.Contains(out, "#3 run 2") || strings.Contains(out, "#1 run") {
		t.Errorf("holdout output:\n%s", out)
	}
	if n := e.jev.requestCount(); n != 2 {
		t.Errorf("Jev got %d requests, want one per row per run, 2", n)
	}
}

func TestEvalReverseKindsSendsTheOptionsInReverse(t *testing.T) {
	e := newEnv(t)
	if _, err := e.eval(t, e.writeLabels(t, evalLabels[0]), "--reverse-kinds"); err != nil {
		t.Fatalf("route eval: %v", err)
	}
	_, raw := e.jev.lastRequest(t)
	if got := optionOrder(t, raw); !slices.Equal(got, []string{"behavior_many", "behavior_one", "refactor", "additive"}) {
		t.Errorf("change-kind options sent in order %v", got)
	}
}

func TestEvalRejectsABadLabel(t *testing.T) {
	e := newEnv(t)
	bad := `{"id":5,"source":"a#5","description":"x","kind":"feature","risk":"low","reason":"x"}`
	if _, err := e.eval(t, e.writeLabels(t, evalLabels[0], bad)); err == nil {
		t.Error("a label with an unknown kind was accepted")
	}
	if e.jev.requestCount() != 0 {
		t.Error("Jev was asked before the labels were checked")
	}
}

func TestCommittedLabelsHoldTenOfThirtyOut(t *testing.T) {
	labels, err := readLabels("../../eval/labels.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	held := 0
	for _, l := range labels {
		if heldOut(l.ID) {
			held++
		}
	}
	if len(labels) != 30 || held != 10 {
		t.Errorf("%d labels, %d held out; want 30 and 10", len(labels), held)
	}
}
