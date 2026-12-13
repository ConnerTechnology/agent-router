package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// Answer is Jev's reading of one part, parsed into routing terms.
type Answer struct {
	Kind              Kind             `json:"kind"`
	KindProbabilities map[Kind]float64 `json:"kind_probabilities"`
	KindConfidence    float64          `json:"kind_confidence"`
	// Risk is the most likely level, before the confidence rule applies.
	Risk              Risk             `json:"risk"`
	RiskProbabilities map[Risk]float64 `json:"risk_probabilities"`
	RiskConfidence    float64          `json:"risk_confidence"`
}

type jevRequest struct {
	Model     string                 `json:"model"`
	State     string                 `json:"state"`
	Questions map[string]jevQuestion `json:"questions"`
}

type jevQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	// A map of option to text for a choice, a list of level texts for a score.
	Criteria any `json:"criteria"`
}

type jevResponse struct {
	Model   string `json:"model"`
	Answers struct {
		Kind struct {
			Choice        Kind             `json:"choice"`
			Confidence    float64          `json:"confidence"`
			Probabilities map[Kind]float64 `json:"probabilities"`
		} `json:"kind"`
		Risk struct {
			Confidence float64 `json:"confidence"`
			// Keyed by level index: "0" is the first level sent.
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"risk"`
	} `json:"answers"`
}

type JevClient struct {
	Key  string
	HTTP *http.Client
}

// Ask sends only the part description to Jev, with the change-kind and risk
// questions from cfg, and returns the answer and the model version that gave it.
func (inst *JevClient) Ask(ctx context.Context, cfg Config, description string) (Answer, string, error) {
	kindCriteria := map[Kind]string{}
	for kind, rule := range cfg.Kinds {
		kindCriteria[kind] = rule.Criteria
	}
	var riskCriteria []string
	for _, risk := range RiskLevels {
		riskCriteria = append(riskCriteria, cfg.Risk[risk].Criteria)
	}
	body, err := json.Marshal(jevRequest{
		Model: cfg.Jev.Model,
		State: description,
		Questions: map[string]jevQuestion{
			"kind": {Type: "choice", Instructions: cfg.Jev.KindQuestion, Criteria: kindCriteria},
			"risk": {Type: "score", Instructions: cfg.Jev.RiskQuestion, Criteria: riskCriteria},
		},
	})
	if err != nil {
		return Answer{}, "", err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Jev.TimeoutSeconds)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Jev.URL, bytes.NewReader(body))
	if err != nil {
		return Answer{}, "", err
	}
	req.Header.Set("Authorization", "Bearer "+inst.Key)
	req.Header.Set("Content-Type", "application/json")

	resp, err := inst.HTTP.Do(req)
	if err != nil {
		return Answer{}, "", fmt.Errorf("jev: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Answer{}, "", fmt.Errorf("jev: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return Answer{}, "", fmt.Errorf("jev: HTTP %d: %.200s", resp.StatusCode, raw)
	}

	var parsed jevResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Answer{}, "", fmt.Errorf("jev: unreadable response: %w", err)
	}
	answer, err := parsed.answer()
	return answer, parsed.Model, err
}

func (inst jevResponse) answer() (Answer, error) {
	kind := inst.Answers.Kind
	if !slices.Contains(Kinds, kind.Choice) {
		return Answer{}, fmt.Errorf("jev: unknown change kind %q", kind.Choice)
	}

	riskProbabilities := map[Risk]float64{}
	var risk Risk
	for i, level := range RiskLevels {
		p, ok := inst.Answers.Risk.Probabilities[strconv.Itoa(i)]
		if !ok {
			return Answer{}, fmt.Errorf("jev: risk answer has no probability for %s", level)
		}
		riskProbabilities[level] = p
		// >= so a tie goes to the higher risk.
		if risk == "" || p >= riskProbabilities[risk] {
			risk = level
		}
	}

	return Answer{
		Kind:              kind.Choice,
		KindProbabilities: kind.Probabilities,
		KindConfidence:    kind.Confidence,
		Risk:              risk,
		RiskProbabilities: riskProbabilities,
		RiskConfidence:    inst.Answers.Risk.Confidence,
	}, nil
}
