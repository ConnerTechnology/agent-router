package router

import "slices"

// Reason says why the router departed from the table: the builder from the
// change-kind table, or the risk Jev answered.
type Reason string

const (
	LowConfidence Reason = "low_confidence"
	// JevError is not in the spec: Jev failed or timed out, so the part gets
	// the fallback builder and counts as high risk.
	JevError Reason = "jev_error"
)

type Decision struct {
	Builder   string
	Effort    string
	Reviewers []string
	// Risk is the level the routing used, after the confidence rule.
	Risk         Risk
	Fallback     *Reason
	RiskFallback *Reason
}

// Decide applies the routing file to Jev's answer. A nil answer means Jev
// failed.
func Decide(cfg Config, answer *Answer) Decision {
	var d Decision
	switch {
	case answer == nil:
		d.Builder, d.Fallback = cfg.Fallback.Builder, new(JevError)
	case answer.KindConfidence < cfg.ConfidenceThreshold:
		d.Builder, d.Fallback = cfg.Fallback.Builder, new(LowConfidence)
	default:
		d.Builder = cfg.Kinds[answer.Kind].Builder
	}
	switch {
	case answer == nil:
		d.Risk, d.RiskFallback = High, new(JevError)
	case answer.RiskConfidence < cfg.ConfidenceThreshold:
		d.Risk, d.RiskFallback = High, new(LowConfidence)
	default:
		d.Risk = answer.Risk
	}

	rule := cfg.Risk[d.Risk]
	d.Effort = rule.Effort
	if d.Fallback != nil {
		d.Effort = cfg.Fallback.Effort
	}
	d.Reviewers = cfg.reviewersFor(d.Builder, rule.Reviewers)
	return d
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
