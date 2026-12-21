package pit

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

var (
	ErrExtremeYield      = errors.New("pit: yield exceeds sanity bound")
	ErrFutureLeak        = errors.New("pit: future observation leaked")
	ErrEmptyRceptNo      = errors.New("pit: disclosure rcept_no required")
	ErrSupersedesCycle   = errors.New("pit: disclosure supersedes cycle or duplicate rcept_no")
	ErrInvalidSplitRatio = errors.New("pit: split ratio num and den must be positive")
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

func disclosureLess(a, b DisclosureRecord) bool {
	if a.AvailableTs.Micros() != b.AvailableTs.Micros() {
		return a.AvailableTs.Micros() < b.AvailableTs.Micros()
	}
	return a.RceptNo < b.RceptNo
}

type DisclosureIndex struct {
	byRcept    map[string]DisclosureRecord
	parent     map[string]string
	superseded map[string]bool
	active     []DisclosureRecord
}

func NewDisclosureIndex() *DisclosureIndex {
	return &DisclosureIndex{
		byRcept:    make(map[string]DisclosureRecord),
		parent:     make(map[string]string),
		superseded: make(map[string]bool),
	}
}

func (idx *DisclosureIndex) HasRcept(rceptNo string) bool {
	if idx == nil {
		return false
	}
	_, ok := idx.byRcept[rceptNo]
	return ok
}

func (idx *DisclosureIndex) Add(rec DisclosureRecord) error {
	if rec.RceptNo == "" {
		return ErrEmptyRceptNo
	}
	if _, exists := idx.byRcept[rec.RceptNo]; exists {
		return fmt.Errorf("%w: duplicate %s", ErrSupersedesCycle, rec.RceptNo)
	}
	if rec.Supersedes != "" {
		cur := rec.Supersedes
		for hops := 0; cur != ""; hops++ {
			if cur == rec.RceptNo || hops > len(idx.parent) {
				return fmt.Errorf("%w: %s -> %s", ErrSupersedesCycle, rec.RceptNo, rec.Supersedes)
			}
			cur = idx.parent[cur]
		}
		idx.parent[rec.RceptNo] = rec.Supersedes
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
	copy(out, idx.active)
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

type BarHygiene uint8

const (
	HygieneOK BarHygiene = iota
	HygieneDelisted
	HygieneZeroPrice
	HygieneInvalidOHLC
	HygieneHalted
	HygieneUnverifiedRaw
	HygieneTickGridDistorted
	HygieneMissingPrevClose
	HygieneLimitUpLock
	HygieneLimitDownLock
)

func (h BarHygiene) String() string {
	switch h {
	case HygieneOK:
		return "ok"
	case HygieneDelisted:
		return "delisted"
	case HygieneZeroPrice:
		return "zero_price"
	case HygieneInvalidOHLC:
		return "invalid_ohlc"
	case HygieneHalted:
		return "halted"
	case HygieneUnverifiedRaw:
		return "unverified_raw_price"
	case HygieneTickGridDistorted:
		return "tick_grid_distorted"
	case HygieneMissingPrevClose:
		return "missing_prev_close"
	case HygieneLimitUpLock:
		return "limit_up_lock"
	case HygieneLimitDownLock:
		return "limit_down_lock"
	default:
		return "unknown"
	}
}

type MarketBar struct {
	Date        timeline.Date
	Symbol      string
	Market      instrument.Market
	RawOpen     fixed.Price
	RawHigh     fixed.Price
	RawLow      fixed.Price
	RawClose    fixed.Price
	PrevClose   fixed.Price
	Volume      fixed.Qty
	IsHalted    bool
	IsDelisted  bool
	VerifiedRaw bool
}

func CheckKRXBarHygiene(bar MarketBar, isBuy bool) BarHygiene {
	if bar.IsDelisted {
		return HygieneDelisted
	}
	if bar.RawOpen.IsZero() || bar.RawHigh.IsZero() || bar.RawLow.IsZero() || bar.RawClose.IsZero() {
		return HygieneZeroPrice
	}
	if bar.RawLow.Ticks() > bar.RawOpen.Ticks() ||
		bar.RawLow.Ticks() > bar.RawClose.Ticks() ||
		bar.RawOpen.Ticks() > bar.RawHigh.Ticks() ||
		bar.RawClose.Ticks() > bar.RawHigh.Ticks() {
		return HygieneInvalidOHLC
	}
	if bar.IsHalted || bar.Volume.IsZero() {
		return HygieneHalted
	}
	if !bar.VerifiedRaw {
		return HygieneUnverifiedRaw
	}
	if bar.Market == instrument.MarketKRXKOSPI || bar.Market == instrument.MarketKRXKOSDAQ {
		if !instrument.IsOnKRXTickGrid(bar.RawOpen, bar.Market, bar.Date) ||
			!instrument.IsOnKRXTickGrid(bar.RawHigh, bar.Market, bar.Date) ||
			!instrument.IsOnKRXTickGrid(bar.RawLow, bar.Market, bar.Date) ||
			!instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date) {
			return HygieneTickGridDistorted
		}
		if bar.RawOpen == bar.RawHigh && bar.RawHigh == bar.RawLow && bar.RawLow == bar.RawClose {
			if bar.PrevClose.IsZero() {
				return HygieneMissingPrevClose
			}
			limitBps := instrument.KRXPriceLimitBps(bar.Date).Int64()
			if isBuy {
				diff := bar.RawClose.Ticks() - bar.PrevClose.Ticks()
				if diff > 0 {
					gainBps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, bar.PrevClose.Ticks())
					if errors.Is(err, fixed.ErrOverflow) || (err == nil && gainBps >= limitBps-100) {
						return HygieneLimitUpLock
					}
				}
			} else {
				drop := bar.PrevClose.Ticks() - bar.RawClose.Ticks()
				if drop > 0 {
					lossBps, err := fixed.MulDivFloor(drop, fixed.BpsDenom, bar.PrevClose.Ticks())
					if errors.Is(err, fixed.ErrOverflow) || (err == nil && lossBps >= limitBps-100) {
						return HygieneLimitDownLock
					}
				}
			}
		}
	}
	return HygieneOK
}

type SECFiling struct {
	StartDate  timeline.Date
	EndDate    timeline.Date
	FiledDate  timeline.Date
	Form       string
	Accn       string
	ValueTicks int64
}

func isAmendedSECForm(form string) bool {
	return strings.HasSuffix(strings.ToUpper(strings.TrimSpace(form)), "/A")
}

func secFilingWins(cand, cur SECFiling) bool {
	if cand.FiledDate.After(cur.FiledDate) {
		return true
	}
	if cur.FiledDate.After(cand.FiledDate) {
		return false
	}
	candAm := isAmendedSECForm(cand.Form)
	curAm := isAmendedSECForm(cur.Form)
	if candAm != curAm {
		return candAm
	}
	if cand.Accn != "" && cur.Accn != "" && cand.Accn != cur.Accn {
		return cand.Accn > cur.Accn
	}
	return true
}

func SelectLatestSECPIT(filings []SECFiling, asOf timeline.Date) []SECFiling {
	type periodKey struct {
		start int
		end   int
	}
	best := make(map[periodKey]SECFiling)
	for _, f := range filings {
		if f.FiledDate.After(asOf) {
			continue
		}
		k := periodKey{start: f.StartDate.Int(), end: f.EndDate.Int()}
		cur, ok := best[k]
		if !ok || secFilingWins(f, cur) {
			best[k] = f
		}
	}
	out := make([]SECFiling, 0, len(best))
	for _, f := range best {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EndDate.Int() != out[j].EndDate.Int() {
			return out[i].EndDate.Int() < out[j].EndDate.Int()
		}
		return out[i].StartDate.Int() < out[j].StartDate.Int()
	})
	return out
}

type SplitEvent struct {
	Date timeline.Date
	Num  int64
	Den  int64
}

func AdjustSharesForSplits(shares fixed.Qty, sharesEnd, asOf timeline.Date, splits []SplitEvent) (fixed.Qty, error) {
	cur := shares.Ticks()
	for _, sp := range splits {
		if !sp.Date.After(sharesEnd) || sp.Date.After(asOf) {
			continue
		}
		if sp.Num <= 0 || sp.Den <= 0 {
			return fixed.Qty{}, fmt.Errorf("%w: %d/%d", ErrInvalidSplitRatio, sp.Num, sp.Den)
		}
		var err error
		cur, err = fixed.MulDivFloor(cur, sp.Num, sp.Den)
		if err != nil {
			return fixed.Qty{}, err
		}
	}
	return fixed.NewQty(cur)
}

func CheckYieldSanity(yieldBps fixed.Bps, maxYieldBps fixed.Bps) error {
	if yieldBps.Int64() < 0 || yieldBps.Int64() > maxYieldBps.Int64() {
		return fmt.Errorf("%w: %d bps > max %d bps", ErrExtremeYield, yieldBps.Int64(), maxYieldBps.Int64())
	}
	return nil
}
