package archcheck

import (
	"fmt"
	"os"
	"regexp"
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
)

func ParsePolicyFile(path string) (*Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	return ParsePolicy(string(raw))
}

func ParsePolicy(src string) (*Policy, error) {
	p := &Policy{
		Modules:      make(map[string]bool),
		FloatAllowed: make(map[string]bool),
		AllowedDeps:  make(map[string]map[string]bool),
		AllowedEff:   make(map[string]map[string]bool),
		AllowedCaps:  make(map[string]map[string]bool),
	}
	matches := reBlock.FindAllStringSubmatch(src, -1)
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
	if len(p.Modules) == 0 {
		return nil, fmt.Errorf("empty Modules set in policy")
	}
	return p, nil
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
	if len(parts) >= 1 && parts[0] == "cmd" {
		if p.Modules["cmd"] {
			return "cmd", true
		}
	}
	return rel, false
}
