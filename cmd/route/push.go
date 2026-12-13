package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ConnerTechnology/agent-router/internal/router"
)

// logBranch is the branch in the project's Entire checkpoint repo that holds
// its decision log. Entire deletes branches named entire/..., so it is not one.
const logBranch = "refs/heads/agent-router/log"

// logPush is what pushing the log must do, from comparing the remote branch's
// copy of the log with this machine's.
type logPush int

const (
	upToDate logPush = iota
	createBranch
	fastForward
	// diverged: the remote copy is not a prefix of the local log. Another
	// machine pushed, or the local log was rewritten. Nothing is pushed.
	diverged
)

// planPush compares the log on the remote branch, if the branch exists, with
// the local log. The log only grows, so the local log is a fast-forward of the
// remote's exactly when the remote's is a prefix of it.
func planPush(remote []byte, remoteExists bool, local []byte) logPush {
	switch {
	case !remoteExists:
		return createBranch
	case bytes.Equal(remote, local):
		return upToDate
	case bytes.HasPrefix(local, remote):
		return fastForward
	}
	return diverged
}

// pushLog pushes the project's decision log to its Entire checkpoint repo as
// the one file on the agent-router/log branch, fast-forward only.
func pushLog(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("push", flag.ContinueOnError)
	project := flags.String("project", "", "the project's repo directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *project == "" {
		return errors.New(usage)
	}
	url, err := checkpointRemote(*project)
	if err != nil {
		return err
	}
	name, err := projectName(*project)
	if err != nil {
		return err
	}
	logPath, err := router.LogPath(name)
	if err != nil {
		return err
	}
	local, err := router.ReadLog(logPath)
	if err != nil {
		return fmt.Errorf("reading the decision log: %w", err)
	}
	file := filepath.Base(logPath)

	// A bare repo under the state dir holds the fetched branch and the new
	// commit. Losing it costs one fetch: the plan comes from the remote.
	cache := filepath.Join(filepath.Dir(logPath), "push", strings.TrimSuffix(file, ".jsonl")+".git")
	if _, err := os.Stat(cache); errors.Is(err, os.ErrNotExist) {
		if _, err := git("", nil, "init", "-q", "--bare", cache); err != nil {
			return err
		}
	}

	var parent string
	var remote []byte
	tip, err := git(cache, nil, "ls-remote", url, logBranch)
	if err != nil {
		return err
	}
	if tip != "" {
		if _, err := git(cache, nil, "fetch", "-q", "--no-tags", url, logBranch); err != nil {
			return err
		}
		if parent, err = git(cache, nil, "rev-parse", "FETCH_HEAD"); err != nil {
			return err
		}
		if remote, err = gitBytes(cache, nil, "cat-file", "blob", parent+":"+file); err != nil {
			return fmt.Errorf("%s at %s does not hold %s: %w", logBranch, url, file, err)
		}
	}

	plan := planPush(remote, tip != "", local)
	switch plan {
	case upToDate:
		fmt.Fprintf(stdout, "%s at %s is up to date\n", logBranch, url)
		return nil
	case diverged:
		return fmt.Errorf("%s at %s has lines this machine's log does not (another machine pushed, or %s was rewritten). Nothing was pushed, and route never overwrites it. Compare the two with `git fetch %s %s && git show FETCH_HEAD:%s | diff - %s`, then keep one machine writing this project's log",
			logBranch, url, logPath, url, logBranch, file, logPath)
	}

	commit, err := logCommit(cache, file, local, parent)
	if err != nil {
		return err
	}
	if _, err := git(cache, nil, "push", "-q", url, commit+":"+logBranch); err != nil {
		return fmt.Errorf("pushing the log (never forced): %w", err)
	}
	fmt.Fprintf(stdout, "pushed %d new lines of %s to %s %s at %s\n",
		bytes.Count(local[len(remote):], []byte("\n")), file, url, logBranch, commit[:12])
	return nil
}

// logCommit writes a commit whose tree is the one log file, on top of parent
// when there is one.
func logCommit(cache, file string, log []byte, parent string) (string, error) {
	blob, err := git(cache, log, "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	tree, err := git(cache, []byte("100644 blob "+blob+"\t"+file+"\n"), "mktree")
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree, "-m", "log: " + file}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return git(cache, nil, args...)
}

// checkpointRemote reads the project's Entire checkpoint repo from
// .entire/settings.json and returns its https URL.
func checkpointRemote(projectDir string) (string, error) {
	path := filepath.Join(projectDir, ".entire", "settings.json")
	missing := fmt.Errorf("%s: no Entire checkpoint remote (strategy_options.checkpoint_remote in %s); set one with `entire enable --checkpoint-remote github:<owner>/<repo>`", projectDir, path)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", missing
	}
	if err != nil {
		return "", err
	}
	var settings struct {
		StrategyOptions struct {
			CheckpointRemote *struct {
				Provider string `json:"provider"`
				Repo     string `json:"repo"`
			} `json:"checkpoint_remote"`
		} `json:"strategy_options"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	remote := settings.StrategyOptions.CheckpointRemote
	if remote == nil || remote.Repo == "" {
		return "", missing
	}
	if remote.Provider != "github" {
		return "", fmt.Errorf("%s: checkpoint remote provider %q is not supported; only github is", path, remote.Provider)
	}
	return "https://github.com/" + remote.Repo + ".git", nil
}

// git runs git in dir with stdin and returns its trimmed stdout.
func git(dir string, stdin []byte, args ...string) (string, error) {
	out, err := gitBytes(dir, stdin, args...)
	return strings.TrimSpace(string(out)), err
}

// gitBytes runs git in dir with stdin, never prompting, and returns its
// stdout as is. Commits are made as "route push" so no git identity is needed.
func gitBytes(dir string, stdin []byte, args ...string) ([]byte, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=route push", "GIT_AUTHOR_EMAIL=route-push@agent-router.invalid",
		"GIT_COMMITTER_NAME=route push", "GIT_COMMITTER_EMAIL=route-push@agent-router.invalid")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
