package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agentrouter "github.com/ConnerTechnology/agent-router"
	"github.com/ConnerTechnology/agent-router/internal/router"
)

// Exit codes for `route run`. Any other failure exits 1.
const (
	ExitUsageLimit      = 3
	ExitForbiddenPlugin = 4
	ExitAuthFailed      = 5
)

// exitError carries an exit code other than 1 out of run.
type exitError struct {
	code int
	err  error
}

func (inst exitError) Error() string { return inst.err.Error() }

// runWorker starts the router's pick for a decision: its builder, or one of
// its reviewers, in the given worktree.
func runWorker(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	id := flags.String("id", "", "the decision id from route decide")
	role := flags.String("role", "", "build or review")
	reviewer := flags.String("reviewer", "", "with --role review: which of the decision's reviewers")
	dir := flags.String("dir", "", "the worktree the worker runs in")
	promptFile := flags.String("prompt-file", "", "file holding the worker's prompt")
	routing := flags.String("routing", "", "a routing file to use instead of the built-in global one")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *id == "" || *dir == "" || *promptFile == "" || (*role != string(router.Build) && *role != string(router.Review)) {
		return errors.New(usage)
	}

	// The CLIs come from the global routing file only: a project override,
	// which lives in the worktree the worker edits, cannot change what runs.
	global := agentrouter.GlobalRouting
	if *routing != "" {
		var err error
		if global, err = os.ReadFile(*routing); err != nil {
			return err
		}
	}
	cfg, err := router.LoadConfig(global, "")
	if err != nil {
		return err
	}
	worktree, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	prompt, err := os.ReadFile(*promptFile)
	if err != nil {
		return err
	}
	name, err := projectName(worktree)
	if err != nil {
		return err
	}
	logPath, err := router.LogPath(name)
	if err != nil {
		return err
	}
	decision, err := router.FindDecision(logPath, name, *id)
	if err != nil {
		return err
	}

	model, err := pick(decision, router.Role(*role), *reviewer)
	if err != nil {
		return err
	}
	family := cfg.Models[model].Family
	cli, ok := cfg.CLIs[family]
	if !ok {
		return fmt.Errorf("%s: no CLI for family %q in the routing file", model, family)
	}
	template := cli.Review
	if router.Role(*role) == router.Build {
		template = cli.Build
	}
	if len(template) == 0 {
		return fmt.Errorf("%s cannot %s: clis.%s has no %s", model, *role, family, *role)
	}
	argv := router.Placeholders{
		Model:  model,
		Effort: decision.Effort,
		Dir:    worktree,
		Prompt: string(prompt),
	}.Args(template)

	start := time.Now().UTC()
	runFile, err := createRunFile(filepath.Join(filepath.Dir(logPath), "runs", strings.TrimSuffix(filepath.Base(logPath), ".jsonl"),
		fmt.Sprintf("%s-%s-%s-%s", *id, *role, model, start.Format("20060102T150405"))))
	if err != nil {
		return err
	}
	defer runFile.Close()
	// A reviewer must leave the worktree as it found it. The CLIs' allow rules
	// cannot promise that (`git diff --output=<file>` writes a file), so route
	// compares the worktree before and after.
	var before worktreeState
	if router.Role(*role) == router.Review {
		if before, err = snapshotWorktree(ctx, worktree); err != nil {
			return err
		}
	}
	worker, err := startWorker(ctx, cli, family, worktree, argv, runFile)
	if err != nil {
		return err
	}
	changed := ""
	if router.Role(*role) == router.Review {
		after, err := snapshotWorktree(ctx, worktree)
		if err != nil {
			changed = "route could not check the worktree after the review: " + err.Error()
		} else {
			changed = before.diff(after)
		}
	}

	// Denied tool calls fail a review, which cannot be trusted without the
	// reads it was refused; a build may have worked around them, so they only
	// warn. Each reason goes first in the error, so its first line keeps it.
	if len(worker.result.Denied) > 0 {
		denied := fmt.Sprintf("%s denied the %s these actions: %s", cli.Command, roleNoun(router.Role(*role)), strings.Join(worker.result.Denied, ", "))
		if router.Role(*role) == router.Review {
			worker.result.Failed, worker.result.Error = true, prependError(denied, worker.result.Error)
		} else {
			fmt.Fprintf(os.Stderr, "route: warning: %s\n", denied)
		}
	}
	if changed != "" {
		worker.result.Failed, worker.result.Error = true, prependError(changed, worker.result.Error)
	}

	status := router.RunOK
	switch {
	case worker.forbidden != "":
		status = router.RunForbiddenPlugin
	case worker.exitCode != 0 || worker.result.Failed:
		status = router.RunFailed
		errorText := worker.result.Error + "\n" + worker.stderr
		switch {
		case regexp.MustCompile(cli.AuthError).MatchString(errorText):
			status = router.RunAuthFailed
		case worker.result.UsageLimit || regexp.MustCompile(cli.UsageLimit).MatchString(errorText):
			status = router.RunUsageLimit
		}
	}
	if changed != "" {
		status = router.RunFailed
	}
	// The CLI's own output may look like success (an empty reply, an agy run
	// with denied actions, a reviewer that wrote a file), so the run file ends with why route failed it.
	failure := firstLine(worker.result.Error, worker.stderr)
	if status == router.RunFailed {
		fmt.Fprintf(runFile, "\nroute: run failed: %s\n", failure)
	}
	record := router.RunRecord{
		Decision:  *id,
		Role:      router.Role(*role),
		Model:     model,
		Effort:    decision.Effort,
		Dir:       worktree,
		StartedAt: start,
		EndedAt:   time.Now().UTC(),
		Status:    status,
		ExitCode:  worker.exitCode,
		SessionID: worker.result.SessionID,
		RunFile:   runFile.Name(),
		Denied:    worker.result.Denied,
	}
	if err := router.AppendRun(logPath, record); err != nil {
		return fmt.Errorf("appending the run to the decision log: %w", err)
	}

	if strings.TrimSpace(worker.result.Final) != "" {
		fmt.Fprintln(stdout, worker.result.Final)
	}
	switch status {
	case router.RunForbiddenPlugin:
		return exitError{ExitForbiddenPlugin, fmt.Errorf("%s loaded the %s plugin, which workers must not have; stopped it. Full output: %s", model, worker.forbidden, runFile.Name())}
	case router.RunAuthFailed:
		return exitError{ExitAuthFailed, fmt.Errorf("%s: %s is not signed in; sign it in, then run again. Full output: %s", model, cli.Command, runFile.Name())}
	case router.RunUsageLimit:
		return exitError{ExitUsageLimit, fmt.Errorf("%s is at its account's usage limit; re-route to the Claude model for this change kind. Full output: %s", model, runFile.Name())}
	case router.RunFailed:
		return fmt.Errorf("%s %s failed (exit %d): %s. Full output: %s", model, *role, worker.exitCode, failure, runFile.Name())
	}
	return nil
}

// pick returns the model the decision allows for this role, with the lead's
// overrides folded in: the current builder, or one of the current reviewers.
func pick(decision router.Record, role router.Role, reviewer string) (string, error) {
	if role == router.Build {
		if reviewer != "" {
			return "", errors.New("--reviewer goes with --role review")
		}
		return decision.CurrentBuilder(), nil
	}
	reviewers := decision.CurrentReviewers()
	if !slices.Contains(reviewers, reviewer) {
		// The last override that named it says what became of it.
		removed := ""
		if decision.Override != nil {
			for _, change := range decision.Override.Changes {
				for _, swap := range change.Reviewers {
					if swap.Old == reviewer && swap.New == nil {
						removed = " (an override dropped it)"
					} else if swap.Old == reviewer {
						removed = " (an override replaced it)"
					}
				}
			}
		}
		return "", fmt.Errorf("decision %s has no reviewer %q%s; its reviewers are %v", decision.ID, reviewer, removed, reviewers)
	}
	return reviewer, nil
}

type workerRun struct {
	result    router.WorkerResult
	exitCode  int
	stderr    string
	forbidden string // the forbidden plugin the session loaded, if any
}

// startWorker runs the CLI to the end, with its stdout and stderr copied to
// the run file. A Claude session that loads a forbidden plugin is stopped as
// soon as its init event shows it, before the model does any work.
func startWorker(ctx context.Context, cli router.CLI, family router.Family, dir string, argv []string, runFile io.Writer) (workerRun, error) {
	shared := &lockedWriter{w: runFile}

	cmd := exec.CommandContext(ctx, cli.Command, argv...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	for key, value := range cli.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(shared, &stderr)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return workerRun{}, err
	}
	if err := cmd.Start(); err != nil {
		return workerRun{}, fmt.Errorf("starting %s: %w", cli.Command, err)
	}

	var run workerRun
	var stdout bytes.Buffer
	reader := bufio.NewReader(pipe)
	for {
		line, readErr := reader.ReadBytes('\n')
		shared.Write(line)
		stdout.Write(line)
		if plugins, ok := router.ClaudePlugins(line); ok && family == router.Claude && run.forbidden == "" {
			for _, plugin := range cli.ForbidPlugins {
				if slices.Contains(plugins, plugin) {
					run.forbidden = plugin
					cmd.Process.Kill()
					break
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	run.exitCode = cmd.ProcessState.ExitCode()
	if waitErr != nil && run.exitCode == 0 {
		return workerRun{}, waitErr
	}
	run.result = router.ParseOutput(family, stdout.Bytes())
	run.stderr = stderr.String()
	return run, nil
}

// createRunFile creates base.log, or base-2.log and on when two runs start in
// the same second.
func createRunFile(base string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
		return nil, err
	}
	for n := 1; ; n++ {
		path := base + ".log"
		if n > 1 {
			path = fmt.Sprintf("%s-%d.log", base, n)
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if !errors.Is(err, os.ErrExist) {
			return file, err
		}
	}
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (inst *lockedWriter) Write(p []byte) (int, error) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.w.Write(p)
}

func roleNoun(role router.Role) string {
	if role == router.Build {
		return "builder"
	}
	return "reviewer"
}

// prependError puts reason before the error text, on the same line.
func prependError(reason, text string) string {
	if strings.TrimSpace(text) == "" {
		return reason
	}
	return reason + "; " + text
}

// worktreeState is what a worktree looks like to git: its HEAD, and each
// path `git status` lists with its status and a hash of its content.
type worktreeState struct {
	head  string
	files map[string]string
}

// snapshotWorktree records the worktree's HEAD and every changed or
// untracked file, as `git status --porcelain=v1 -uall` lists them, with the
// hash of each one's content.
func snapshotWorktree(ctx context.Context, dir string) (worktreeState, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		// git status would otherwise refresh the index, a write of its own.
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
	// A repo with no commits has no HEAD; that is a state like any other.
	head, _ := git("rev-parse", "--verify", "--quiet", "HEAD")
	status, err := git("status", "--porcelain=v1", "-uall", "-z", "--no-renames")
	if err != nil {
		return worktreeState{}, err
	}
	state := worktreeState{head: strings.TrimSpace(string(head)), files: map[string]string{}}
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(status), "\x00"), "\x00") {
		if len(entry) < 4 {
			continue
		}
		code, path := entry[:2], entry[3:]
		state.files[path] = code + " " + contentHash(filepath.Join(dir, path))
	}
	return state, nil
}

func contentHash(path string) string {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case err != nil:
		return "unreadable"
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// diff says how the worktree changed between inst and after, or "" when it
// did not.
func (inst worktreeState) diff(after worktreeState) string {
	var changes []string
	if inst.head != after.head {
		changes = append(changes, fmt.Sprintf("HEAD moved from %s to %s", orNone(inst.head), orNone(after.head)))
	}
	var paths []string
	for path, was := range inst.files {
		if after.files[path] != was {
			paths = append(paths, path)
		}
	}
	for path := range after.files {
		if _, ok := inst.files[path]; !ok {
			paths = append(paths, path)
		}
	}
	if len(paths) > 0 {
		slices.Sort(paths)
		changes = append(changes, "files changed: "+strings.Join(paths, ", "))
	}
	if len(changes) == 0 {
		return ""
	}
	return "the reviewer changed the worktree, which reviewers must leave as it was: " + strings.Join(changes, "; ")
}

func orNone(head string) string {
	if head == "" {
		return "no commit"
	}
	return head
}

func firstLine(texts ...string) string {
	for _, text := range texts {
		if line, _, _ := strings.Cut(strings.TrimSpace(text), "\n"); line != "" {
			return line
		}
	}
	return "no error text"
}
