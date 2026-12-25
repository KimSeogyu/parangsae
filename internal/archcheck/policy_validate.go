package archcheck

import (
	"fmt"
	"sort"
	"strings"
)

func (p *Policy) Validate() error {
	if p == nil || len(p.Modules) == 0 {
		return fmt.Errorf("empty Modules set in policy")
	}
	checks := []func() error{
		p.validateFloatAllowed,
		p.validateDeps,
		p.validateEffects,
		p.validateCaps,
		p.validateExtModules,
		p.validateExtImporters,
		p.validateNoClockWall,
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

func (p *Policy) validateExtModules() error {
	for _, m := range sortedKeys(p.AllowedExtModules) {
		if m == "" {
			return fmt.Errorf("AllowedExtModules contains empty module path")
		}
		if m == "C" || isDisallowedExtModule(m) {
			return fmt.Errorf("AllowedExtModules contains forbidden module %q", m)
		}
	}
	return nil
}

func (p *Policy) validateExtImporters() error {
	mods := make([]string, 0, len(p.AllowedExtImporters))
	for mod := range p.AllowedExtImporters {
		mods = append(mods, mod)
	}
	sort.Strings(mods)
	for _, mod := range mods {
		if err := p.validateModuleExtImporters(mod, p.AllowedExtImporters[mod]); err != nil {
			return err
		}
	}
	return nil
}

func (p *Policy) validateModuleExtImporters(mod string, exts []string) error {
	if !p.Modules[mod] {
		return fmt.Errorf("AllowedExtImporters references unknown module %q", mod)
	}
	if len(exts) == 0 {
		return fmt.Errorf("AllowedExtImporters for module %q must be non-empty", mod)
	}
	for _, ext := range exts {
		if ext == "" {
			return fmt.Errorf("AllowedExtImporters for module %q contains empty path", mod)
		}
		if !p.matchesAllowedExtModule(ext) {
			return fmt.Errorf("AllowedExtImporters for module %q references unapproved external module %q", mod, ext)
		}
	}
	return nil
}

func (p *Policy) matchesAllowedExtModule(ext string) bool {
	for m, ok := range p.AllowedExtModules {
		if !ok {
			continue
		}
		if ext == m || strings.HasPrefix(ext, m+"/") {
			return true
		}
	}
	return false
}

func (p *Policy) validateNoClockWall() error {
	for _, m := range sortedKeys(p.NoClockWallModules) {
		if !p.Modules[m] {
			return fmt.Errorf("NoClockWallModules references unknown module %q", m)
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

func (p *Policy) ModuleForPackage(modulePath, pkgImport string) (string, bool) {
	if pkgImport == modulePath {
		if p.Modules["."] {
			return ".", true
		}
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
	if mod, ok := p.matchParentModule(rel); ok {
		return mod, true
	}
	return rel, false
}

func (p *Policy) matchParentModule(rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	if parts[0] == "internal" {
		for n := min(len(parts), 3); n >= 2; n-- {
			cand := strings.Join(parts[:n], "/")
			if p.Modules[cand] {
				return cand, true
			}
		}
		return "", false
	}
	switch parts[0] {
	case "cmd", "examples", "benchmarks":
		if p.Modules[parts[0]] {
			return parts[0], true
		}
	}
	return "", false
}
