package pit

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type DisclosureRecord struct {
	RceptNo     string
	Supersedes  string
	StockCode   string
	ReportName  string
	EventTs     timeline.EventTs
	AvailableTs timeline.AvailableTs
	Payload     any
}

func (r DisclosureRecord) Clone() any {
	r.Payload = timeline.ClonePayload(r.Payload)
	return r
}

func (r *DisclosureRecord) ClonePtr() any {
	if r == nil {
		return (*DisclosureRecord)(nil)
	}
	cp := *r
	cp.Payload = timeline.ClonePayload(cp.Payload)
	return &cp
}

func disclosureLess(a, b DisclosureRecord) bool {
	if a.AvailableTs.Micros() != b.AvailableTs.Micros() {
		return a.AvailableTs.Micros() < b.AvailableTs.Micros()
	}
	return a.RceptNo < b.RceptNo
}

type DisclosureIndex struct {
	byRcept    map[string]DisclosureRecord
	parent     map[string]string
	children   map[string][]string
	superseded map[string]bool
	active     []DisclosureRecord
}

func NewDisclosureIndex() *DisclosureIndex {
	return &DisclosureIndex{
		byRcept:    make(map[string]DisclosureRecord),
		parent:     make(map[string]string),
		children:   make(map[string][]string),
		superseded: make(map[string]bool),
	}
}

func (idx *DisclosureIndex) HasRcept(rceptNo string) bool {
	if idx == nil {
		return false
	}
	_, ok := idx.byRcept[strings.TrimSpace(rceptNo)]
	return ok
}

func (idx *DisclosureIndex) validateSupersedeAncestors(rec DisclosureRecord) (string, error) {
	lineageSym := rec.StockCode
	if rec.Supersedes == "" {
		return lineageSym, nil
	}
	cur := rec.Supersedes
	for hops := 0; cur != ""; hops++ {
		if cur == rec.RceptNo || hops > len(idx.parent) {
			return "", fmt.Errorf("%w: %s -> %s", ErrSupersedesCycle, rec.RceptNo, rec.Supersedes)
		}
		anc, ok := idx.byRcept[cur]
		cur = idx.parent[cur]
		if !ok || anc.StockCode == "" {
			continue
		}
		if lineageSym != "" && anc.StockCode != lineageSym {
			return "", fmt.Errorf("%w: cross-symbol supersede %s(%s) -> %s(%s)", ErrInvalidSupersedes, rec.RceptNo, lineageSym, anc.RceptNo, anc.StockCode)
		}
		lineageSym = anc.StockCode
	}
	if prev, ok := idx.byRcept[rec.Supersedes]; ok && rec.AvailableTs.Micros() < prev.AvailableTs.Micros() {
		return "", fmt.Errorf("%w: older available_ts %d supersedes newer %d (%s -> %s)", ErrInvalidSupersedes, rec.AvailableTs.Micros(), prev.AvailableTs.Micros(), rec.RceptNo, prev.RceptNo)
	}
	return lineageSym, nil
}

func (idx *DisclosureIndex) validateSupersedeChildren(rec DisclosureRecord) error {
	for _, childID := range idx.children[rec.RceptNo] {
		child, ok := idx.byRcept[childID]
		if !ok || child.AvailableTs.Micros() >= rec.AvailableTs.Micros() {
			continue
		}
		return fmt.Errorf("%w: older available_ts %d supersedes newer %d (%s -> %s)", ErrInvalidSupersedes, child.AvailableTs.Micros(), rec.AvailableTs.Micros(), child.RceptNo, rec.RceptNo)
	}
	return nil
}

func (idx *DisclosureIndex) validateSupersedeDescendants(rec DisclosureRecord, lineageSym string) error {
	descQueue := append([]string(nil), idx.children[rec.RceptNo]...)
	seenDesc := make(map[string]bool, len(descQueue))
	for len(descQueue) > 0 {
		id := descQueue[0]
		descQueue = descQueue[1:]
		if seenDesc[id] {
			continue
		}
		seenDesc[id] = true
		desc, ok := idx.byRcept[id]
		descQueue = append(descQueue, idx.children[id]...)
		if !ok || desc.StockCode == "" {
			continue
		}
		if lineageSym != "" && desc.StockCode != lineageSym {
			return fmt.Errorf("%w: cross-symbol supersede %s(%s) -> %s(%s)", ErrInvalidSupersedes, desc.RceptNo, desc.StockCode, rec.RceptNo, lineageSym)
		}
		lineageSym = desc.StockCode
	}
	return nil
}

func (idx *DisclosureIndex) Add(rec DisclosureRecord) error {
	rceptNo := strings.TrimSpace(rec.RceptNo)
	if rceptNo == "" {
		return ErrEmptyRceptNo
	}
	rec.RceptNo = rceptNo
	rec.Supersedes = strings.TrimSpace(rec.Supersedes)
	rec.StockCode = strings.TrimSpace(rec.StockCode)
	if _, exists := idx.byRcept[rec.RceptNo]; exists {
		return fmt.Errorf("%w: duplicate %s", ErrSupersedesCycle, rec.RceptNo)
	}
	lineageSym, err := idx.validateSupersedeAncestors(rec)
	if err != nil {
		return err
	}
	if err := idx.validateSupersedeChildren(rec); err != nil {
		return err
	}
	if err := idx.validateSupersedeDescendants(rec, lineageSym); err != nil {
		return err
	}
	rec.Payload = timeline.ClonePayload(rec.Payload)
	if rec.Supersedes != "" {
		idx.parent[rec.RceptNo] = rec.Supersedes
		idx.children[rec.Supersedes] = append(idx.children[rec.Supersedes], rec.RceptNo)
		if !idx.superseded[rec.Supersedes] {
			idx.superseded[rec.Supersedes] = true
			idx.removeActive(rec.Supersedes)
		}
	}
	idx.byRcept[rec.RceptNo] = rec
	if !idx.superseded[rec.RceptNo] {
		idx.insertActive(rec)
	}
	return nil
}

func (idx *DisclosureIndex) removeActive(rceptNo string) {
	prev, ok := idx.byRcept[rceptNo]
	if !ok || len(idx.active) == 0 {
		return
	}
	pos := sort.Search(len(idx.active), func(i int) bool {
		return !disclosureLess(idx.active[i], prev)
	})
	if pos < len(idx.active) && idx.active[pos].RceptNo == rceptNo {
		copy(idx.active[pos:], idx.active[pos+1:])
		idx.active[len(idx.active)-1] = DisclosureRecord{}
		idx.active = idx.active[:len(idx.active)-1]
	}
}

func (idx *DisclosureIndex) insertActive(rec DisclosureRecord) {
	n := len(idx.active)
	if n == 0 || disclosureLess(idx.active[n-1], rec) {
		idx.active = append(idx.active, rec)
		return
	}
	pos := sort.Search(n, func(i int) bool {
		return disclosureLess(rec, idx.active[i])
	})
	idx.active = append(idx.active, DisclosureRecord{})
	copy(idx.active[pos+1:], idx.active[pos:])
	idx.active[pos] = rec
}

func (idx *DisclosureIndex) Active() []DisclosureRecord {
	if idx == nil || len(idx.active) == 0 {
		return []DisclosureRecord{}
	}
	out := make([]DisclosureRecord, len(idx.active))
	for i, rec := range idx.active {
		rec.Payload = timeline.ClonePayload(rec.Payload)
		out[i] = rec
	}
	return out
}

func ResolveDisclosuresAt(records []DisclosureRecord, decision timeline.DecisionTime) ([]DisclosureRecord, error) {
	idx := NewDisclosureIndex()
	for _, r := range records {
		if r.AvailableTs.Micros() > decision.Micros() {
			continue
		}
		if err := idx.Add(r); err != nil {
			return nil, err
		}
	}
	return idx.Active(), nil
}
