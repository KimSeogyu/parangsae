package pit

import (
	"errors"
	"fmt"
	"sort"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

var (
	ErrExtremeYield = errors.New("pit: yield exceeds sanity bound")
	ErrFutureLeak   = errors.New("pit: future observation leaked")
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

func ResolveDisclosuresAt(records []DisclosureRecord, decision timeline.DecisionTime) []DisclosureRecord {
	visible := make([]DisclosureRecord, 0, len(records))
	superseded := make(map[string]bool)
	for _, r := range records {
		if r.AvailableTs.Micros() > decision.Micros() {
			continue
		}
		visible = append(visible, r)
		if r.Supersedes != "" {
			superseded[r.Supersedes] = true
		}
	}
	active := make([]DisclosureRecord, 0, len(visible))
	for _, r := range visible {
		if superseded[r.RceptNo] {
			continue
		}
		active = append(active, r)
	}
	sort.SliceStable(active, func(i, j int) bool {
		if active[i].AvailableTs.Micros() != active[j].AvailableTs.Micros() {
			return active[i].AvailableTs.Micros() < active[j].AvailableTs.Micros()
		}
		return active[i].RceptNo < active[j].RceptNo
	})
	return active
}

type BarHygiene uint8

const (
	HygieneOK BarHygiene = iota
	HygieneZeroPrice
	HygieneHalted
	HygieneLimitUpLock
	HygieneUnverifiedRaw
	HygieneTickGridDistorted
)

func (h BarHygiene) String() string {
	switch h {
	case HygieneOK:
		return "ok"
	case HygieneZeroPrice:
		return "zero_price"
	case HygieneHalted:
		return "halted"
	case HygieneLimitUpLock:
		return "limit_up_lock"
	case HygieneUnverifiedRaw:
		return "unverified_raw_price"
	case HygieneTickGridDistorted:
		return "tick_grid_distorted"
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
	AdjClose    fixed.Price
	Volume      fixed.Qty
	IsHalted    bool
	IsDelisted  bool
	VerifiedRaw bool
}

func CheckKRXBarHygiene(bar MarketBar, isBuy bool) BarHygiene {
	if bar.RawOpen.IsZero() || bar.RawClose.IsZero() {
		return HygieneZeroPrice
	}
	if bar.IsHalted || bar.Volume.IsZero() {
		return HygieneHalted
	}
	if !bar.VerifiedRaw {
		return HygieneUnverifiedRaw
	}
	if bar.Market == instrument.MarketKRXKOSPI || bar.Market == instrument.MarketKRXKOSDAQ {
		if !instrument.IsOnKRXTickGrid(bar.RawOpen, bar.Market, bar.Date) || !instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date) {
			return HygieneTickGridDistorted
		}
		if isBuy && bar.RawOpen == bar.RawHigh && bar.RawHigh == bar.RawLow && bar.RawLow == bar.RawClose {
			if !bar.PrevClose.IsZero() {
				limitBps := instrument.KRXPriceLimitBps(bar.Date)
				diff := bar.RawClose.Ticks() - bar.PrevClose.Ticks()
				if diff > 0 {
					gainBps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, bar.PrevClose.Ticks())
					if err == nil && gainBps >= limitBps.Int64()-100 {
						return HygieneLimitUpLock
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
	ValueTicks int64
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
		if !ok || f.FiledDate.After(cur.FiledDate) {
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
