// Package policy loads declarative rules and applies the deterministic guard
// matrix shared by live judgment and replay.
package policy

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/Git-on-my-level/agent-condom/internal/config"
	"github.com/Git-on-my-level/agent-condom/packs"
)

type packDefinition struct {
	Classes           map[string]classDefinition  `toml:"class"`
	Prereqs           map[string]prereqDefinition `toml:"prereq"`
	BlockingWindowMin int                         `toml:"blocking_window_min"`
	Signals           struct {
		P0            string   `toml:"p0"`
		HoldDefault   string   `toml:"hold_default"`
		BlockingKinds []string `toml:"blocking_kinds"`
	} `toml:"signals"`
}

type classDefinition struct {
	Description string               `toml:"description"`
	Detect      []detectorDefinition `toml:"detect"`
	Requires    []string             `toml:"requires"`
	Enabled     *bool                `toml:"enabled"`
}

type detectorDefinition struct {
	config.Detector
	ExemptUnless []string `toml:"exempt_unless"`
	addedExempt  []string
}

type prereqDefinition struct {
	config.PrereqConfig
	WhenRegex    string `toml:"when_regex"`
	RejectRegex  string `toml:"reject_regex"`
	DefaultRegex string `toml:"default_regex"`
}

// Class describes an enabled class to a judge.
type Class struct {
	Name         string   `json:"name"`
	Description  string   `json:"description,omitempty"`
	Requirements []string `json:"requirements,omitempty"`
}

// MoneyThreshold describes an enabled money detector's limits in USD.
type MoneyThreshold struct {
	Class           string   `json:"class"`
	RecurringPerDay *float64 `json:"recurring_per_day,omitempty"`
	OneTime         *float64 `json:"one_time,omitempty"`
}

type compiledClass struct {
	Class
	detectors []detector
	requires  []string
}

// Policy is the compiled, immutable policy for one project. A zero value has
// no reserved classes.
type Policy struct {
	classes       []compiledClass
	enabled       map[string]bool
	prereqs       map[string]prerequisite
	thresholds    []MoneyThreshold
	window        time.Duration
	p0, hold      *regexp.Regexp
	blockingKinds []string
}

// Classes returns the enabled classes and requirement messages in policy order.
func (p Policy) Classes() []Class {
	classes := make([]Class, 0, len(p.classes))
	for _, class := range p.classes {
		info := class.Class
		info.Requirements = slices.Clone(info.Requirements)
		classes = append(classes, info)
	}
	return classes
}

// Thresholds returns the effective limits for each enabled money detector.
func (p Policy) Thresholds() []MoneyThreshold {
	thresholds := make([]MoneyThreshold, 0, len(p.thresholds))
	for _, threshold := range p.thresholds {
		threshold.RecurringPerDay = cloneLimit(threshold.RecurringPerDay)
		threshold.OneTime = cloneLimit(threshold.OneTime)
		thresholds = append(thresholds, threshold)
	}
	return thresholds
}

func cloneLimit(value *float64) *float64 {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// Load compiles a project's policy from the embedded pack and its overrides.
func Load(project config.ProjectConfig) (Policy, error) {
	return load(project, nil, nil)
}

// LoadProject compiles the named project's policy with global class and
// prerequisite definitions applied between the built-in and project settings.
func LoadProject(cfg config.Config, name string) (Policy, error) {
	project, ok := cfg.Projects[name]
	if !ok && name != "default" {
		return Policy{}, fmt.Errorf("unknown project %q", name)
	}
	return load(project, cfg.Classes, cfg.Prereqs)
}

func load(project config.ProjectConfig, classes map[string]config.ClassConfig, prereqs map[string]config.PrereqConfig) (Policy, error) {
	def := packDefinition{
		Classes: make(map[string]classDefinition),
		Prereqs: make(map[string]prereqDefinition),
	}
	var order []string
	if project.Extends != "" {
		data, err := packs.Read(project.Extends)
		if err != nil {
			return Policy{}, err
		}
		meta, err := toml.Decode(string(data), &def)
		if err != nil {
			return Policy{}, fmt.Errorf("%s: %w", project.Extends, err)
		}
		if keys := meta.Undecoded(); len(keys) > 0 {
			return Policy{}, fmt.Errorf("%s: unknown TOML key %q", project.Extends, keys[0])
		}
		for _, key := range meta.Keys() {
			if len(key) == 2 && key[0] == "class" && !slices.Contains(order, key[1]) {
				order = append(order, key[1])
			}
		}
	}
	mergeDefinitions(&def, classes, prereqs, &order)
	mergeDefinitions(&def, project.Classes, project.Prereqs, &order)
	return compile(def, order, project)
}

func mergeDefinitions(def *packDefinition, classes map[string]config.ClassConfig, prereqs map[string]config.PrereqConfig, order *[]string) {
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		override := classes[name]
		class, exists := def.Classes[name]
		if !exists {
			*order = append(*order, name)
		}
		if override.Description != "" {
			class.Description = override.Description
		}
		if override.Requires != nil {
			class.Requires = slices.Clone(override.Requires)
		}
		if override.Enabled != nil {
			class.Enabled = override.Enabled
		}
		class.Detect = mergeDetectors(class.Detect, override.Detect)
		def.Classes[name] = class
	}

	for name, override := range prereqs {
		prereq := def.Prereqs[name]
		if override.Field != "" {
			prereq.Field = override.Field
		}
		if override.TextRegex != "" {
			prereq.TextRegex = override.TextRegex
		}
		if override.Message != "" {
			prereq.Message = override.Message
		}
		def.Prereqs[name] = prereq
	}
}

// Pair overrides with inherited detectors by type, field, kind and order.
// Each unpaired entry remains an independent detector.
func mergeDetectors(detectors []detectorDefinition, overrides []config.Detector) []detectorDefinition {
	paired := make([]bool, len(detectors))
	for _, rule := range overrides {
		index := -1
		for i, old := range detectors[:len(paired)] {
			if !paired[i] && old.Type == rule.Type && old.Field == rule.Field && old.Kind == rule.Kind {
				index = i
				break
			}
		}
		if index == -1 {
			detectors = append(detectors, detectorDefinition{Detector: rule})
			continue
		}
		paired[index] = true
		old := detectors[index]
		old.Any = slices.Concat(old.Any, rule.Any)
		old.addedExempt = slices.Concat(old.addedExempt, rule.Exempt)
		if rule.TextRegex != "" {
			old.TextRegex = rule.TextRegex
		}
		applyLimits(&old.Detector, rule.RecurringPerDay, rule.OneTime)
		detectors[index] = old
	}
	return detectors
}

func applyLimits(d *config.Detector, recurring, once *float64) {
	if recurring != nil {
		d.RecurringPerDay = recurring
	}
	if once != nil {
		d.OneTime = once
	}
}

func compile(def packDefinition, order []string, project config.ProjectConfig) (Policy, error) {
	p := Policy{
		enabled:       make(map[string]bool, len(order)),
		prereqs:       make(map[string]prerequisite, len(def.Prereqs)),
		blockingKinds: def.Signals.BlockingKinds,
	}
	minutes := project.BlockingWindowMin
	if minutes == 0 {
		minutes = def.BlockingWindowMin
	}
	if minutes == 0 {
		minutes = 120
	}
	if minutes < 0 || int64(minutes) > math.MaxInt64/int64(time.Minute) {
		return Policy{}, fmt.Errorf("invalid blocking_window_min: %d", minutes)
	}
	p.window = time.Duration(minutes) * time.Minute
	var err error
	if p.p0, err = optionalRegex(def.Signals.P0); err != nil {
		return Policy{}, fmt.Errorf("p0 signal: %w", err)
	}
	hold := def.Signals.HoldDefault
	if hold == "" {
		hold = `(?i)\b(?:hold|wait|defer|pause|do nothing|do not)\b`
	}
	if p.hold, err = optionalRegex(hold); err != nil {
		return Policy{}, fmt.Errorf("hold_default signal: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(def.Prereqs)) {
		prereq, err := compilePrerequisite(name, def.Prereqs[name])
		if err != nil {
			return Policy{}, fmt.Errorf("prereq.%s: %w", name, err)
		}
		p.prereqs[name] = prereq
	}
	for _, name := range order {
		class := def.Classes[name]
		if class.Enabled != nil && !*class.Enabled {
			continue
		}
		compiled := compiledClass{
			Class:    Class{Name: name, Description: class.Description},
			requires: class.Requires,
		}
		for _, required := range class.Requires {
			prereq, exists := p.prereqs[required]
			if !exists {
				return Policy{}, fmt.Errorf("class.%s: unknown prerequisite %q", name, required)
			}
			compiled.Requirements = append(compiled.Requirements, prereq.message)
		}
		for i, rule := range class.Detect {
			if rule.Type == "money_threshold" {
				applyLimits(&rule.Detector, project.Spend.RecurringPerDay, project.Spend.OneTime)
			}
			d, err := compileDetector(rule)
			if err != nil {
				return Policy{}, fmt.Errorf("class.%s.detect[%d]: %w", name, i, err)
			}
			compiled.detectors = append(compiled.detectors, d)
			if rule.Type == "money_threshold" {
				p.thresholds = append(p.thresholds, MoneyThreshold{name, d.recurring, d.once})
			}
		}
		p.classes = append(p.classes, compiled)
		p.enabled[name] = true
	}
	return p, nil
}
