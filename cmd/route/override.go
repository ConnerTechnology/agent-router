package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	agentrouter "github.com/ConnerTechnology/agent-router"
	"github.com/ConnerTechnology/agent-router/internal/router"
)

// recordOverride appends the lead's replacement of a decision's builder or of
// one of its reviewers to the decision log, with the reason, and prints the
// decision with every override so far folded in.
func recordOverride(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("override", flag.ContinueOnError)
	project := flags.String("project", "", "the project's repo directory")
	id := flags.String("id", "", "the decision id from route decide")
	routing := flags.String("routing", "", "a routing file to use instead of the built-in global one")
	builder := flags.String("builder", "", "the model that builds the part instead")
	reason := flags.String("reason", "", "why the lead overrides the route")
	var swap *router.ReviewerSwap
	flags.Func("reviewer", "<old>=<new>: the reviewer to replace and the model that reviews instead", func(value string) error {
		old, new, ok := strings.Cut(value, "=")
		old, new = strings.TrimSpace(old), strings.TrimSpace(new)
		if !ok || old == "" || new == "" {
			return fmt.Errorf("want <old model>=<new model>, not %q", value)
		}
		swap = &router.ReviewerSwap{Old: old, New: new}
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *project == "" || *id == "" || flags.NArg() > 0 {
		return errors.New(usage)
	}
	if (*builder == "") == (swap == nil) {
		return errors.New("route override needs exactly one of --builder or --reviewer\n" + usage)
	}
	if strings.TrimSpace(*reason) == "" {
		return errors.New("route override needs a --reason\n" + usage)
	}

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
	name, err := projectName(*project)
	if err != nil {
		return err
	}
	logPath, err := router.LogPath(name)
	if err != nil {
		return err
	}
	override := router.OverrideRecord{Decision: *id, Builder: *builder, Reviewer: swap, Reason: *reason}
	decision, err := router.AppendOverride(logPath, name, cfg, override, time.Now().UTC())
	if err != nil {
		return err
	}
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	return out.Encode(decision)
}
