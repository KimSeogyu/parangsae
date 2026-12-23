package main

import (
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

type firstSightFilings struct {
	evaluated map[string]bool
	parents   map[string]string
}

func (f *firstSightFilings) take(ctx *engine.CausalContext, active []pit.DisclosureRecord) []pit.DisclosureRecord {
	if f.evaluated == nil {
		f.evaluated = make(map[string]bool)
		f.parents = make(map[string]string)
	}
	updateDisclosureParents(ctx, f.parents)
	var fresh []pit.DisclosureRecord
	for _, disc := range active {
		root := disclosureLineageRoot(disc.RceptNo, f.parents)
		known := f.evaluated[disc.RceptNo] || f.evaluated[root] || (disc.Supersedes != "" && f.evaluated[disc.Supersedes])
		f.evaluated[disc.RceptNo] = true
		f.evaluated[root] = true
		if !known {
			fresh = append(fresh, disc)
		}
	}
	return fresh
}
