package archcheck

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

type Policy struct {
	Modules      map[string]bool
	FloatAllowed map[string]bool
	AllowedDeps  map[string]map[string]bool
	AllowedEff   map[string]map[string]bool
	AllowedCaps  map[string]map[string]bool
}

var (
	reBlock  = regexp.MustCompile(`(?s)(\w+)\s*==\s*\{(.*?)\}`)
	reString = regexp.MustCompile(`"([^"]+)"`)
	reTuple  = regexp.MustCompile(`<<\s*"([^"]+)"\s*,\s*"([^"]+)"\s*>>`)

	knownEffects = map[string]bool{
		"env":      true,
		"fs_write": true,
		"net":      true,
		"process":  true,
	}
	knownCapabilities = map[string]bool{
		"holdout_read":      true,
		"live_order_submit": true,
	}
)

func ParsePolicyFile(path string) (*Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	return ParsePolicy(string(raw))
}

func ParsePolicy(src string) (*Policy, error) {
	cleaned, err := stripTLAComments(src)
	if err != nil {
		return nil, err
	}
	p := &Policy{
		Modules:      make(map[string]bool),
		FloatAllowed: make(map[string]bool),
		AllowedDeps:  make(map[string]map[string]bool),
		AllowedEff:   make(map[string]map[string]bool),
		AllowedCaps:  make(map[string]map[string]bool),
	}
	matches := reBlock.FindAllStringSubmatch(cleaned, -1)
	for _, m := range matches {
		name := m[1]
		body := m[2]
		switch name {
		case "Modules":
			for _, sm := range reString.FindAllStringSubmatch(body, -1) {
				p.Modules[sm[1]] = true
			}
		case "FloatAllowed":
			for _, sm := range reString.FindAllStringSubmatch(body, -1) {
				p.FloatAllowed[sm[1]] = true
			}
		case "AllowedDependencies":
			parsePairs(body, p.AllowedDeps)
		case "AllowedEffects":
			parsePairs(body, p.AllowedEff)
		case "AllowedCapabilityCallers":
			parsePairs(body, p.AllowedCaps)
		}
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Policy) Validate() error {
	if p == nil || len(p.Modules) == 0 {
		return fmt.Errorf("empty Modules set in policy")
	}
	checks := []func() error{
		p.validateFloatAllowed,
		p.validateDeps,
		p.validateEffects,
		p.validateCaps,
		p.checkDepCycles,
	}
	for _, fn := range checks {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

func (p *Policy) validateFloatAllowed() error {
	for _, m := range sortedKeys(p.FloatAllowed) {
		if !p.Modules[m] {
			return fmt.Errorf("FloatAllowed references unknown module %q", m)
		}
	}
	return nil
}

func (p *Policy) validateDeps() error {
	for _, src := range sortedNestedKeys(p.AllowedDeps) {
		if !p.Modules[src] {
			return fmt.Errorf("AllowedDependencies references unknown source module %q", src)
		}
		for _, dst := range sortedKeys(p.AllowedDeps[src]) {
			if !p.Modules[dst] {
				return fmt.Errorf("AllowedDependencies references unknown target module %q", dst)
			}
			if src == dst {
				return fmt.Errorf("self-dependency forbidden on module %q", src)
			}
		}
	}
	return nil
}

func (p *Policy) validateEffects() error {
	for _, m := range sortedNestedKeys(p.AllowedEff) {
		if !p.Modules[m] {
			return fmt.Errorf("AllowedEffects references unknown module %q", m)
		}
		for _, eff := range sortedKeys(p.AllowedEff[m]) {
			if err := validateModuleEffect(m, eff); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateModuleEffect(mod, eff string) error {
	if !knownEffects[eff] {
		return fmt.Errorf("AllowedEffects references unknown effect %q on module %q", eff, mod)
	}
	if eff == "process" {
		return fmt.Errorf("forbidden process effect granted to module %q", mod)
	}
	if eff == "env" && mod != "internal/secrets" {
		return fmt.Errorf("env effect granted to %q; internal/secrets is the sole allowed owner", mod)
	}
	return nil
}

func (p *Policy) validateCaps() error {
	for _, m := range sortedNestedKeys(p.AllowedCaps) {
		if !p.Modules[m] {
			return fmt.Errorf("AllowedCapabilityCallers references unknown module %q", m)
		}
		for _, capName := range sortedKeys(p.AllowedCaps[m]) {
			if !knownCapabilities[capName] {
				return fmt.Errorf("AllowedCapabilityCallers references unknown capability %q on module %q", capName, m)
			}
		}
	}
	return nil
}

func (p *Policy) checkDepCycles() error {
	mods := sortedKeys(p.Modules)
	c := depCycleChecker{
		deps:  p.AllowedDeps,
		color: make(map[string]uint8, len(mods)),
	}
	for _, m := range mods {
		if c.color[m] != 0 {
			continue
		}
		if err := c.visit(m); err != nil {
			return err
		}
	}
	return nil
}

type depCycleChecker struct {
	deps  map[string]map[string]bool
	color map[string]uint8
	stack []string
}

func (c *depCycleChecker) visit(u string) error {
	c.color[u] = 1
	c.stack = append(c.stack, u)
	for _, v := range sortedKeys(c.deps[u]) {
		if c.color[v] == 1 {
			return c.cycleError(v)
		}
		if c.color[v] == 0 {
			if err := c.visit(v); err != nil {
				return err
			}
		}
	}
	c.stack = c.stack[:len(c.stack)-1]
	c.color[u] = 2
	return nil
}

func (c *depCycleChecker) cycleError(target string) error {
	idx := 0
	for i, s := range c.stack {
		if s == target {
			idx = i
			break
		}
	}
	cycle := append(append([]string(nil), c.stack[idx:]...), target)
	return fmt.Errorf("dependency cycle in policy: %s", strings.Join(cycle, " -> "))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, ok := range m {
		if ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func sortedNestedKeys(m map[string]map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func parsePairs(body string, dst map[string]map[string]bool) {
	for _, tm := range reTuple.FindAllStringSubmatch(body, -1) {
		if dst[tm[1]] == nil {
			dst[tm[1]] = make(map[string]bool)
		}
		dst[tm[1]][tm[2]] = true
	}
}

func (p *Policy) ModuleForPackage(modulePath, pkgImport string) (string, bool) {
	if pkgImport == modulePath {
		return "", false
	}
	prefix := modulePath + "/"
	if !strings.HasPrefix(pkgImport, prefix) {
		return "", false
	}
	rel := strings.TrimPrefix(pkgImport, prefix)
	if p.Modules[rel] {
		return rel, true
	}
	parts := strings.Split(rel, "/")
	if len(parts) >= 2 && parts[0] == "internal" {
		cand := parts[0] + "/" + parts[1]
		if p.Modules[cand] {
			return cand, true
		}
	}
	if len(parts) >= 1 && (parts[0] == "cmd" || parts[0] == "examples" || parts[0] == "benchmarks") {
		if p.Modules[parts[0]] {
			return parts[0], true
		}
	}
	return rel, false
}
