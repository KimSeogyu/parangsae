package main

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type strategyDescriptor struct {
	CLIKey            string
	StrategyID        string
	AssetClass        spec.AssetClass
	BarInterval       string
	OnHold            bool
	RanksWholeStream  bool
	SelectsByFilings  bool
	Factory           func() runtime.Strategy
	ValidateManifest  func(forward.ManifestMeta) error
	ValidateDevStream func(forward.ManifestMeta, runtime.FactSource) error
	AssetSpecProvider func() (spec.AssetSpecProvider, error)
}

func lookupStrategyByCLIKey(cliKey string) (strategyDescriptor, bool) {
	for _, entry := range strategyRegistryEntries {
		if entry.CLIKey == cliKey {
			return entry, true
		}
	}
	return strategyDescriptor{}, false
}

func lookupStrategyByID(strategyID string) (strategyDescriptor, bool) {
	for _, entry := range strategyRegistryEntries {
		if entry.StrategyID == strategyID {
			return entry, true
		}
	}
	return strategyDescriptor{}, false
}

func strategyCodeSHA256(strategyID string) (string, bool) {
	sha, ok := strategyCodeVersions[strategyID]
	return sha, ok
}

func courtStrategyUsage() string {
	names := make([]string, len(strategyRegistryEntries))
	for i, e := range strategyRegistryEntries {
		names[i] = e.CLIKey
		if e.OnHold {
			names[i] += " (on hold)"
		}
	}
	return "strategy: " + strings.Join(names, " | ")
}
