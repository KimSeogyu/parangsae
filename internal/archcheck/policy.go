package archcheck

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type Policy struct {
	Modules             map[string]bool
	FloatAllowed        map[string]bool
	AllowedDeps         map[string]map[string]bool
	AllowedEff          map[string]map[string]bool
	AllowedCaps         map[string]map[string]bool
	AllowedExtModules   map[string]bool
	AllowedExtImporters map[string][]string
	NoClockWallModules  map[string]bool
}

type rawPolicyJSON struct {
	Modules                  []string            `json:"modules"`
	FloatAllowed             []string            `json:"float_allowed"`
	AllowedDependencies      [][]string          `json:"allowed_dependencies"`
	AllowedEffects           [][]string          `json:"allowed_effects"`
	AllowedCapabilityCallers [][]string          `json:"allowed_capability_callers"`
	AllowedExtModules        []string            `json:"allowed_ext_modules"`
	AllowedExtImporters      map[string][]string `json:"allowed_ext_importers"`
	NoClockWallModules       []string            `json:"no_clock_wall_modules"`
}

var (
	knownEffects = map[string]bool{
		"env":        true,
		"fs_write":   true,
		"net":        true,
		"market_net": true,
		"exec_net":   true,
		"process":    true,
	}
	knownCapabilities = map[string]bool{
		"holdout_mint":      true,
		"holdout_read":      true,
		"live_order_submit": true,
		"causal_combinator": true,
		"fact_seal":         true,
		"parquet_io":        true,
		"read_rpc_post":     true,
		"local_ipc":         true,
		"tx_sign":           true,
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
	if err := rejectRepeatedPolicyKeys(src); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(src))
	dec.DisallowUnknownFields()
	var raw rawPolicyJSON
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse policy json: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing data in policy json")
	}
	p, err := buildPolicy(raw)
	if err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func buildPolicy(raw rawPolicyJSON) (*Policy, error) {
	p := &Policy{
		Modules:             make(map[string]bool, len(raw.Modules)),
		FloatAllowed:        make(map[string]bool, len(raw.FloatAllowed)),
		AllowedDeps:         make(map[string]map[string]bool),
		AllowedEff:          make(map[string]map[string]bool),
		AllowedCaps:         make(map[string]map[string]bool),
		AllowedExtModules:   make(map[string]bool, len(raw.AllowedExtModules)),
		AllowedExtImporters: make(map[string][]string, len(raw.AllowedExtImporters)),
		NoClockWallModules:  make(map[string]bool, len(raw.NoClockWallModules)),
	}
	for _, m := range raw.Modules {
		p.Modules[m] = true
	}
	for _, m := range raw.FloatAllowed {
		p.FloatAllowed[m] = true
	}
	for _, m := range raw.AllowedExtModules {
		p.AllowedExtModules[m] = true
	}
	for mod, exts := range raw.AllowedExtImporters {
		if len(exts) == 0 {
			return nil, fmt.Errorf("AllowedExtImporters for module %q must be non-empty", mod)
		}
		cp := make([]string, len(exts))
		copy(cp, exts)
		p.AllowedExtImporters[mod] = cp
	}
	for _, m := range raw.NoClockWallModules {
		p.NoClockWallModules[m] = true
	}
	if err := addPairs("allowed_dependencies", raw.AllowedDependencies, p.AllowedDeps); err != nil {
		return nil, err
	}
	if err := addPairs("allowed_effects", raw.AllowedEffects, p.AllowedEff); err != nil {
		return nil, err
	}
	if err := addPairs("allowed_capability_callers", raw.AllowedCapabilityCallers, p.AllowedCaps); err != nil {
		return nil, err
	}
	return p, nil
}

func addPairs(field string, pairs [][]string, dst map[string]map[string]bool) error {
	for _, pair := range pairs {
		if len(pair) != 2 || pair[0] == "" || pair[1] == "" {
			return fmt.Errorf("%s entry %q must be a non-empty 2-element pair", field, pair)
		}
		if dst[pair[0]] == nil {
			dst[pair[0]] = make(map[string]bool)
		}
		dst[pair[0]][pair[1]] = true
	}
	return nil
}
