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

type Override struct {
	Builder string `json:"builder"`
	Reason  string `json:"reason"`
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
// a later line setting only the fields it has. Its entire_sessions gains the
// session ids of its run records, in run order, each once.
func foldDecision(file *os.File, path, project, id string) (Record, error) {
	var found *Record
	var outcomes []OutcomeRecord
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
