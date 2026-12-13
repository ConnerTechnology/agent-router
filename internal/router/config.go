package router

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// OverrideFile is the name of a project's override file at its repo root.
const OverrideFile = ".agent-router.toml"

type Kind string

const (
	Additive     Kind = "additive"
	Refactor     Kind = "refactor"
	BehaviorOne  Kind = "behavior_one"
	BehaviorMany Kind = "behavior_many"
)

var Kinds = []Kind{Additive, Refactor, BehaviorOne, BehaviorMany}

type Risk string

const (
	Low    Risk = "low"
	Medium Risk = "medium"
	High   Risk = "high"
)

// RiskLevels is ordered lowest first, the order Jev's Score levels use.
var RiskLevels = []Risk{Low, Medium, High}

// Config is the routing file after a project's override is applied.
type Config struct {
	Version             string            `toml:"version"`
	ConfidenceThreshold float64           `toml:"confidence_threshold"`
	ShadowRate          int               `toml:"shadow_rate"`
	Jev                 JevConfig         `toml:"jev"`
	Fallback            FallbackRule      `toml:"fallback"`
	Models              map[string]Model  `toml:"models"`
	Reviewers           []string          `toml:"reviewers"`
	Kinds               map[Kind]KindRule `toml:"kinds"`
	Risk                map[Risk]RiskRule `toml:"risk"`

	// Source names the files this config came from, as the decision log records it.
	Source string `toml:"-"`
}

type JevConfig struct {
	URL            string `toml:"url"`
	Model          string `toml:"model"`
	TimeoutSeconds int    `toml:"timeout_seconds"`
	KindQuestion   string `toml:"kind_question"`
	RiskQuestion   string `toml:"risk_question"`
}

type FallbackRule struct {
	Builder string `toml:"builder"`
	Effort  string `toml:"effort"`
}

type Model struct {
	Family string `toml:"family"`
}

type KindRule struct {
	Criteria string `toml:"criteria"`
	Builder  string `toml:"builder"`
}

type RiskRule struct {
	Criteria  string `toml:"criteria"`
	Effort    string `toml:"effort"`
	Reviewers int    `toml:"reviewers"`
}

// LoadConfig parses the global routing file and applies the project's
// override file if the project has one. The override changes only the keys it
// sets; a list it sets replaces the global list.
func LoadConfig(global []byte, projectDir string) (Config, error) {
	var merged map[string]any
	if _, err := toml.Decode(string(global), &merged); err != nil {
		return Config{}, fmt.Errorf("global routing file: %w", err)
	}

	version, _ := merged["version"].(string)
	source := "global@v" + version

	overridePath := projectDir + "/" + OverrideFile
	override, err := os.ReadFile(overridePath)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return Config{}, err
	default:
		var over map[string]any
		if _, err := toml.Decode(string(override), &over); err != nil {
			return Config{}, fmt.Errorf("%s: %w", overridePath, err)
		}
		mergeInto(merged, over)
		sum := sha256.Sum256(override)
		source += fmt.Sprintf("+project@%x", sum[:4])
	}

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(merged); err != nil {
		return Config{}, err
	}
	var cfg Config
	meta, err := toml.Decode(buf.String(), &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("routing file: %w", err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		return Config{}, fmt.Errorf("routing file: unknown keys %v", undecoded)
	}
	cfg.Source = source
	return cfg, cfg.validate()
}

func mergeInto(dst, src map[string]any) {
	for key, value := range src {
		srcTable, srcIsTable := value.(map[string]any)
		dstTable, dstIsTable := dst[key].(map[string]any)
		if srcIsTable && dstIsTable {
			mergeInto(dstTable, srcTable)
			continue
		}
		dst[key] = value
	}
}

func (inst Config) validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if inst.ConfidenceThreshold <= 0 || inst.ConfidenceThreshold > 1 {
		add("confidence_threshold must be in (0, 1], got %v", inst.ConfidenceThreshold)
	}
	if inst.Jev.URL == "" || inst.Jev.Model == "" || inst.Jev.KindQuestion == "" || inst.Jev.RiskQuestion == "" {
		add("jev needs url, model, kind_question and risk_question")
	}
	if inst.Jev.TimeoutSeconds <= 0 {
		add("jev.timeout_seconds must be positive")
	}
	for name, model := range inst.Models {
		if model.Family == "" {
			add("model %q has no family", name)
		}
	}
	checkModel := func(where, name string) {
		if _, ok := inst.Models[name]; !ok {
			add("%s names unknown model %q", where, name)
		}
	}
	checkModel("fallback.builder", inst.Fallback.Builder)
	if inst.Fallback.Effort == "" {
		add("fallback.effort is empty")
	}
	for _, name := range inst.Reviewers {
		checkModel("reviewers", name)
	}
	for kind := range inst.Kinds {
		if !slices.Contains(Kinds, kind) {
			add("unknown change kind %q", kind)
		}
	}
	for _, kind := range Kinds {
		rule, ok := inst.Kinds[kind]
		if !ok || rule.Criteria == "" {
			add("kinds.%s needs criteria and builder", kind)
			continue
		}
		checkModel("kinds."+string(kind)+".builder", rule.Builder)
	}
	for risk := range inst.Risk {
		if !slices.Contains(RiskLevels, risk) {
			add("unknown risk level %q", risk)
		}
	}
	for _, risk := range RiskLevels {
		rule, ok := inst.Risk[risk]
		if !ok || rule.Criteria == "" || rule.Effort == "" {
			add("risk.%s needs criteria, effort and reviewers", risk)
		}
	}
	if len(problems) > 0 {
		return errors.New("routing file: " + strings.Join(problems, "; "))
	}

	// Every builder must be able to get the reviewers its risk level asks for.
	builders := []string{inst.Fallback.Builder}
	for _, rule := range inst.Kinds {
		builders = append(builders, rule.Builder)
	}
	for _, builder := range builders {
		for _, risk := range slices.Sorted(maps.Keys(inst.Risk)) {
			want := inst.Risk[risk].Reviewers
			if got := len(inst.reviewersFor(builder, want)); got != want {
				add("risk.%s wants %d reviewers for %s but the reviewers list gives %d", risk, want, builder, got)
			}
		}
	}
	if len(problems) > 0 {
		return errors.New("routing file: " + strings.Join(problems, "; "))
	}
	return nil
}
