package router

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// OverrideFile is the name of a project's override file at its repo root.
const OverrideFile = ".agent-router.toml"

// DescriptionPath is where the part's description sits in the state sent to
// Jev. Every question names it, in backticks.
const DescriptionPath = "`part.description`"

type Kind string

const (
	Additive     Kind = "additive"
	Refactor     Kind = "refactor"
	BehaviorOne  Kind = "behavior_one"
	BehaviorMany Kind = "behavior_many"
)

// Kinds is the order the change-kind options are sent to Jev in.
var Kinds = []Kind{Additive, Refactor, BehaviorOne, BehaviorMany}

type Risk string

const (
	Low    Risk = "low"
	Medium Risk = "medium"
	High   Risk = "high"
)

// RiskLevels is ordered lowest first.
var RiskLevels = []Risk{Low, Medium, High}

// Hazard is one way a mistake in a part could be costly. Each is its own Noul
// question, and a clear yes on any of them makes the part high risk.
type Hazard string

const (
	StoredData      Hazard = "stored_data"
	Security        Hazard = "security"
	SharedInterface Hazard = "shared_interface"
	HardToNotice    Hazard = "hard_to_notice"
	HardToUndo      Hazard = "hard_to_undo"
)

var Hazards = []Hazard{StoredData, Security, SharedInterface, HardToNotice, HardToUndo}

// Config is the routing file after a project's override is applied.
type Config struct {
	Version    string            `toml:"version"`
	ShadowRate int               `toml:"shadow_rate"`
	Thresholds Thresholds        `toml:"thresholds"`
	Jev        JevConfig         `toml:"jev"`
	Questions  Questions         `toml:"questions"`
	Fallback   FallbackRule      `toml:"fallback"`
	Models     map[string]Model  `toml:"models"`
	Reviewers  []string          `toml:"reviewers"`
	Kinds      map[Kind]KindRule `toml:"kinds"`
	Risk       map[Risk]RiskRule `toml:"risk"`
	CLIs       map[Family]CLI    `toml:"clis"`

	// Source names the files this config came from, as the decision log records it.
	Source string `toml:"-"`
}

type Thresholds struct {
	// Kind is the least probability of Jev's change kind that the routing acts on.
	Kind float64 `toml:"kind"`
	// A Noul at or above Yes reads yes, below No reads no, and between is unsettled.
	Yes float64 `toml:"yes"`
	No  float64 `toml:"no"`
}

type JevConfig struct {
	URL            string `toml:"url"`
	Model          string `toml:"model"`
	TimeoutSeconds int    `toml:"timeout_seconds"`
}

// Questions holds the wording of every question sent to Jev.
type Questions struct {
	// Kind is the Choice over the change kinds; its options are kinds.*.criteria.
	Kind ChoiceQuestion `toml:"kind"`
	// Fits asks whether any change kind fits the part at all.
	Fits             NoulQuestion            `toml:"fits"`
	Hazards          map[Hazard]NoulQuestion `toml:"hazards"`
	ExistingBehavior NoulQuestion            `toml:"existing_behavior"`
}

type ChoiceQuestion struct {
	Instructions string `toml:"instructions"`
}

type NoulQuestion struct {
	Instructions string `toml:"instructions"`
	True         string `toml:"true"`
	False        string `toml:"false"`
}

type FallbackRule struct {
	Builder string `toml:"builder"`
	Effort  string `toml:"effort"`
}

type Model struct {
	Family Family `toml:"family"`
}

// Family is a model family. Each has one CLI that `route run` starts, and code
// that reads that CLI's output.
type Family string

const (
	Claude Family = "claude"
	OpenAI Family = "openai"
	Google Family = "google"
)

var Families = []Family{Claude, OpenAI, Google}

// CLI is how `route run` starts a family's CLI. Build and Review are the
// arguments after Command, with placeholders (see Placeholders). An empty
// Build means the family only reviews.
type CLI struct {
	Command string            `toml:"command"`
	Env     map[string]string `toml:"env"`
	Build   []string          `toml:"build"`
	Review  []string          `toml:"review"`
	// UsageLimit matches the CLI's usage-limit error, AuthError its
	// not-signed-in error.
	UsageLimit string `toml:"usage_limit"`
	AuthError  string `toml:"auth_error"`
	// ForbidPlugins names plugins a worker session must not load. Only the
	// Claude CLI reports its plugins.
	ForbidPlugins []string `toml:"forbid_plugins"`
}

type KindRule struct {
	Criteria string `toml:"criteria"`
	Builder  string `toml:"builder"`
}

type RiskRule struct {
	Effort    string `toml:"effort"`
	Reviewers int    `toml:"reviewers"`
	// Builder, when set, replaces the change kind's builder at this risk level.
	Builder string `toml:"builder"`
}

// LoadConfig parses the global routing file and applies the project's
// override file if the project has one. The override changes only the keys it
// sets; a list it sets replaces the global list. It may not set clis or
// models. An empty projectDir means no project.
func LoadConfig(global []byte, projectDir string) (Config, error) {
	var merged map[string]any
	if _, err := toml.Decode(string(global), &merged); err != nil {
		return Config{}, fmt.Errorf("global routing file: %w", err)
	}

	version, _ := merged["version"].(string)
	source := "global@v" + version

	if projectDir != "" {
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
			// The override lives in the repo workers edit, so it may not change
			// what runs (clis) or what a model is (models): `route run` reads
			// only the global file, and every command must agree with it.
			for _, key := range []string{"clis", "models"} {
				if _, ok := over[key]; ok {
					return Config{}, fmt.Errorf("%s: %s can be set only in the global routing file", overridePath, key)
				}
			}
			mergeInto(merged, over)
			sum := sha256.Sum256(override)
			source += fmt.Sprintf("+project@%x", sum[:4])
		}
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

	t := inst.Thresholds
	if !(0 < t.No && t.No < t.Yes && t.Yes <= 1) {
		add("thresholds need 0 < no < yes <= 1, got no %v yes %v", t.No, t.Yes)
	}
	if t.Kind <= 0 || t.Kind > 1 {
		add("thresholds.kind must be in (0, 1], got %v", t.Kind)
	}
	if inst.Jev.URL == "" || inst.Jev.Model == "" {
		add("jev needs url and model")
	}
	if inst.Jev.TimeoutSeconds <= 0 {
		add("jev.timeout_seconds must be positive")
	}

	checkInstructions := func(where, text string) {
		if !strings.Contains(text, DescriptionPath) {
			add("%s.instructions must name %s", where, DescriptionPath)
		}
	}
	checkNoul := func(where string, q NoulQuestion) {
		checkInstructions(where, q.Instructions)
		if q.True == "" || q.False == "" {
			add("%s needs true and false criteria", where)
		}
	}
	checkInstructions("questions.kind", inst.Questions.Kind.Instructions)
	checkNoul("questions.fits", inst.Questions.Fits)
	checkNoul("questions.existing_behavior", inst.Questions.ExistingBehavior)
	for hazard := range inst.Questions.Hazards {
		if !slices.Contains(Hazards, hazard) {
			add("unknown hazard %q", hazard)
		}
	}
	for _, hazard := range Hazards {
		q, ok := inst.Questions.Hazards[hazard]
		if !ok {
			add("questions.hazards.%s is missing", hazard)
			continue
		}
		checkNoul("questions.hazards."+string(hazard), q)
	}

	for name, model := range inst.Models {
		if !slices.Contains(Families, model.Family) {
			add("model %q has unknown family %q", name, model.Family)
		}
	}
	for family, cli := range inst.CLIs {
		if !slices.Contains(Families, family) {
			add("clis.%s: unknown family", family)
			continue
		}
		if cli.Command == "" || len(cli.Review) == 0 {
			add("clis.%s needs command and review", family)
		}
		for role, args := range map[string][]string{"build": cli.Build, "review": cli.Review} {
			if len(args) > 0 && !slices.Contains(args, "{prompt}") {
				add("clis.%s.%s must pass {prompt}", family, role)
			}
		}
		for key, pattern := range map[string]string{"usage_limit": cli.UsageLimit, "auth_error": cli.AuthError} {
			if _, err := regexp.Compile(pattern); err != nil || pattern == "" {
				add("clis.%s.%s must be a regular expression", family, key)
			}
		}
		if len(cli.ForbidPlugins) > 0 && family != Claude {
			add("clis.%s.forbid_plugins: only the claude CLI reports its plugins", family)
		}
	}
	checkModel := func(where, name string) {
		if _, ok := inst.Models[name]; !ok {
			add("%s names unknown model %q", where, name)
		}
	}
	// Every model the routing can pick must have a CLI for its role.
	checkBuilder := func(where, name string) {
		checkModel(where, name)
		if model, ok := inst.Models[name]; ok && len(inst.CLIs[model.Family].Build) == 0 {
			add("%s: %s cannot build, clis.%s has no build", where, name, model.Family)
		}
	}
	checkBuilder("fallback.builder", inst.Fallback.Builder)
	if inst.Fallback.Effort == "" {
		add("fallback.effort is empty")
	}
	for _, name := range inst.Reviewers {
		checkModel("reviewers", name)
		if model, ok := inst.Models[name]; ok && len(inst.CLIs[model.Family].Review) == 0 {
			add("reviewers: %s cannot review, clis.%s has no review", name, model.Family)
		}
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
		checkBuilder("kinds."+string(kind)+".builder", rule.Builder)
	}
	for risk := range inst.Risk {
		if !slices.Contains(RiskLevels, risk) {
			add("unknown risk level %q", risk)
		}
	}
	for _, risk := range RiskLevels {
		rule, ok := inst.Risk[risk]
		if !ok || rule.Effort == "" {
			add("risk.%s needs effort and reviewers", risk)
		}
		if rule.Builder == "" {
			continue
		}
		if risk != High {
			add("risk.%s.builder: only risk.high may name a builder", risk)
		}
		checkBuilder("risk."+string(risk)+".builder", rule.Builder)
	}
	if len(problems) > 0 {
		return errors.New("routing file: " + strings.Join(problems, "; "))
	}

	// Every builder must be able to get the reviewers its risk level asks for.
	builders := []string{inst.Fallback.Builder}
	for _, rule := range inst.Kinds {
		builders = append(builders, rule.Builder)
	}
	if builder := inst.Risk[High].Builder; builder != "" {
		builders = append(builders, builder)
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
