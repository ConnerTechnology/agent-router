package router

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Record is one line of a project's decision log. `route decide` writes it
// with the outcome empty; later steps fill in the rest.
type Record struct {
	ID             string         `json:"id"`
	Project        string         `json:"project"`
	FeatureIssue   *int           `json:"feature_issue"`
	PartIssue      *int           `json:"part_issue"`
	Description    string         `json:"description"`
	Jev            JevRecord      `json:"jev"`
	RoutingFile    string         `json:"routing_file"`
	Builder        string         `json:"builder"`
	Effort         string         `json:"effort"`
	Risk           Risk           `json:"risk"`
	RiskFallback   *Reason        `json:"risk_fallback"`
	Override       *Override      `json:"override"`
	Reviewers      []string       `json:"reviewers"`
	Fallback       *Reason        `json:"fallback"`
	Shadow         *Shadow        `json:"shadow"`
	EntireSessions []string       `json:"entire_sessions"`
	Outcome        Outcome        `json:"outcome"`
	ShadowOutcome  *ShadowOutcome `json:"shadow_outcome"`
}

// JevRecord holds Jev's answer, or the error when there is none.
type JevRecord struct {
	// The version that answered, or the one asked for when Jev failed.
	Model     string `json:"model"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
	*Answer
}

// Override is the lead's current picks for a decision, folded from its
// override lines: Builder and Reviewers are what `route run` starts, with
// the router's own picks left in the record's builder and reviewers, so the
// retro can compare the two. A dropped reviewer is gone from Reviewers.
// Changes lists each override line in log order, with its reason. A record
// with no override lines has a nil Override.
type Override struct {
	Builder   string           `json:"builder"`
	Reviewers []string         `json:"reviewers"`
	Changes   []OverrideChange `json:"changes"`
}

// OverrideChange is one override line as the folded record shows it: a new
// builder, any number of reviewers replaced or dropped, or both, and why.
type OverrideChange struct {
	Builder    string         `json:"builder,omitempty"`
	Reviewers  []ReviewerSwap `json:"reviewers,omitempty"`
	Reason     string         `json:"reason"`
	RecordedAt time.Time      `json:"recorded_at"`
}

// ReviewerSwap replaces reviewer Old with New, or drops Old when New is nil
// (null in the log).
type ReviewerSwap struct {
	Old string  `json:"old"`
	New *string `json:"new"`
}

// CurrentBuilder is the builder `route run` starts: the lead's override, or
// the router's pick.
func (inst Record) CurrentBuilder() string {
	if inst.Override != nil {
		return inst.Override.Builder
	}
	return inst.Builder
}

// CurrentReviewers are the reviewers `route run` accepts: the router's picks
// with the lead's replacements made.
func (inst Record) CurrentReviewers() []string {
	if inst.Override != nil {
		return inst.Override.Reviewers
	}
	return inst.Reviewers
}

type Shadow struct {
	Builder string `json:"builder"`
	Locked  bool   `json:"locked"`
}

type Outcome struct {
	ChecksPassed     *bool   `json:"checks_passed"`
	FixRounds        *int    `json:"fix_rounds"`
	RedoneBy         *string `json:"redone_by"`
	ReworkAfterMerge *bool   `json:"rework_after_merge"`
}

type ShadowOutcome struct {
	ChecksPassed *bool `json:"checks_passed"`
	FixRounds    *int  `json:"fix_rounds"`
}

// LogPath is the project's decision log under the XDG state directory.
func LogPath(project string) (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "agent-router", strings.ReplaceAll(project, "/", "-")+".jsonl"), nil
}

// AppendRecord gives the record the next id for its day and appends it to the
// log as one line. The log is locked while it is read and written, so two
// `route decide` runs never get the same id.
func AppendRecord(path string, record *Record, now time.Time) error {
	return withLog(path, createLog, syscall.LOCK_EX, func(file *os.File) error {
		day := now.Format("2006-01-02")
		sameDay := 0
		if err := eachLine(file, func(line []byte) {
			var existing struct{ ID string }
			if json.Unmarshal(line, &existing) == nil && strings.HasPrefix(existing.ID, day+"-") {
				sameDay++
			}
		}); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		record.ID = fmt.Sprintf("%s-%04d", day, sameDay+1)
		return appendLine(file, record)
	})
}

// FindDecision returns the project's decision with this id from the log, with
// its outcome lines and run records folded in. A missing log has no
// decisions, and FindDecision leaves it missing.
func FindDecision(path, project, id string) (Record, error) {
	var found Record
	err := withLog(path, readLog, syscall.LOCK_SH, func(file *os.File) error {
		var err error
		found, err = foldDecision(file, path, project, id)
		return err
	})
	return found, notFoundIfMissing(err, path, id)
}

// notFoundIfMissing reports a missing log as a decision not found in it.
func notFoundIfMissing(err error, path, id string) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no decision %q in %s: the log does not exist", id, path)
	}
	return err
}

// foldDecision reads the decision with this id from the log and refuses it
// when it belongs to another project: two projects can share a log, since
// LogPath turns both acme-tools/api and acme/tools-api into one file name.
// Its outcome is the decision line's, then each outcome line for it in order,
// a later line setting only the fields it has. Its override takes each
// override line for it in order. Its entire_sessions gains the session ids of
// its run records, in run order, each once.
func foldDecision(file *os.File, path, project, id string) (Record, error) {
	var found *Record
	var outcomes []OutcomeRecord
	var overrides []OverrideRecord
	var sessions []string
	err := eachLine(file, func(line []byte) {
		var kind struct {
			Record string `json:"record"`
		}
		if json.Unmarshal(line, &kind) != nil {
			return
		}
		switch kind.Record {
		case "":
			var record Record
			if found == nil && json.Unmarshal(line, &record) == nil && record.ID == id {
				found = &record
			}
		case "outcome":
			var outcome OutcomeRecord
			if json.Unmarshal(line, &outcome) == nil && outcome.Decision == id {
				outcomes = append(outcomes, outcome)
			}
		case "override":
			var override OverrideRecord
			if json.Unmarshal(line, &override) == nil && override.Decision == id {
				overrides = append(overrides, override)
			}
		case "run":
			var run RunRecord
			if json.Unmarshal(line, &run) == nil && run.Decision == id {
				sessions = append(sessions, run.SessionID)
			}
		}
	})
	if err != nil {
		return Record{}, fmt.Errorf("%s: %w", path, err)
	}
	if found == nil {
		return Record{}, fmt.Errorf("no decision %q in %s", id, path)
	}
	if found.Project != project {
		return Record{}, fmt.Errorf("decision %s belongs to project %s, not %s", id, found.Project, project)
	}
	for _, outcome := range outcomes {
		found.Outcome.apply(outcome)
	}
	for _, override := range overrides {
		found.applyOverride(override)
	}
	if found.EntireSessions == nil {
		found.EntireSessions = []string{}
	}
	for _, session := range sessions {
		if session != "" && !slices.Contains(found.EntireSessions, session) {
			found.EntireSessions = append(found.EntireSessions, session)
		}
	}
	return *found, nil
}

// OutcomeRecord is the log line `route outcome` appends. It has no id of its
// own; Decision links it to the decision it records. A field left nil was not
// given and is left out of the line, so it keeps the value an earlier outcome
// line set.
type OutcomeRecord struct {
	Record           string    `json:"record"` // always "outcome"
	Decision         string    `json:"decision"`
	ChecksPassed     *bool     `json:"checks_passed,omitempty"`
	FixRounds        *int      `json:"fix_rounds,omitempty"`
	RedoneBy         *string   `json:"redone_by,omitempty"`
	ReworkAfterMerge *bool     `json:"rework_after_merge,omitempty"`
	RecordedAt       time.Time `json:"recorded_at"`
}

func (inst *Outcome) apply(line OutcomeRecord) {
	if line.ChecksPassed != nil {
		inst.ChecksPassed = line.ChecksPassed
	}
	if line.FixRounds != nil {
		inst.FixRounds = line.FixRounds
	}
	if line.RedoneBy != nil {
		inst.RedoneBy = line.RedoneBy
	}
	if line.ReworkAfterMerge != nil {
		inst.ReworkAfterMerge = line.ReworkAfterMerge
	}
}

// AppendOutcome appends an outcome line for the project's decision and returns
// the decision with it folded in. It refuses an unknown decision id, another
// project's decision, a negative fix-rounds, and a line that would leave the decision without both
// checks_passed and fix_rounds, which only a first outcome can do. The log
// stays locked from the read to the write, so two outcomes for one decision
// cannot both pass as its first.
func AppendOutcome(path, project string, outcome OutcomeRecord, now time.Time) (Record, error) {
	outcome.Record = "outcome"
	outcome.RecordedAt = now
	if outcome.FixRounds != nil && *outcome.FixRounds < 0 {
		return Record{}, fmt.Errorf("fix rounds %d: must be 0 or more", *outcome.FixRounds)
	}
	var folded Record
	err := withLog(path, appendLog, syscall.LOCK_EX, func(file *os.File) error {
		decision, err := foldDecision(file, path, project, outcome.Decision)
		if err != nil {
			return err
		}
		decision.Outcome.apply(outcome)
		if decision.Outcome.ChecksPassed == nil || decision.Outcome.FixRounds == nil {
			return fmt.Errorf("decision %s has no outcome yet: its first outcome needs both --checks-passed and --fix-rounds", outcome.Decision)
		}
		if err := appendLine(file, outcome); err != nil {
			return fmt.Errorf("appending the outcome to the decision log: %w", err)
		}
		folded = decision
		return nil
	})
	return folded, notFoundIfMissing(err, path, outcome.Decision)
}

// OverrideRecord is the log line `route override` appends. It has no id of its
// own; Decision links it to the decision whose picks it changes. It sets a
// new Builder, Reviewers to replace or drop, or both, and they all apply at
// once.
type OverrideRecord struct {
	Record     string         `json:"record"` // always "override"
	Decision   string         `json:"decision"`
	Builder    string         `json:"builder,omitempty"`
	Reviewers  []ReviewerSwap `json:"reviewers,omitempty"`
	Reason     string         `json:"reason"`
	RecordedAt time.Time      `json:"recorded_at"`
}

// picksAfter returns the builder and reviewers once the line applies to the
// current ones. Every swap applies at once, to the reviewers before the line:
// each current reviewer a swap names becomes its new model, or is dropped
// when the new model is nil, and the others keep their place.
func picksAfter(builder string, reviewers []string, line OverrideRecord) (string, []string) {
	if line.Builder != "" {
		builder = line.Builder
	}
	after := []string{}
	for _, reviewer := range reviewers {
		i := slices.IndexFunc(line.Reviewers, func(swap ReviewerSwap) bool { return swap.Old == reviewer })
		switch {
		case i < 0:
			after = append(after, reviewer)
		case line.Reviewers[i].New != nil:
			after = append(after, *line.Reviewers[i].New)
		}
	}
	return builder, after
}

// applyOverride folds one override line into the record's current picks.
func (inst *Record) applyOverride(line OverrideRecord) {
	if inst.Override == nil {
		inst.Override = &Override{
			Builder:   inst.Builder,
			Reviewers: append([]string{}, inst.Reviewers...),
			Changes:   []OverrideChange{},
		}
	}
	inst.Override.Builder, inst.Override.Reviewers = picksAfter(inst.Override.Builder, inst.Override.Reviewers, line)
	inst.Override.Changes = append(inst.Override.Changes, OverrideChange{
		Builder:    line.Builder,
		Reviewers:  line.Reviewers,
		Reason:     line.Reason,
		RecordedAt: line.RecordedAt,
	})
}

// checkOverride refuses a line that names a reviewer the decision does not
// have now, or names one twice, and checks the picks the whole line leaves:
// each model is in the routing file with a CLI for its role, a reviewer is
// never from the builder's family, and no two reviewers share a family.
func checkOverride(cfg Config, decision Record, line OverrideRecord) error {
	if strings.TrimSpace(line.Reason) == "" {
		return errors.New("an override needs a reason")
	}
	if line.Builder == "" && len(line.Reviewers) == 0 {
		return errors.New("an override changes the builder, a reviewer, or both")
	}
	builder, reviewers := decision.CurrentBuilder(), decision.CurrentReviewers()
	if line.Builder != "" && line.Builder == builder {
		return fmt.Errorf("%s already builds decision %s", builder, decision.ID)
	}
	named := map[string]bool{}
	for _, swap := range line.Reviewers {
		if !slices.Contains(reviewers, swap.Old) {
			return fmt.Errorf("decision %s has no reviewer %q; its reviewers are %v", decision.ID, swap.Old, reviewers)
		}
		if named[swap.Old] {
			return fmt.Errorf("reviewer %s is named twice; name each reviewer once", swap.Old)
		}
		named[swap.Old] = true
		if swap.New != nil && *swap.New == swap.Old {
			return fmt.Errorf("--reviewer %s=%s replaces %s with itself", swap.Old, swap.Old, swap.Old)
		}
	}

	newBuilder, newReviewers := picksAfter(builder, reviewers, line)
	family := func(name string) Family { return cfg.Models[name].Family }
	model := func(name string, role Role) error {
		m, ok := cfg.Models[name]
		if !ok {
			return fmt.Errorf("%s is not a model in the routing file", name)
		}
		cli := cfg.CLIs[m.Family]
		if args := map[Role][]string{Build: cli.Build, Review: cli.Review}[role]; len(args) == 0 {
			return fmt.Errorf("%s cannot %s: clis.%s has no %s", name, role, m.Family, role)
		}
		return nil
	}
	if err := model(newBuilder, Build); err != nil {
		return err
	}
	for i, reviewer := range newReviewers {
		if err := model(reviewer, Review); err != nil {
			return err
		}
		if family(reviewer) == family(newBuilder) {
			hint := ""
			if line.Builder != "" && slices.Contains(reviewers, reviewer) {
				hint = fmt.Sprintf("; replace or drop it in the same call, with --reviewer %s=<model> or %s=none", reviewer, reviewer)
			}
			return fmt.Errorf("reviewer %s is in the %s family, as the builder %s is; a reviewer must be from another family%s", reviewer, family(reviewer), newBuilder, hint)
		}
		for _, other := range newReviewers[:i] {
			if other == reviewer {
				return fmt.Errorf("%s would review decision %s twice", reviewer, decision.ID)
			}
			if family(other) == family(reviewer) {
				return fmt.Errorf("reviewers %s and %s are both in the %s family; each reviewer must be from its own family", other, reviewer, family(reviewer))
			}
		}
	}
	return nil
}

// AppendOverride appends an override line for the project's decision and
// returns the decision with it folded in. It refuses an unknown decision id,
// another project's decision, and an override checkOverride refuses against
// the decision's current picks. The log stays locked from the read to the
// write, so two overrides are each checked against the other.
func AppendOverride(path, project string, cfg Config, override OverrideRecord, now time.Time) (Record, error) {
	override.Record = "override"
	override.RecordedAt = now
	var folded Record
	err := withLog(path, appendLog, syscall.LOCK_EX, func(file *os.File) error {
		decision, err := foldDecision(file, path, project, override.Decision)
		if err != nil {
			return err
		}
		if err := checkOverride(cfg, decision, override); err != nil {
			return err
		}
		if err := appendLine(file, override); err != nil {
			return fmt.Errorf("appending the override to the decision log: %w", err)
		}
		decision.applyOverride(override)
		folded = decision
		return nil
	})
	return folded, notFoundIfMissing(err, path, override.Decision)
}

// ReadLog returns the whole log, read under a shared lock so it never ends in
// half a line.
func ReadLog(path string) ([]byte, error) {
	var data []byte
	err := withLog(path, readLog, syscall.LOCK_SH, func(file *os.File) error {
		var err error
		data, err = io.ReadAll(file)
		return err
	})
	return data, err
}

// Role is what a worker does for a decision.
type Role string

const (
	Build  Role = "build"
	Review Role = "review"
)

// RunStatus is how a worker run ended.
type RunStatus string

const (
	RunOK RunStatus = "ok"
	// RunFailed: the CLI exited nonzero or reported an error.
	RunFailed RunStatus = "failed"
	// RunUsageLimit: the model's account is at its usage limit. The lead
	// re-routes to the Claude model for the same change kind.
	RunUsageLimit RunStatus = "usage_limit"
	// RunAuthFailed: the CLI is not signed in. Someone has to sign it in.
	RunAuthFailed RunStatus = "auth_failed"
	// RunForbiddenPlugin: the worker's session loaded a plugin workers must
	// not have, such as pstack, and route stopped it.
	RunForbiddenPlugin RunStatus = "forbidden_plugin"
)

// RunRecord is the log line `route run` appends for each worker run. It has no
// id of its own; Decision links it to the decision it ran for.
type RunRecord struct {
	Record    string    `json:"record"` // always "run"
	Decision  string    `json:"decision"`
	Role      Role      `json:"role"`
	Model     string    `json:"model"`
	Effort    string    `json:"effort"`
	Dir       string    `json:"dir"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Status    RunStatus `json:"status"`
	// ExitCode is the CLI's own exit code, -1 when route stopped it.
	ExitCode int `json:"exit_code"`
	// SessionID is the CLI's session, thread or conversation id, empty when
	// it reported none.
	SessionID string `json:"session_id"`
	RunFile   string `json:"run_file"`
	// Denied names the tool calls the CLI refused the worker, such as
	// "Bash: git status". A review with any fails; a build only warns.
	Denied []string `json:"denied,omitempty"`
}

// AppendRun appends a run record to the log.
func AppendRun(path string, run RunRecord) error {
	run.Record = "run"
	return withLog(path, createLog, syscall.LOCK_EX, func(file *os.File) error { return appendLine(file, run) })
}

// How withLog opens the log. Only a writer that creates a record may create
// the log; a lookup on a missing log fails with an os.ErrNotExist error.
const (
	readLog   = os.O_RDONLY
	appendLog = os.O_RDWR | os.O_APPEND
	createLog = os.O_CREATE | os.O_RDWR | os.O_APPEND
)

func withLog(path string, mode, lock int, fn func(*os.File) error) error {
	if mode&os.O_CREATE != 0 {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(path, mode, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), lock); err != nil {
		return err
	}
	return fn(file)
}

func eachLine(file *os.File, fn func([]byte)) error {
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		fn(scanner.Bytes())
	}
	return scanner.Err()
}

func appendLine(file *os.File, value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	return err
}
