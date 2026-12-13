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

// Answer is Jev's reading of one part.
type Answer struct {
	// Kind is Jev's top change kind, whether or not the routing acts on it.
	Kind              Kind             `json:"kind"`
	KindProbabilities map[Kind]float64 `json:"kind_probabilities"`
	// KindConfidence is logged for the retro; the routing never reads it.
	KindConfidence   float64            `json:"kind_confidence"`
	Fits             float64            `json:"fits"`
	Hazards          map[Hazard]float64 `json:"hazards"`
	ExistingBehavior float64            `json:"existing_behavior"`
}

// Question ids. Jev never sees them; the hazards use their own names.
const (
	kindID             = "kind"
	fitsID             = "fits"
	existingBehaviorID = "existing_behavior"
)

// Jev asks for a retry with 429 (rate limit) and 529 (overloaded). Other
// failures are errors at once.
const (
	maxAttempts  = 4
	firstBackoff = 250 * time.Millisecond
)

type jevRequest struct {
	Model     string                 `json:"model"`
	State     jevState               `json:"state"`
	Questions map[string]jevQuestion `json:"questions"`
}

type jevState struct {
	Part struct {
		Description string `json:"description"`
	} `json:"part"`
}

type jevQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria"`
}

type noulCriteria struct {
	True  string `json:"true"`
	False string `json:"false"`
}

// options are a Choice's options in the order given. A Go map would be sent
// sorted by name, and Jev can lean toward the first option.
type options []option

type option struct {
	name Kind
	text string
}

func (inst options) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, opt := range inst {
		if i > 0 {
			buf.WriteByte(',')
		}
		name, err := json.Marshal(opt.name)
		if err != nil {
			return nil, err
		}
		text, err := json.Marshal(opt.text)
		if err != nil {
			return nil, err
		}
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(text)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func noul(q NoulQuestion) jevQuestion {
	return jevQuestion{Type: "noul", Instructions: q.Instructions, Criteria: noulCriteria{True: q.True, False: q.False}}
}

// request builds the one request per part: the change-kind Choice with its
// options in kindOrder, and every Noul from the routing file.
func request(cfg Config, description string, kindOrder []Kind) jevRequest {
	var kinds options
	for _, kind := range kindOrder {
		kinds = append(kinds, option{kind, cfg.Kinds[kind].Criteria})
	}
	questions := map[string]jevQuestion{
		kindID:             {Type: "choice", Instructions: cfg.Questions.Kind.Instructions, Criteria: kinds},
		fitsID:             noul(cfg.Questions.Fits),
		existingBehaviorID: noul(cfg.Questions.ExistingBehavior),
	}
	for _, hazard := range Hazards {
		questions[string(hazard)] = noul(cfg.Questions.Hazards[hazard])
	}
	req := jevRequest{Model: cfg.Jev.Model, Questions: questions}
	req.State.Part.Description = description
	return req
}

type JevClient struct {
	Key  string
	HTTP *http.Client
}

// Ask sends only the part description to Jev, with the questions from cfg and
// the change-kind options in kindOrder, and returns the answer and the model
// version that gave it.
func (inst *JevClient) Ask(ctx context.Context, cfg Config, description string, kindOrder []Kind) (Answer, string, error) {
	body, err := json.Marshal(request(cfg, description, kindOrder))
	if err != nil {
		return Answer{}, "", err
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Jev.TimeoutSeconds)*time.Second)
	defer cancel()
	for attempt := 1; ; attempt++ {
		status, header, raw, err := inst.post(ctx, cfg.Jev.URL, body)
		if err != nil {
			return Answer{}, "", fmt.Errorf("jev: %w", err)
		}
		if status == http.StatusOK {
			var parsed jevResponse
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return Answer{}, "", fmt.Errorf("jev: unreadable response: %w", err)
			}
			answer, err := parsed.answer()
			return answer, parsed.Model, err
		}

		failure := fmt.Errorf("jev: HTTP %d on attempt %d: %.200s", status, attempt, raw)
		if (status != http.StatusTooManyRequests && status != 529) || attempt == maxAttempts {
			return Answer{}, "", failure
		}
		wait := retryAfter(header, firstBackoff<<(attempt-1))
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return Answer{}, "", fmt.Errorf("%w (no time left to retry)", failure)
		}
		select {
		case <-ctx.Done():
			return Answer{}, "", fmt.Errorf("%w (%w)", failure, ctx.Err())
		case <-time.After(wait):
		}
	}
}

func (inst *JevClient) post(ctx context.Context, url string, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+inst.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := inst.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, resp.Header, raw, err
}

// retryAfter reads the retry-after header, in seconds or as a date, and
// falls back to the backoff when there is none.
func retryAfter(header http.Header, backoff time.Duration) time.Duration {
	value := header.Get("Retry-After")
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds >= 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(time.Until(at), 0)
	}
	return backoff
}

type jevResponse struct {
	Model   string `json:"model"`
	Answers map[string]struct {
		Choice        Kind             `json:"choice"`
		Confidence    float64          `json:"confidence"`
		Probabilities map[Kind]float64 `json:"probabilities"`
		Noul          *float64         `json:"noul"`
	} `json:"answers"`
}

func (inst jevResponse) answer() (Answer, error) {
	kind, ok := inst.Answers[kindID]
	if !ok || !slices.Contains(Kinds, kind.Choice) {
		return Answer{}, fmt.Errorf("jev: no known change kind in the answer, got %q", kind.Choice)
	}
	for _, k := range Kinds {
		if _, ok := kind.Probabilities[k]; !ok {
			return Answer{}, fmt.Errorf("jev: change-kind answer has no probability for %s", k)
		}
	}
	nouls := map[string]float64{}
	for _, id := range append([]string{fitsID, existingBehaviorID}, hazardIDs()...) {
		a, ok := inst.Answers[id]
		if !ok || a.Noul == nil {
			return Answer{}, fmt.Errorf("jev: no answer to %s", id)
		}
		nouls[id] = *a.Noul
	}

	hazards := map[Hazard]float64{}
	for _, hazard := range Hazards {
		hazards[hazard] = nouls[string(hazard)]
	}
	return Answer{
		Kind:              kind.Choice,
		KindProbabilities: kind.Probabilities,
		KindConfidence:    kind.Confidence,
		Fits:              nouls[fitsID],
		Hazards:           hazards,
		ExistingBehavior:  nouls[existingBehaviorID],
	}, nil
}

func hazardIDs() []string {
	var ids []string
	for _, hazard := range Hazards {
		ids = append(ids, string(hazard))
	}
	return ids
}
