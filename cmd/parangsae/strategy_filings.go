package main

import (
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type stratDisclosureRaw struct {
	Meta         timeline.DisclosureMeta `json:"meta"`
	RawJSON      []byte                  `json:"raw_json"`
	AvailUs      int64                   `json:"avail_us"`
	InstrumentID spec.InstrumentID       `json:"instrument_id"`
}

type stratDisclosure struct {
	RceptNo      string
	Supersedes   string
	StockCode    string
	AvailUs      int64
	InstrumentID spec.InstrumentID
	Detail       event.DisclosureDetail
}

type stratDisclosureIndex struct {
	raw        []stratDisclosureRaw
	byRcept    map[string]stratDisclosure
	parent     map[string]string
	superseded map[string]bool
	active     []stratDisclosure
}

func newStratDisclosureIndex() stratDisclosureIndex {
	return stratDisclosureIndex{
		byRcept:    make(map[string]stratDisclosure),
		parent:     make(map[string]string),
		superseded: make(map[string]bool),
	}
}

func (idx *stratDisclosureIndex) ensureInit() {
	if idx.byRcept == nil {
		idx.byRcept = make(map[string]stratDisclosure)
		idx.parent = make(map[string]string)
		idx.superseded = make(map[string]bool)
	}
}

func (idx *stratDisclosureIndex) addFact(f timeline.Fact, availUs int64, view runtime.PortfolioView) {
	if f.Kind != timeline.FactDisclosure {
		return
	}
	meta, ok := f.DisclosureMeta()
	if !ok || meta.RceptNo == "" {
		return
	}
	rawJSON, _ := f.DisclosureJSON()
	id, _ := view.InstrumentByKey(f.InstrumentKey)
	rec := stratDisclosureRaw{Meta: meta, RawJSON: rawJSON, AvailUs: availUs, InstrumentID: id}
	if idx.insertRaw(rec) {
		idx.raw = append(idx.raw, rec)
	}
}

func (idx *stratDisclosureIndex) insertRaw(rec stratDisclosureRaw) bool {
	idx.ensureInit()
	if _, dup := idx.byRcept[rec.Meta.RceptNo]; dup {
		return false
	}
	detail, err := codec.DecodeDisclosure(rec.Meta, rec.RawJSON)
	if err != nil {
		return false
	}
	if rec.Meta.Supersedes != "" {
		idx.parent[rec.Meta.RceptNo] = rec.Meta.Supersedes
		if !idx.superseded[rec.Meta.Supersedes] {
			idx.superseded[rec.Meta.Supersedes] = true
			idx.active = slices.DeleteFunc(idx.active, func(d stratDisclosure) bool {
				return d.RceptNo == rec.Meta.Supersedes
			})
		}
	}
	d := stratDisclosure{
		RceptNo: rec.Meta.RceptNo, Supersedes: rec.Meta.Supersedes,
		StockCode: rec.InstrumentID.NativeSymbol, AvailUs: rec.AvailUs,
		InstrumentID: rec.InstrumentID, Detail: detail,
	}
	idx.byRcept[d.RceptNo] = d
	if !idx.superseded[d.RceptNo] {
		idx.active = append(idx.active, d)
		slices.SortFunc(idx.active, func(a, b stratDisclosure) int {
			if a.AvailUs < b.AvailUs {
				return -1
			}
			if a.AvailUs > b.AvailUs {
				return 1
			}
			return strings.Compare(a.RceptNo, b.RceptNo)
		})
	}
	return true
}

func (idx *stratDisclosureIndex) activeList() []stratDisclosure {
	return idx.active
}

func (idx *stratDisclosureIndex) rawSnapshot() []stratDisclosureRaw {
	return slices.Clone(idx.raw)
}

func (idx *stratDisclosureIndex) restoreRaw(raw []stratDisclosureRaw) {
	*idx = newStratDisclosureIndex()
	for _, r := range raw {
		if idx.insertRaw(r) {
			idx.raw = append(idx.raw, r)
		}
	}
}

type firstSightFilings struct {
	Evaluated map[string]bool   `json:"evaluated"`
	Parents   map[string]string `json:"parents"`
}

func (f *firstSightFilings) take(idx *stratDisclosureIndex) []stratDisclosure {
	if f.Evaluated == nil {
		f.Evaluated = make(map[string]bool)
		f.Parents = make(map[string]string)
	}
	for k, v := range idx.parent {
		if v != "" {
			f.Parents[k] = v
		}
	}
	var fresh []stratDisclosure
	for _, disc := range idx.activeList() {
		root := disclosureLineageRoot(disc.RceptNo, f.Parents)
		known := f.Evaluated[disc.RceptNo] || f.Evaluated[root] || (disc.Supersedes != "" && f.Evaluated[disc.Supersedes])
		f.Evaluated[disc.RceptNo] = true
		f.Evaluated[root] = true
		if !known {
			fresh = append(fresh, disc)
		}
	}
	return fresh
}

func disclosureLineageRoot(rceptNo string, parents map[string]string) string {
	cur := rceptNo
	for hops := 0; hops <= len(parents); hops++ {
		p := parents[cur]
		if p == "" {
			return cur
		}
		cur = p
	}
	return cur
}

func syncLineageSeen(discs []stratDisclosure, parents map[string]string, seen map[string]bool) {
	for _, disc := range discs {
		root := disclosureLineageRoot(disc.RceptNo, parents)
		if seen[root] || (disc.Supersedes != "" && seen[disc.Supersedes]) {
			seen[disc.RceptNo] = true
			seen[root] = true
		}
	}
}
