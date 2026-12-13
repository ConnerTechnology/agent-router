package router

import "slices"

// Reason says why the router departed from the table: the builder from the
// change-kind table, or the risk from Jev's answers.
type Reason string

const (
	// NoKindFits: Jev answered a clear no to whether any change kind fits.
	NoKindFits Reason = "no_kind_fits"
	// KindUnsure: whether a kind fits is unsettled, or the chosen kind's
	// probability is under thresholds.kind.
	KindUnsure Reason = "kind_unsure"
	// JevError: Jev failed or timed out, so the part gets the fallback builder
	// and counts as high risk.
	JevError Reason = "jev_error"
)

type Decision struct {
	// Kind is the change kind the builder came from, empty on a fallback.
	Kind      Kind
	Builder   string
	Effort    string
	Reviewers []string
	Risk      Risk
	Fallback  *Reason
	// RiskFallback is set when the risk did not come from Jev's answers.
	RiskFallback *Reason
}

// Decide applies the routing file to Jev's answer. A nil answer means Jev
// failed.
func Decide(cfg Config, answer *Answer) Decision {
	var d Decision
	if answer == nil {
		d.Builder, d.Fallback = cfg.Fallback.Builder, new(JevError)
		d.Risk, d.RiskFallback = High, new(JevError)
	} else {
		d.Risk = cfg.Thresholds.risk(*answer)
		if reason := cfg.Thresholds.kindFallback(*answer); reason != nil {
			d.Builder, d.Fallback = cfg.Fallback.Builder, reason
		} else {
			d.Kind, d.Builder = answer.Kind, cfg.Kinds[answer.Kind].Builder
		}
	}

	rule := cfg.Risk[d.Risk]
	d.Effort = rule.Effort
	if d.Fallback != nil {
		d.Effort = cfg.Fallback.Effort
	}
	d.Reviewers = cfg.reviewersFor(d.Builder, rule.Reviewers)
	return d
}

// kindFallback says why the routing cannot act on Jev's change kind, or nil
// when it can: a kind clearly fits and the chosen one is likely enough.
func (t Thresholds) kindFallback(a Answer) *Reason {
	switch {
	case a.Fits < t.No:
		return new(NoKindFits)
	case a.Fits < t.Yes || a.KindProbabilities[a.Kind] < t.Kind:
		return new(KindUnsure)
	}
	return nil
}

// risk is the truth table over the hazard answers. A clear yes on any hazard
// is high. An unsettled hazard, or a part that may change existing behavior,
// is medium. Clear noes on everything is low.
func (t Thresholds) risk(a Answer) Risk {
	unsettled := false
	for _, p := range a.Hazards {
		if p >= t.Yes {
			return High
		}
		unsettled = unsettled || p >= t.No
	}
	if unsettled || a.ExistingBehavior >= t.No {
		return Medium
	}
	return Low
}

// reviewersFor walks the reviewers list, strongest first, and takes up to n
// models whose family is neither the builder's nor one already taken.
func (inst Config) reviewersFor(builder string, n int) []string {
	taken := []string{inst.Models[builder].Family}
	reviewers := []string{}
	for _, name := range inst.Reviewers {
		if len(reviewers) == n {
			break
		}
		family := inst.Models[name].Family
		if slices.Contains(taken, family) {
			continue
		}
		taken = append(taken, family)
		reviewers = append(reviewers, name)
	}
	return reviewers
}
