package router

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}

	day := now.Format("2006-01-02")
	sameDay := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var existing struct{ ID string }
		if json.Unmarshal(scanner.Bytes(), &existing) == nil && strings.HasPrefix(existing.ID, day+"-") {
			sameDay++
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	record.ID = fmt.Sprintf("%s-%04d", day, sameDay+1)

	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = file.Write(append(line, '\n'))
	return err
}
