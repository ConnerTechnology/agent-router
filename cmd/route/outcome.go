package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	agentrouter "github.com/ConnerTechnology/agent-router"
	"github.com/ConnerTechnology/agent-router/internal/router"
)

// recordOutcome appends how a merged part turned out to the decision log and
// prints the decision with every outcome so far folded in.
func recordOutcome(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("outcome", flag.ContinueOnError)
	project := flags.String("project", "", "the project's repo directory")
	id := flags.String("id", "", "the decision id from route decide")
	routing := flags.String("routing", "", "a routing file to use instead of the built-in global one")
	var outcome router.OutcomeRecord
	flags.Func("checks-passed", "true or false: whether the project's checks passed on the builder's first diff", boolFlag(&outcome.ChecksPassed))
	flags.Func("fix-rounds", "the number of fix rounds before the lead accepted the part", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("not a number of fix rounds: %q", value)
		}
		outcome.FixRounds = &n
		return nil
	})
	flags.Func("redone-by", "the model that redid the part", func(value string) error {
		outcome.RedoneBy = &value
		return nil
	})
	flags.Func("rework-after-merge", "true or false: whether the part needed rework after it merged", boolFlag(&outcome.ReworkAfterMerge))
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *project == "" || *id == "" || flags.NArg() > 0 {
		return errors.New(usage)
	}
	if outcome.ChecksPassed == nil && outcome.FixRounds == nil && outcome.RedoneBy == nil && outcome.ReworkAfterMerge == nil {
		return errors.New("route outcome needs at least one of --checks-passed, --fix-rounds, --redone-by, --rework-after-merge\n" + usage)
	}
	outcome.Decision = *id

	if outcome.RedoneBy != nil {
		global := agentrouter.GlobalRouting
		if *routing != "" {
			var err error
			if global, err = os.ReadFile(*routing); err != nil {
				return err
			}
		}
		cfg, err := router.LoadConfig(global, *project)
		if err != nil {
			return err
		}
		if _, ok := cfg.Models[*outcome.RedoneBy]; !ok {
			return fmt.Errorf("--redone-by %q is not a model in the routing file", *outcome.RedoneBy)
		}
	}

	name, err := projectName(*project)
	if err != nil {
		return err
	}
	logPath, err := router.LogPath(name)
	if err != nil {
		return err
	}
	decision, err := router.AppendOutcome(logPath, name, outcome, time.Now().UTC())
	if err != nil {
		return err
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	return out.Encode(decision)
}

// boolFlag takes exactly true or false, so a typo is not read as either.
func boolFlag(target **bool) func(string) error {
	return func(value string) error {
		switch value {
		case "true", "false":
			b := value == "true"
			*target = &b
			return nil
		}
		return fmt.Errorf("want true or false, not %q", value)
	}
}
