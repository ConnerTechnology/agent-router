package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/ConnerTechnology/agent-router/internal/router"
)

// label is one row of the answer key: a part description with the change
// kind and risk a person gave it.
type label struct {
	ID          int         `json:"id"`
	Source      string      `json:"source"`
	Description string      `json:"description"`
	Kind        string      `json:"kind"`
	Risk        router.Risk `json:"risk"`
	Reason      string      `json:"reason"`
}

// noKind labels a part that no change kind fits. eval also reports it when the
// routing falls back instead of using a kind.
const noKind = "none"

// heldOut is the fixed split: rows whose id is divisible by 3 are never tuned on.
func heldOut(id int) bool { return id%3 == 0 }

type evalResult struct {
	run      int
	row      label
	answer   *router.Answer
	err      error
	decision router.Decision
}

func (inst evalResult) kind() string {
	if inst.decision.Kind == "" {
		return noKind
	}
	return string(inst.decision.Kind)
}

func (inst evalResult) kindOK() bool { return inst.kind() == inst.row.Kind }

func (inst evalResult) riskOK() bool { return inst.decision.Risk == inst.row.Risk }

// underCall is a risk lower than the label's: the costly mistake.
func (inst evalResult) underCall() bool {
	return slices.Index(router.RiskLevels, inst.decision.Risk) < slices.Index(router.RiskLevels, inst.row.Risk)
}

// eval asks Jev the production questions about each labeled part and compares
// the routing's change kind and risk with the labels. It never writes the
// decision log.
func eval(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	labelsPath := flags.String("labels", "", "the answer key, one JSON object per line")
	set := flags.String("set", "tune", "which rows: tune (id not divisible by 3), holdout (divisible by 3) or all")
	runs := flags.Int("runs", 1, "how many times to ask about each row")
	reverse := flags.Bool("reverse-kinds", false, "send the change-kind options in reverse order")
	shared := sharedFlags(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *labelsPath == "" || *runs < 1 {
		return errors.New(usage)
	}
	inSet := map[string]func(int) bool{
		"tune":    func(id int) bool { return !heldOut(id) },
		"holdout": heldOut,
		"all":     func(int) bool { return true },
	}[*set]
	if inSet == nil {
		return fmt.Errorf("--set must be tune, holdout or all, got %q", *set)
	}

	labels, err := readLabels(*labelsPath)
	if err != nil {
		return err
	}
	labels = slices.DeleteFunc(labels, func(l label) bool { return !inSet(l.ID) })
	cfg, jev, err := shared.load("")
	if err != nil {
		return err
	}
	order := slices.Clone(router.Kinds)
	if *reverse {
		slices.Reverse(order)
	}

	var results []evalResult
	for run := 1; run <= *runs; run++ {
		for _, row := range labels {
			r := evalResult{run: run, row: row}
			answer, _, err := jev.Ask(ctx, cfg, row.Description, order)
			if err != nil {
				r.err = err
			} else {
				r.answer = &answer
			}
			r.decision = router.Decide(cfg, r.answer)
			printResult(stdout, r)
			results = append(results, r)
		}
	}
	printSummary(stdout, *set, len(labels), *runs, order, results)
	return nil
}

func readLabels(path string) ([]label, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var labels []label
	seen := map[int]bool{}
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var l label
		decoder := json.NewDecoder(strings.NewReader(scanner.Text()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&l); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		switch {
		case l.ID <= 0 || seen[l.ID]:
			err = fmt.Errorf("id %d is missing or repeated", l.ID)
		case strings.TrimSpace(l.Description) == "":
			err = errors.New("empty description")
		case l.Kind != noKind && !slices.Contains(router.Kinds, router.Kind(l.Kind)):
			err = fmt.Errorf("unknown kind %q", l.Kind)
		case !slices.Contains(router.RiskLevels, l.Risk):
			err = fmt.Errorf("unknown risk %q", l.Risk)
		}
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		seen[l.ID] = true
		labels = append(labels, l)
	}
	return labels, scanner.Err()
}

func mark(ok bool) string {
	if ok {
		return "ok"
	}
	return "WRONG"
}

func printResult(w io.Writer, r evalResult) {
	got := r.kind()
	if r.decision.Fallback != nil {
		got += " (" + string(*r.decision.Fallback) + ")"
	}
	fmt.Fprintf(w, "#%d run %d  kind: want %s, got %s %s  risk: want %s, got %s %s\n",
		r.row.ID, r.run, r.row.Kind, got, mark(r.kindOK()), r.row.Risk, r.decision.Risk, mark(r.riskOK()))
	if r.err != nil {
		fmt.Fprintf(w, "    jev error: %v\n", r.err)
		return
	}
	fmt.Fprintf(w, "    %s\n    %s\n", kindLine(*r.answer), riskLine(*r.answer))
}

func kindLine(a router.Answer) string {
	var parts []string
	for _, kind := range router.Kinds {
		parts = append(parts, fmt.Sprintf("%s %.2f", kind, a.KindProbabilities[kind]))
	}
	return fmt.Sprintf("kind p: %s | fits %.2f", strings.Join(parts, "  "), a.Fits)
}

func riskLine(a router.Answer) string {
	var parts []string
	for _, hazard := range router.Hazards {
		parts = append(parts, fmt.Sprintf("%s %.2f", hazard, a.Hazards[hazard]))
	}
	return fmt.Sprintf("hazards: %s | existing_behavior %.2f", strings.Join(parts, "  "), a.ExistingBehavior)
}

func printSummary(w io.Writer, set string, rows, runs int, order []router.Kind, results []evalResult) {
	count := func(keep func(evalResult) bool) int {
		n := 0
		for _, r := range results {
			if keep(r) {
				n++
			}
		}
		return n
	}
	percent := func(n int) string {
		return fmt.Sprintf("%d/%d (%.0f%%)", n, len(results), 100*float64(n)/float64(max(len(results), 1)))
	}

	fmt.Fprintf(w, "\nset %s: %d rows x %d runs, kind options in order %v\n", set, rows, runs, order)
	fmt.Fprintf(w, "kind accuracy: %s\n", percent(count(evalResult.kindOK)))
	fmt.Fprintf(w, "risk accuracy: %s\n", percent(count(evalResult.riskOK)))

	fmt.Fprintf(w, "risk under-calls (label higher than routing): %d\n", count(evalResult.underCall))
	for _, r := range results {
		if r.underCall() {
			fmt.Fprintf(w, "  #%d run %d: want %s, got %s", r.row.ID, r.run, r.row.Risk, r.decision.Risk)
			if r.answer != nil {
				fmt.Fprintf(w, " | %s", riskLine(*r.answer))
			}
			fmt.Fprintln(w)
		}
	}
	var over []string
	for _, r := range results {
		if !r.riskOK() && !r.underCall() {
			over = append(over, fmt.Sprintf("#%d", r.row.ID))
		}
	}
	fmt.Fprintf(w, "risk over-calls (label lower than routing): %d %s\n", len(over), strings.Join(over, " "))

	var fallbacks []string
	for _, reason := range []router.Reason{router.NoKindFits, router.KindUnsure, router.JevError} {
		n := count(func(r evalResult) bool { return r.decision.Fallback != nil && *r.decision.Fallback == reason })
		fallbacks = append(fallbacks, fmt.Sprintf("%s %d", reason, n))
	}
	fmt.Fprintf(w, "fallbacks: %s\n", strings.Join(fallbacks, ", "))

	if runs > 1 {
		first := map[int]evalResult{}
		var changed []string
		for _, r := range results {
			f, ok := first[r.row.ID]
			if !ok {
				first[r.row.ID] = r
				continue
			}
			if (f.kind() != r.kind() || f.decision.Risk != r.decision.Risk) && !slices.Contains(changed, fmt.Sprintf("#%d", r.row.ID)) {
				changed = append(changed, fmt.Sprintf("#%d", r.row.ID))
			}
		}
		fmt.Fprintf(w, "rows whose kind or risk changed between runs: %d %s\n", len(changed), strings.Join(changed, " "))
	}
}
