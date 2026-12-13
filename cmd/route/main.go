// Command route routes each part of a feature to a builder model and reviewers.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	agentrouter "github.com/ConnerTechnology/agent-router"
	"github.com/ConnerTechnology/agent-router/internal/router"
)

const usage = `usage:
  route decide --project <repo dir> --part "<short description>" [--feature-issue N] [--part-issue N]
  route eval --labels <labels.jsonl> [--set tune|holdout|all] [--runs N] [--reverse-kinds]
  route run --id <decision id> --role build|review [--reviewer <model>] --dir <worktree> --prompt-file <file>
  route outcome --project <repo dir> --id <decision id> [--checks-passed true|false] [--fix-rounds N] [--redone-by <model>] [--rework-after-merge true|false]
  route override --project <repo dir> --id <decision id> [--builder <model>] [--reviewer <old>=<new>|<old>=none ...] --reason "<why>"
  route push --project <repo dir>`

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "route:", err)
		var exit exitError
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "decide":
		return decide(ctx, args[1:], stdout)
	case "eval":
		return eval(ctx, args[1:], stdout)
	case "run":
		return runWorker(ctx, args[1:], stdout)
	case "outcome":
		return recordOutcome(args[1:], stdout)
	case "override":
		return recordOverride(args[1:], stdout)
	case "push":
		return pushLog(args[1:], stdout)
	}
	return errors.New(usage)
}

func decide(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("decide", flag.ContinueOnError)
	project := flags.String("project", "", "the project's repo directory")
	part := flags.String("part", "", "the part's short description, the only text Jev sees")
	var featureIssue, partIssue *int
	flags.Func("feature-issue", "the feature's parent issue number", issueFlag(&featureIssue))
	flags.Func("part-issue", "the part's sub-issue number", issueFlag(&partIssue))
	shared := sharedFlags(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *project == "" || strings.TrimSpace(*part) == "" {
		return errors.New(usage)
	}

	cfg, jev, err := shared.load(*project)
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

	start := time.Now()
	answer, version, jevErr := jev.Ask(ctx, cfg, *part, router.Kinds)
	jevRecord := router.JevRecord{Model: version, LatencyMS: time.Since(start).Milliseconds()}
	var decision router.Decision
	if jevErr != nil {
		jevRecord.Model = cfg.Jev.Model
		jevRecord.Error = jevErr.Error()
		decision = router.Decide(cfg, nil)
	} else {
		jevRecord.Answer = &answer
		decision = router.Decide(cfg, &answer)
	}

	record := router.Record{
		Project:        name,
		FeatureIssue:   featureIssue,
		PartIssue:      partIssue,
		Description:    *part,
		Jev:            jevRecord,
		RoutingFile:    cfg.Source,
		Builder:        decision.Builder,
		Effort:         decision.Effort,
		Risk:           decision.Risk,
		RiskFallback:   decision.RiskFallback,
		Reviewers:      decision.Reviewers,
		Fallback:       decision.Fallback,
		EntireSessions: []string{},
	}
	if err := router.AppendRecord(logPath, &record, time.Now()); err != nil {
		return fmt.Errorf("appending to the decision log: %w", err)
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	return out.Encode(record)
}

// shared are the flags decide and eval both take: where the routing file and
// the Jev key come from.
type shared struct {
	routing *string
	keyFile *string
}

func sharedFlags(flags *flag.FlagSet) shared {
	return shared{
		routing: flags.String("routing", "", "a routing file to use instead of the built-in global one"),
		keyFile: flags.String("jev-key-file", envOr("JEV_API_KEY_FILE", "/run/secrets/jev_api_key"), "file holding the Jev API key"),
	}
}

// load reads the routing file, with the project's override when projectDir is
// set, and the Jev key.
func (inst shared) load(projectDir string) (router.Config, *router.JevClient, error) {
	global := agentrouter.GlobalRouting
	if *inst.routing != "" {
		var err error
		if global, err = os.ReadFile(*inst.routing); err != nil {
			return router.Config{}, nil, err
		}
	}
	cfg, err := router.LoadConfig(global, projectDir)
	if err != nil {
		return router.Config{}, nil, err
	}
	key, err := os.ReadFile(*inst.keyFile)
	if err != nil {
		return router.Config{}, nil, fmt.Errorf("reading the Jev key: %w", err)
	}
	return cfg, &router.JevClient{Key: strings.TrimSpace(string(key)), HTTP: http.DefaultClient}, nil
}

func issueFlag(target **int) func(string) error {
	return func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("not an issue number: %q", value)
		}
		*target = &n
		return nil
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// projectName reads owner/repo from the project's origin remote, in either
// the ssh or the https form.
func projectName(dir string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", fmt.Errorf("%s: no origin remote to name the project by: %w", dir, err)
	}
	url := strings.TrimSuffix(strings.TrimSpace(string(out)), ".git")
	parts := strings.FieldsFunc(url, func(r rune) bool { return r == '/' || r == ':' })
	if len(parts) < 2 {
		return "", fmt.Errorf("%s: cannot read owner/repo from origin %q", dir, url)
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1], nil
}
