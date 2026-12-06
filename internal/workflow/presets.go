package workflow

import (
	"fmt"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Preset is a named set of role assignments from [workflow.presets.<name>].
type Preset struct {
	Name  string `json:"name"`
	Roles Roles  `json:"roles"`
}

// PresetsFrom reads the presets of a workflow config section, sorted by
// name, and checks each has the code and review roles.
func PresetsFrom(cfg session.WorkflowSettings) ([]Preset, error) {
	names := make([]string, 0, len(cfg.Presets))
	for n := range cfg.Presets {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Preset, 0, len(names))
	for _, n := range names {
		p := cfg.Presets[n]
		r := Roles{Code: roleAssignment(p.Code), Review: roleAssignment(p.Review)}
		if p.Think != nil && p.Think.Tool != "" {
			as := roleAssignment(*p.Think)
			r.Think = &as
		}
		if r.Code.Tool == "" || r.Review.Tool == "" {
			return nil, fmt.Errorf("workflow preset %q needs code.tool and review.tool", n)
		}
		out = append(out, Preset{Name: n, Roles: r})
	}
	if cfg.DefaultPreset != "" {
		if _, ok := cfg.Presets[cfg.DefaultPreset]; !ok {
			return nil, fmt.Errorf("workflow default_preset %q is not defined", cfg.DefaultPreset)
		}
	}
	return out, nil
}

func roleAssignment(r session.WorkflowRole) Assignment {
	return Assignment{Tool: r.Tool, Account: r.Account, Model: r.Model, Effort: r.Effort}
}

// FindPreset returns the named preset.
func FindPreset(presets []Preset, name string) (Preset, bool) {
	for _, p := range presets {
		if p.Name == name {
			return p, true
		}
	}
	return Preset{}, false
}

// DefaultFixLimit is the fix limit of the config section, 2 when unset.
func DefaultFixLimit(cfg session.WorkflowSettings) int {
	if cfg.FixLimit != nil && *cfg.FixLimit >= 0 && *cfg.FixLimit <= 10 {
		return *cfg.FixLimit
	}
	return 2
}

// ParseAssignment reads tool[:account[:model[:effort]]].
func ParseAssignment(s string) (Assignment, error) {
	parts := strings.SplitN(s, ":", 4)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	a := Assignment{Tool: parts[0], Account: parts[1], Model: parts[2], Effort: parts[3]}
	if a.Tool == "" {
		return a, fmt.Errorf("role assignment %q has no tool", s)
	}
	return a, nil
}

// String writes an assignment back as tool[:account[:model[:effort]]].
func (a Assignment) String() string {
	s := a.Tool + ":" + a.Account + ":" + a.Model + ":" + a.Effort
	return strings.TrimRight(s, ":")
}

// RoleChoice is what the user asked for: a preset and per-role overrides
// (assignment strings; empty means "from the preset").
type RoleChoice struct {
	Preset string
	Think  string
	Code   string
	Review string
}

// ResolveRoles turns a choice into role assignments: the named preset (or
// the configured default preset), then each override on top. Both code
// and review must end up assigned. It returns the preset used ("" when
// none).
func ResolveRoles(cfg session.WorkflowSettings, ch RoleChoice) (Roles, string, error) {
	presets, err := PresetsFrom(cfg)
	if err != nil {
		return Roles{}, "", err
	}
	name := ch.Preset
	if name == "" {
		name = cfg.DefaultPreset
	}
	var r Roles
	if name != "" {
		p, ok := FindPreset(presets, name)
		if !ok {
			return Roles{}, "", fmt.Errorf("no workflow preset %q in [workflow.presets]", name)
		}
		r = p.Roles
		if r.Think != nil {
			t := *r.Think
			r.Think = &t
		}
	}
	for _, o := range []struct {
		flag string
		val  string
		set  func(Assignment)
	}{
		{"think", ch.Think, func(a Assignment) { r.Think = &a }},
		{"code", ch.Code, func(a Assignment) { r.Code = a }},
		{"review", ch.Review, func(a Assignment) { r.Review = a }},
	} {
		if o.val == "" {
			continue
		}
		if o.flag == "think" && o.val == "none" {
			r.Think = nil
			continue
		}
		a, err := ParseAssignment(o.val)
		if err != nil {
			return Roles{}, "", fmt.Errorf("--%s: %w", o.flag, err)
		}
		o.set(a)
	}
	if r.Code.Tool == "" || r.Review.Tool == "" {
		return Roles{}, "", fmt.Errorf("assign the implementer and the reviewer: --preset, [workflow] default_preset, or --code and --review")
	}
	return r, name, nil
}
