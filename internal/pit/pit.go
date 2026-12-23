package pit

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrExtremeYield       = errors.New("pit: yield exceeds sanity bound")
	ErrFutureLeak         = errors.New("pit: future observation leaked")
	ErrEmptyRceptNo       = errors.New("pit: disclosure rcept_no required")
	ErrSupersedesCycle    = errors.New("pit: disclosure supersedes cycle or duplicate rcept_no")
	ErrInvalidSupersedes  = errors.New("pit: invalid disclosure supersedes target")
	ErrInvalidSplitRatio  = errors.New("pit: split ratio num and den must be positive")
	ErrInvalidMetricValue = errors.New("pit: invalid metric value or scale")
	ErrInvalidMetricUnit  = errors.New("pit: invalid metric unit")
	ErrInvalidFundamental = errors.New("pit: invalid fundamental record")
	ErrInvalidSeries      = errors.New("pit: invalid series record")
)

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
	HygieneVIHalt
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
	case HygieneVIHalt:
		return "vi_halt"
	default:
		return "unknown"
	}
}

type MarketBar struct {
	Date          timeline.Date
	Symbol        string
	Market        instrument.Market
	Interval      instrument.BarInterval
	Session       instrument.Session
	BarStartUs    timeline.UtcMicros
	RawOpen       fixed.Price
	RawHigh       fixed.Price
	RawLow        fixed.Price
	RawClose      fixed.Price
	PrevClose     fixed.Price
	Volume        fixed.Qty
	IsHalted      bool
	IsVITriggered bool
	IsDelisted    bool
	VerifiedRaw   bool
}

func (b *MarketBar) Clone() any {
	if b == nil {
		return (*MarketBar)(nil)
	}
	cp := *b
	return &cp
}

func checkBarBasic(bar MarketBar) BarHygiene {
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
	if bar.IsVITriggered {
		return HygieneVIHalt
	}
	if !bar.VerifiedRaw {
		return HygieneUnverifiedRaw
	}
	return HygieneOK
}

func isAllPricesOnKRXTickGrid(bar MarketBar) bool {
	return instrument.IsOnKRXTickGrid(bar.RawOpen, bar.Market, bar.Date) &&
		instrument.IsOnKRXTickGrid(bar.RawHigh, bar.Market, bar.Date) &&
		instrument.IsOnKRXTickGrid(bar.RawLow, bar.Market, bar.Date) &&
		instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date)
}

func isFlatBar(bar MarketBar) bool {
	return bar.RawOpen == bar.RawHigh && bar.RawHigh == bar.RawLow && bar.RawLow == bar.RawClose
}

func isLimitLocked(diff, prevTicks, limitBps int64) bool {
	if diff <= 0 {
		return false
	}
	moveBps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, prevTicks)
	return errors.Is(err, fixed.ErrOverflow) || (err == nil && moveBps >= limitBps-100)
}

func checkKRXPriceLock(bar MarketBar, isBuy bool) BarHygiene {
	if bar.PrevClose.IsZero() {
		return HygieneMissingPrevClose
	}
	limitBps := instrument.KRXPriceLimitBps(bar.Date).Int64()
	if isBuy {
		if isLimitLocked(bar.RawClose.Ticks()-bar.PrevClose.Ticks(), bar.PrevClose.Ticks(), limitBps) {
			return HygieneLimitUpLock
		}
		return HygieneOK
	}
	if isLimitLocked(bar.PrevClose.Ticks()-bar.RawClose.Ticks(), bar.PrevClose.Ticks(), limitBps) {
		return HygieneLimitDownLock
	}
	return HygieneOK
}

func CheckKRXBarHygiene(bar MarketBar, isBuy bool) BarHygiene {
	if h := checkBarBasic(bar); h != HygieneOK {
		return h
	}
	if !instrument.IsKRXExchangeMarket(bar.Market) {
		return HygieneOK
	}
	if !isAllPricesOnKRXTickGrid(bar) {
		return HygieneTickGridDistorted
	}
	if !isFlatBar(bar) {
		return HygieneOK
	}
	return checkKRXPriceLock(bar, isBuy)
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
	if cand.Accn != cur.Accn {
		return cand.Accn > cur.Accn
	}
	if cand.Form != cur.Form {
		return cand.Form > cur.Form
	}
	return cand.ValueTicks > cur.ValueTicks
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
