package engine

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"parangsae/internal/event"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

var (
	ErrHoldoutSealed           = errors.New("engine: holdout window is physically sealed without prereg unlock token")
	ErrHoldoutTokenUsed        = errors.New("engine: holdout unlock token already consumed")
	ErrHoldoutTokenMismatch    = errors.New("engine: holdout unlock token mismatch")
	ErrInvalidDelay            = errors.New("engine: fill delay must be >= 1 bar")
	ErrInvalidParticipationCap = errors.New("engine: participation cap bps must be in [0, 10000]")
	ErrInvalidShortConfig      = errors.New("engine: invalid short configuration")
	ErrInvalidFactPayload      = errors.New("engine: invalid fact payload for kind")
	ErrContextClosed           = errors.New("engine: CausalContext accessed outside OnDecision")
)

const (
	MaxMissingBarSessions     = 5
	MaxGTCSessions            = 20
	maxHoldoutReportingLagDay = 180
)

type HoldoutUnlockToken struct {
	preregSHA256 string
	hypothesisID string
	minted       bool
	consumed     atomic.Bool
}

type HoldoutSession struct {
	preregSHA256 string
	hypothesisID string
	minted       bool
	closed       atomic.Bool
	consumed     atomic.Bool
}

func NewHoldoutUnlockToken(preregSHA256, hypothesisID string) (*HoldoutUnlockToken, error) {
	if strings.TrimSpace(preregSHA256) == "" || strings.TrimSpace(hypothesisID) == "" {
		return nil, ErrHoldoutSealed
	}
	return &HoldoutUnlockToken{
		preregSHA256: preregSHA256,
		hypothesisID: hypothesisID,
		minted:       true,
	}, nil
}

func (t *HoldoutUnlockToken) OpenSession(preregSHA256, hypothesisID string) (*HoldoutSession, error) {
	if t == nil || !t.minted || t.preregSHA256 == "" || t.hypothesisID == "" || strings.TrimSpace(preregSHA256) == "" || strings.TrimSpace(hypothesisID) == "" {
		return nil, ErrHoldoutSealed
	}
	if t.preregSHA256 != preregSHA256 || t.hypothesisID != hypothesisID {
		return nil, ErrHoldoutTokenMismatch
	}
	if !t.consumed.CompareAndSwap(false, true) {
		return nil, ErrHoldoutTokenUsed
	}
	return &HoldoutSession{
		preregSHA256: preregSHA256,
		hypothesisID: hypothesisID,
		minted:       true,
	}, nil
}

func (s *HoldoutSession) Close() {
	if s != nil {
		s.closed.Store(true)
	}
}

func HoldoutCutoff(d timeline.Date) timeline.DecisionTime {
	return timeline.NewDecisionTime(d.KSTDayStartMicros())
}

func BarOpenMicros(bar pit.MarketBar) timeline.UtcMicros {
	if bar.BarStartUs > 0 {
		return bar.BarStartUs
	}
	if bar.Market == instrument.MarketUS {
		return bar.Date.USMarketOpenMicros()
	}
	return bar.Date.KSTMarketOpenMicros()
}

func FactPayloadDateAndMarket(f timeline.Fact) (timeline.Date, bool, bool) {
	switch p := f.Payload.(type) {
	case pit.MarketBar:
		return p.Date, !p.Date.IsZero(), p.Market == instrument.MarketUS
	case *pit.MarketBar:
		if p == nil {
			return timeline.Date{}, false, false
		}
		return p.Date, !p.Date.IsZero(), p.Market == instrument.MarketUS
	case ledger.CorpAction:
		return p.Date, !p.Date.IsZero(), p.Market == instrument.MarketUS
	case *ledger.CorpAction:
		if p == nil {
			return timeline.Date{}, false, false
		}
		return p.Date, !p.Date.IsZero(), p.Market == instrument.MarketUS
	case pit.DisclosureRecord:
		if pd, ok := p.Payload.(event.ParsedDisclosure); ok && !pd.EventDate.IsZero() {
			return pd.EventDate, true, false
		}
		if pd, ok := p.Payload.(*event.ParsedDisclosure); ok && pd != nil && !pd.EventDate.IsZero() {
			return pd.EventDate, true, false
		}
		if p.EventTs.Micros() > 0 {
			return timeline.DateFromKSTMicros(p.EventTs.Micros()), true, false
		}
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	case *pit.DisclosureRecord:
		if p == nil {
			return timeline.Date{}, false, false
		}
		fCopy := f
		fCopy.Payload = *p
		return FactPayloadDateAndMarket(fCopy)
	case event.ParsedDisclosure:
		if !p.EventDate.IsZero() {
			return p.EventDate, true, false
		}
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	case *event.ParsedDisclosure:
		if p == nil {
			return timeline.Date{}, false, false
		}
		if !p.EventDate.IsZero() {
			return p.EventDate, true, false
		}
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	case pit.FundamentalRecord:
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	case *pit.FundamentalRecord:
		if p == nil {
			return timeline.Date{}, false, false
		}
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	case pit.SeriesRecord:
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	case *pit.SeriesRecord:
		if p == nil {
			return timeline.Date{}, false, false
		}
		return timeline.DateFromKSTMicros(f.TS.Available.Micros()), true, false
	default:
		return timeline.Date{}, false, false
	}
}

func FactHoldoutCutoffMicros(isUS bool, cutoffDate timeline.Date) timeline.UtcMicros {
	if isUS {
		return cutoffDate.USMarketOpenMicros()
	}
	return HoldoutCutoff(cutoffDate).Micros()
}

func IsDevFact(f timeline.Fact, cutoffDate timeline.Date) bool {
	if cutoffDate.IsZero() {
		return true
	}
	pDate, hasDate, isUS := FactPayloadDateAndMarket(f)
	if hasDate && !pDate.Before(cutoffDate) {
		return false
	}
	cutUs := FactHoldoutCutoffMicros(isUS, cutoffDate)
	if f.TS.Event.Micros() >= cutUs || f.TS.Available.Micros() >= cutUs {
		return false
	}
	return true
}

func IsValidHoldoutFact(f timeline.Fact, cutoffDate timeline.Date) (bool, string) {
	pDate, hasDate, isUS := FactPayloadDateAndMarket(f)
	if hasDate && pDate.Before(cutoffDate) {
		return false, fmt.Sprintf("fact seq=%d symbol=%s payload_date=%s < holdout_start=%s", f.Seq, f.Symbol, pDate.ISO(), cutoffDate.ISO())
	}
	cutUs := FactHoldoutCutoffMicros(isUS, cutoffDate)
	if f.TS.Available.Micros() < cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Available.Micros(), cutUs, cutoffDate.ISO())
	}
	minLagDate := cutoffDate.AddDays(-maxHoldoutReportingLagDay)
	minLagUs := HoldoutCutoff(minLagDate).Micros()
	switch p := f.Payload.(type) {
	case pit.DisclosureRecord:
		if p.EventTs.Micros() > 0 && p.EventTs.Micros() < cutUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_event_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.EventTs.Micros(), cutUs, cutoffDate.ISO())
		}
		if p.AvailableTs.Micros() > 0 && p.AvailableTs.Micros() < cutUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), cutUs, cutoffDate.ISO())
		}
		if pd, ok := p.Payload.(event.ParsedDisclosure); ok {
			if !pd.EventDate.IsZero() && pd.EventDate.Before(cutoffDate) {
				return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_event_date=%s < holdout_start=%s", f.Seq, f.Symbol, pd.EventDate.ISO(), cutoffDate.ISO())
			}
			if pd.AvailableTs.Micros() > 0 && pd.AvailableTs.Micros() < cutUs {
				return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, pd.AvailableTs.Micros(), cutUs, cutoffDate.ISO())
			}
		} else if pd, ok := p.Payload.(*event.ParsedDisclosure); ok && pd != nil {
			if !pd.EventDate.IsZero() && pd.EventDate.Before(cutoffDate) {
				return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_event_date=%s < holdout_start=%s", f.Seq, f.Symbol, pd.EventDate.ISO(), cutoffDate.ISO())
			}
			if pd.AvailableTs.Micros() > 0 && pd.AvailableTs.Micros() < cutUs {
				return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, pd.AvailableTs.Micros(), cutUs, cutoffDate.ISO())
			}
		}
	case *pit.DisclosureRecord:
		if p != nil {
			fCopy := f
			fCopy.Payload = *p
			return IsValidHoldoutFact(fCopy, cutoffDate)
		}
	case event.ParsedDisclosure:
		if !p.EventDate.IsZero() && p.EventDate.Before(cutoffDate) {
			return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_event_date=%s < holdout_start=%s", f.Seq, f.Symbol, p.EventDate.ISO(), cutoffDate.ISO())
		}
		if p.AvailableTs.Micros() > 0 && p.AvailableTs.Micros() < cutUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), cutUs, cutoffDate.ISO())
		}
	case *event.ParsedDisclosure:
		if p != nil {
			fCopy := f
			fCopy.Payload = *p
			return IsValidHoldoutFact(fCopy, cutoffDate)
		}
	case pit.FundamentalRecord:
		if p.PeriodEnd.IsZero() || p.PeriodEnd.Before(minLagDate) {
			return false, fmt.Sprintf("fact seq=%d symbol=%s fundamental period_end=%s precedes holdout lag bound %s", f.Seq, f.Symbol, p.PeriodEnd.ISO(), minLagDate.ISO())
		}
		if p.AvailableTs.Micros() < cutUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s fundamental available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), cutUs, cutoffDate.ISO())
		}
		if f.TS.Event.Micros() < minLagUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s fundamental event_ts=%d < lag_cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), minLagUs, minLagDate.ISO())
		}
		return true, ""
	case *pit.FundamentalRecord:
		if p != nil {
			fCopy := f
			fCopy.Payload = *p
			return IsValidHoldoutFact(fCopy, cutoffDate)
		}
	case pit.SeriesRecord:
		if p.Date.IsZero() || p.Date.Before(minLagDate) {
			return false, fmt.Sprintf("fact seq=%d symbol=%s series date=%s precedes holdout lag bound %s", f.Seq, f.Symbol, p.Date.ISO(), minLagDate.ISO())
		}
		if p.AvailableTs.Micros() < cutUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s series available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), cutUs, cutoffDate.ISO())
		}
		if f.TS.Event.Micros() < minLagUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s series event_ts=%d < lag_cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), minLagUs, minLagDate.ISO())
		}
		return true, ""
	case *pit.SeriesRecord:
		if p != nil {
			fCopy := f
			fCopy.Payload = *p
			return IsValidHoldoutFact(fCopy, cutoffDate)
		}
	}
	if f.Kind == timeline.FactFundamental || f.Kind == timeline.FactSeries {
		if f.TS.Event.Micros() < minLagUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s event_ts=%d < lag_cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), minLagUs, minLagDate.ISO())
		}
		return true, ""
	}
	if f.TS.Event.Micros() < cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s event_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), cutUs, cutoffDate.ISO())
	}
	return true, ""
}

func FilterDevStream(stream *timeline.Stream, cutoffDate timeline.Date) *timeline.Stream {
	if stream == nil || stream.Len() == 0 || cutoffDate.IsZero() {
		if stream == nil {
			s, _ := timeline.NewStream(nil)
			return s
		}
		return stream
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return stream
	}
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	cur := stream.Cursor()
	allKeep := true
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		if !IsDevFact(cf.Value(), cutoffDate) {
			allKeep = false
			break
		}
	}
	if allKeep {
		return stream
	}
	cur = stream.Cursor()
	kept := make([]timeline.Fact, 0, stream.Len())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if IsDevFact(f, cutoffDate) {
			kept = append(kept, f)
		}
	}
	out, err := timeline.NewStream(kept)
	if err != nil {
		s, _ := timeline.NewStream(nil)
		return s
	}
	return out
}

func FilterHoldoutStream(stream *timeline.Stream, cutoffDate timeline.Date) *timeline.Stream {
	if stream == nil || stream.Len() == 0 || cutoffDate.IsZero() {
		if stream == nil {
			s, _ := timeline.NewStream(nil)
			return s
		}
		return stream
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return stream
	}
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	cur := stream.Cursor()
	allKeep := true
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		if valid, _ := IsValidHoldoutFact(cf.Value(), cutoffDate); !valid {
			allKeep = false
			break
		}
	}
	if allKeep {
		return stream
	}
	cur = stream.Cursor()
	kept := make([]timeline.Fact, 0, stream.Len())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if valid, _ := IsValidHoldoutFact(f, cutoffDate); valid {
			kept = append(kept, f)
		}
	}
	out, err := timeline.NewStream(kept)
	if err != nil {
		s, _ := timeline.NewStream(nil)
		return s
	}
	return out
}

func (c *RunConfig) AuthorizeHoldout(sess *HoldoutSession) {
	if c == nil {
		return
	}
	c.allowHoldout = true
	c.holdoutSession = sess
}

func (c *RunConfig) SealHoldout() {
	if c == nil {
		return
	}
	c.allowHoldout = false
	c.holdoutSession = nil
}

func (c RunConfig) HoldoutAuthorized() bool {
	return c.allowHoldout && c.holdoutSession != nil && c.holdoutSession.minted && !c.holdoutSession.closed.Load() && !c.holdoutSession.consumed.Load()
}

func sideOrderRank(s ledger.Side) int {
	switch s {
	case ledger.SideSell:
		return 0
	case ledger.SideBuy:
		return 1
	default:
		return 2 + int(s)
	}
}

func CompareOrderRequests(a, b execution.OrderRequest) int {
	ra, rb := sideOrderRank(a.Side), sideOrderRank(b.Side)
	if ra != rb {
		if ra < rb {
			return -1
		}
		return 1
	}
	if a.Symbol != b.Symbol {
		if a.Symbol < b.Symbol {
			return -1
		}
		return 1
	}
	if a.ClientOrderID != b.ClientOrderID {
		if a.ClientOrderID < b.ClientOrderID {
			return -1
		}
		return 1
	}
	if a.Type != b.Type {
		if a.Type < b.Type {
			return -1
		}
		return 1
	}
	if a.LimitPrice.Ticks() != b.LimitPrice.Ticks() {
		if a.LimitPrice.Ticks() < b.LimitPrice.Ticks() {
			return -1
		}
		return 1
	}
	if a.StopPrice.Ticks() != b.StopPrice.Ticks() {
		if a.StopPrice.Ticks() < b.StopPrice.Ticks() {
			return -1
		}
		return 1
	}
	if a.Qty.Ticks() != b.Qty.Ticks() {
		if a.Qty.Ticks() < b.Qty.Ticks() {
			return -1
		}
		return 1
	}
	if a.TIF != b.TIF {
		if a.TIF < b.TIF {
			return -1
		}
		return 1
	}
	if a.LocateID != b.LocateID {
		if a.LocateID < b.LocateID {
			return -1
		}
		return 1
	}
	return 0
}

type RunConfig struct {
	Mode                execution.Mode
	InitialCash         fixed.Cash
	Costs               instrument.CostSchedule
	IdleCashRateBps     fixed.Bps
	FillDelayBars       int
	MaxParticipationBps fixed.Bps
	AllowShort          bool
	ShortCollateralBps  fixed.Bps
	DefaultBorrowFeeBps fixed.Bps
	ShortMaturityDays   int
	HoldoutStart        timeline.Date
	StopAfterDecision   timeline.DecisionTime
	Accounting          ledger.LotAccounting
	allowHoldout        bool
	holdoutSession      *HoldoutSession
}

type EquityPoint struct {
	Date         timeline.Date
	DecisionTime timeline.DecisionTime
	Equity       fixed.Cash
	Cash         fixed.Cash
	PendingCash  fixed.Cash
}

type RejectedOrder struct {
	DecisionTime  timeline.DecisionTime
	Date          timeline.Date
	ClientOrderID string
	Symbol        string
	Side          ledger.Side
	Reason        string
}

type TradePnL struct {
	EntryDate timeline.Date
	ExitDate  timeline.Date
	Symbol    string
	NetPnL    fixed.Cash
	EntryCost fixed.Notional
	Closed    bool
}

type DecisionRecord struct {
	DecisionTime timeline.DecisionTime
	Orders       []execution.OrderRequest
}

type RunResult struct {
	Mode                  execution.Mode
	FinalLedger           *ledger.Ledger
	EquityCurve           []EquityPoint
	Fills                 []ledger.FillEvent
	FillDecisionTimes     []timeline.DecisionTime
	AllFillsVerifiedRaw   bool
	RejectedOrders        []RejectedOrder
	Decisions             []DecisionRecord
	TradePnLs             []TradePnL
	ConservationErr       error
	Marks                 map[string]fixed.Price
	VerifiedMarks         map[string]bool
	ZeroBasisEntitlements map[string]bool
}

type CausalContext struct {
	decision     timeline.DecisionTime
	date         timeline.Date
	stream       *timeline.Stream
	stepFacts    []timeline.Causal[timeline.Fact]
	led          *ledger.Ledger
	marks        map[string]fixed.Price
	latestBars   map[string]pit.MarketBar
	discIdx      *pit.DisclosureIndex
	fundIdx      *pit.FundamentalIndex
	seriesIdx    *pit.SeriesIndex
	pendingBySym map[string]int
	closed       bool
}

func (c *CausalContext) checkOpen() {
	if c == nil || c.closed {
		panic(ErrContextClosed)
	}
}

func (c *CausalContext) close() {
	c.closed = true
	c.stream = nil
	c.stepFacts = nil
	c.led = nil
	c.marks = nil
	c.latestBars = nil
	c.discIdx = nil
	c.fundIdx = nil
	c.seriesIdx = nil
	c.pendingBySym = nil
}

func (c *CausalContext) DecisionTime() timeline.DecisionTime {
	c.checkOpen()
	return c.decision
}

func (c *CausalContext) Date() timeline.Date {
	c.checkOpen()
	return c.date
}

func (c *CausalContext) Cash() fixed.Cash {
	c.checkOpen()
	return c.led.Cash
}

func (c *CausalContext) PendingCash() (fixed.Cash, error) {
	c.checkOpen()
	return c.led.PendingCash()
}

func (c *CausalContext) PositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if pos := c.led.Positions[symbol]; pos != nil {
		return pos.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) UnlockedPositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	return c.led.UnlockedQty(symbol)
}

func (c *CausalContext) Mark(symbol string) (fixed.Price, bool) {
	c.checkOpen()
	m, ok := c.marks[symbol]
	return m, ok
}

func (c *CausalContext) Equity() (fixed.Cash, error) {
	c.checkOpen()
	return c.led.Equity(c.marks)
}

func (c *CausalContext) Position(symbol string) (ledger.Position, bool) {
	c.checkOpen()
	pos := c.led.Positions[symbol]
	if pos == nil || pos.Qty.IsZero() {
		return ledger.Position{}, false
	}
	var lots []ledger.TaxLot
	if len(pos.Lots) > 0 {
		lots = make([]ledger.TaxLot, len(pos.Lots))
		copy(lots, pos.Lots)
	}
	return ledger.Position{
		Symbol:         pos.Symbol,
		Qty:            pos.Qty,
		LockedQty:      pos.LockedQty,
		Lots:           lots,
		CostBasisTicks: pos.CostBasisTicks,
	}, true
}

func (c *CausalContext) HeldSymbols() []string {
	c.checkOpen()
	if len(c.led.Positions) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.led.Positions))
	for sym, pos := range c.led.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func (c *CausalContext) ShortPositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if sp := c.led.ShortPositions[symbol]; sp != nil {
		return sp.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) ShortHeldSymbols() []string {
	c.checkOpen()
	if len(c.led.ShortPositions) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.led.ShortPositions))
	for sym, sp := range c.led.ShortPositions {
		if sp != nil && !sp.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func (c *CausalContext) HasPendingOrder(symbol string) bool {
	c.checkOpen()
	return c.pendingBySym[symbol] > 0
}

func (c *CausalContext) Ledger() *ledger.Ledger {
	c.checkOpen()
	return c.led.Clone()
}

func (c *CausalContext) StepFacts() []timeline.Causal[timeline.Fact] {
	c.checkOpen()
	return append([]timeline.Causal[timeline.Fact](nil), c.stepFacts...)
}

func (c *CausalContext) Facts() []timeline.Causal[timeline.Fact] {
	c.checkOpen()
	return c.stream.CausalSlice(c.decision)
}

func (c *CausalContext) LatestBar(symbol string) (pit.MarketBar, bool) {
	c.checkOpen()
	b, ok := c.latestBars[symbol]
	return b, ok
}

func (c *CausalContext) ActiveDisclosures() []pit.DisclosureRecord {
	c.checkOpen()
	return c.discIdx.Active()
}

func (c *CausalContext) LatestFundamental(symbol, metric string) (pit.FundamentalRecord, bool) {
	c.checkOpen()
	return c.fundIdx.Latest(symbol, metric)
}

func (c *CausalContext) FundamentalHistory(symbol, metric string) []pit.FundamentalRecord {
	c.checkOpen()
	return c.fundIdx.History(symbol, metric)
}

func (c *CausalContext) LatestSeries(series, symbol string) (pit.SeriesRecord, bool) {
	c.checkOpen()
	return c.seriesIdx.Latest(series, symbol)
}

func (c *CausalContext) SeriesHistory(series, symbol string) []pit.SeriesRecord {
	c.checkOpen()
	return c.seriesIdx.History(series, symbol)
}

type Strategy interface {
	Name() string
	OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error)
}

func invokeOnDecision(strat Strategy, ctx *CausalContext) ([]execution.OrderRequest, error) {
	defer ctx.close()
	return strat.OnDecision(ctx)
}

type pendingOrder struct {
	req                execution.OrderRequest
	submittedAt        timeline.DecisionTime
	submittedDate      timeline.Date
	barsRemaining      int
	missingBarSessions int
	lastCheckedBarDate timeline.Date
	lastGTCSessionDate timeline.Date
	gtcBarsSeen        int
	stopTriggered      bool
}

func adjustQueuedOrdersForSplit(queued []pendingOrder, act ledger.CorpAction, latestBars map[string]pit.MarketBar, led *ledger.Ledger, preLongQtyTicks, preShortQtyTicks int64, dt timeline.DecisionTime, rejected *[]RejectedOrder) ([]pendingOrder, error) {
	kept := queued[:0]
	for _, po := range queued {
		if po.req.Symbol != act.Symbol {
			kept = append(kept, po)
			continue
		}
		effMarket := po.req.Market
		if effMarket == 0 {
			if lb, ok := latestBars[po.req.Symbol]; ok {
				effMarket = lb.Market
			}
		}
		origQtyTicks := po.req.Qty.Ticks()
		newQtyTicks, err := fixed.MulDivTrunc(origQtyTicks, act.Num, act.Den)
		if err != nil {
			return nil, err
		}
		if isKRXMarket(effMarket) {
			newQtyTicks = (newQtyTicks / fixed.Scale) * fixed.Scale
		} else if led != nil {
			if po.req.Side == ledger.SideSell {
				if pos := led.Positions[act.Symbol]; pos != nil && !pos.Qty.IsZero() && newQtyTicks > pos.Qty.Ticks() {
					if po.req.ReduceOnly && origQtyTicks <= preLongQtyTicks {
						newQtyTicks = pos.Qty.Ticks()
					} else if origQtyTicks == preLongQtyTicks && newQtyTicks-pos.Qty.Ticks() < fixed.Scale {
						newQtyTicks = pos.Qty.Ticks()
					}
				}
			} else if po.req.Side == ledger.SideBuy && po.req.ReduceOnly {
				if sp := led.ShortPositions[act.Symbol]; sp != nil && !sp.Qty.IsZero() && newQtyTicks > sp.Qty.Ticks() && origQtyTicks <= preShortQtyTicks {
					newQtyTicks = sp.Qty.Ticks()
				}
			}
		}
		if newQtyTicks <= 0 {
			*rejected = append(*rejected, RejectedOrder{
				DecisionTime:  dt,
				Date:          act.Date,
				ClientOrderID: po.req.ClientOrderID,
				Symbol:        po.req.Symbol,
				Side:          po.req.Side,
				Reason:        "canceled_corp_split_zero_qty",
			})
			continue
		}
		newQty, err := fixed.NewQty(newQtyTicks)
		if err != nil {
			return nil, err
		}
		isBuy := po.req.Side == ledger.SideBuy
		origLimit := po.req.LimitPrice
		origStop := po.req.StopPrice
		po.req.Qty = newQty
		canceled := false
		if !po.req.LimitPrice.IsZero() {
			var scaledLimitTicks int64
			if isBuy {
				scaledLimitTicks, err = fixed.MulDivFloor(po.req.LimitPrice.Ticks(), act.Den, act.Num)
			} else {
				scaledLimitTicks, err = fixed.MulDivCeil(po.req.LimitPrice.Ticks(), act.Den, act.Num)
			}
			if err != nil {
				return nil, err
			}
			if scaledLimitTicks <= 0 {
				canceled = true
			} else {
				scaledLimit, pErr := fixed.NewPrice(scaledLimitTicks)
				if pErr != nil || (isKRXMarket(effMarket) && !instrument.IsOnKRXTickGrid(scaledLimit, effMarket, act.Date)) {
					canceled = true
				} else {
					po.req.LimitPrice = scaledLimit
				}
			}
		}
		if !canceled && !po.stopTriggered && !po.req.StopPrice.IsZero() {
			var scaledStopTicks int64
			if isBuy {
				scaledStopTicks, err = fixed.MulDivCeil(po.req.StopPrice.Ticks(), act.Den, act.Num)
			} else {
				scaledStopTicks, err = fixed.MulDivFloor(po.req.StopPrice.Ticks(), act.Den, act.Num)
			}
			if err != nil {
				return nil, err
			}
			if scaledStopTicks <= 0 {
				canceled = true
			} else {
				scaledStop, pErr := fixed.NewPrice(scaledStopTicks)
				if pErr != nil || (isKRXMarket(effMarket) && !instrument.IsOnKRXTickGrid(scaledStop, effMarket, act.Date)) {
					canceled = true
				} else {
					po.req.StopPrice = scaledStop
				}
			}
		}
		if !canceled && po.req.Type == execution.OrderStopLimit && !po.stopTriggered && !po.req.LimitPrice.IsZero() && !po.req.StopPrice.IsZero() {
			if isBuy && origStop.Ticks() <= origLimit.Ticks() && po.req.StopPrice.Ticks() > po.req.LimitPrice.Ticks() {
				po.req.StopPrice = po.req.LimitPrice
			} else if !isBuy && origStop.Ticks() >= origLimit.Ticks() && po.req.StopPrice.Ticks() < po.req.LimitPrice.Ticks() {
				po.req.StopPrice = po.req.LimitPrice
			}
		}
		if canceled {
			*rejected = append(*rejected, RejectedOrder{
				DecisionTime:  dt,
				Date:          act.Date,
				ClientOrderID: po.req.ClientOrderID,
				Symbol:        po.req.Symbol,
				Side:          po.req.Side,
				Reason:        "canceled_corp_split_off_tick",
			})
			continue
		}
		kept = append(kept, po)
	}
	for i := len(kept); i < len(queued); i++ {
		queued[i] = pendingOrder{}
	}
	return kept, nil
}

type entitlementMarkSpec struct {
	underlying string
	subPrice   fixed.Price
}

type symbolEpisode struct {
	symbol         string
	entryDate      timeline.Date
	exitDate       timeline.Date
	entryCostTicks int64
	netPnLTicks    int64
}

func rootSym(parent map[string]string, sym string) string {
	cur := sym
	for hops := 0; hops <= len(parent); hops++ {
		p, ok := parent[cur]
		if !ok || p == "" || p == cur {
			return cur
		}
		cur = p
	}
	return cur
}

func addChildSym(children map[string][]string, root, child string) {
	if root == "" || child == "" || root == child {
		return
	}
	for _, existing := range children[root] {
		if existing == child {
			return
		}
	}
	children[root] = append(children[root], child)
}

func episodeTotalQtyTicks(led *ledger.Ledger, root string, children []string) int64 {
	var sum int64
	if pos := led.Positions[root]; pos != nil {
		sum += pos.Qty.Ticks()
	}
	if sp := led.ShortPositions[root]; sp != nil {
		sum += sp.Qty.Ticks()
	}
	for _, ch := range children {
		if pos := led.Positions[ch]; pos != nil {
			sum += pos.Qty.Ticks()
		}
		if sp := led.ShortPositions[ch]; sp != nil {
			sum += sp.Qty.Ticks()
		}
	}
	return sum
}

func calcFillNotional(led *ledger.Ledger, symbol string, isBuy bool, price fixed.Price, qty fixed.Qty) (fixed.Notional, error) {
	if isBuy {
		if sp := led.ShortPositions[symbol]; sp != nil && !sp.Qty.IsZero() {
			coverTicks := min(qty.Ticks(), sp.Qty.Ticks())
			coverQty, err := fixed.NewQty(coverTicks)
			if err != nil {
				return fixed.Notional{}, err
			}
			coverNotional, err := fixed.CalcNotionalCeil(price, coverQty)
			if err != nil {
				return fixed.Notional{}, err
			}
			if coverNotional.Ticks() <= 0 {
				return fixed.Notional{}, ledger.ErrZeroNotional
			}
			remTicks := qty.Ticks() - coverTicks
			if remTicks == 0 {
				return coverNotional, nil
			}
			longQty, err := fixed.NewQty(remTicks)
			if err != nil {
				return fixed.Notional{}, err
			}
			longNotional, err := fixed.CalcNotionalCeil(price, longQty)
			if err != nil {
				return fixed.Notional{}, err
			}
			if longNotional.Ticks() <= 0 {
				return fixed.Notional{}, ledger.ErrZeroNotional
			}
			combined, err := fixed.CheckedAdd(coverNotional.Ticks(), longNotional.Ticks())
			if err != nil {
				return fixed.Notional{}, err
			}
			return fixed.NewNotional(combined)
		}
		notional, err := fixed.CalcNotionalCeil(price, qty)
		if err != nil {
			return fixed.Notional{}, err
		}
		if notional.Ticks() <= 0 {
			return fixed.Notional{}, ledger.ErrZeroNotional
		}
		return notional, nil
	}
	var longSellTicks int64
	if pos := led.Positions[symbol]; pos != nil && !pos.Qty.IsZero() {
		longSellTicks = min(qty.Ticks(), pos.Qty.Ticks())
	}
	var longNotionalTicks int64
	if longSellTicks > 0 {
		longSellQty, err := fixed.NewQty(longSellTicks)
		if err != nil {
			return fixed.Notional{}, err
		}
		longNotional, err := fixed.CalcNotionalFloor(price, longSellQty)
		if err != nil {
			return fixed.Notional{}, err
		}
		if longNotional.Ticks() <= 0 {
			return fixed.Notional{}, ledger.ErrZeroNotional
		}
		longNotionalTicks = longNotional.Ticks()
	}
	var shortNotionalTicks int64
	shortOpenTicks := qty.Ticks() - longSellTicks
	if shortOpenTicks > 0 {
		shortQty, err := fixed.NewQty(shortOpenTicks)
		if err != nil {
			return fixed.Notional{}, err
		}
		shortNotional, err := fixed.CalcNotionalFloor(price, shortQty)
		if err != nil {
			return fixed.Notional{}, err
		}
		if shortNotional.Ticks() <= 0 {
			return fixed.Notional{}, ledger.ErrZeroNotional
		}
		shortNotionalTicks = shortNotional.Ticks()
	}
	combined, err := fixed.CheckedAdd(longNotionalTicks, shortNotionalTicks)
	if err != nil {
		return fixed.Notional{}, err
	}
	if combined <= 0 {
		return fixed.Notional{}, ledger.ErrZeroNotional
	}
	return fixed.NewNotional(combined)
}

func episodeMTMTicks(led *ledger.Ledger, marks map[string]fixed.Price, root string, children []string) (int64, error) {
	var total int64
	addSym := func(sym string) error {
		if pos := led.Positions[sym]; pos != nil && !pos.Qty.IsZero() {
			mark, ok := marks[sym]
			if !ok {
				return fmt.Errorf("missing mark for %s", sym)
			}
			val, err := fixed.CalcNotional(mark, pos.Qty)
			if err != nil {
				return err
			}
			total, err = fixed.CheckedAdd(total, val.Ticks())
			if err != nil {
				return err
			}
		}
		if sp := led.ShortPositions[sym]; sp != nil && !sp.Qty.IsZero() {
			mark, ok := marks[sym]
			if !ok {
				return fmt.Errorf("missing mark for short %s", sym)
			}
			val, err := fixed.CalcNotional(mark, sp.Qty)
			if err != nil {
				return err
			}
			total, err = fixed.CheckedSub(total, val.Ticks())
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := addSym(root); err != nil {
		return 0, err
	}
	for _, ch := range children {
		if err := addSym(ch); err != nil {
			return 0, err
		}
	}
	return total, nil
}

func isKRXMarket(m instrument.Market) bool {
	return instrument.IsKRXExchangeMarket(m)
}

func isValidVerifiedCloseMark(bar pit.MarketBar) bool {
	if !bar.VerifiedRaw || bar.IsDelisted || bar.IsHalted || bar.IsVITriggered || bar.Volume.IsZero() {
		return false
	}
	if bar.RawOpen.Ticks() <= 0 || bar.RawHigh.Ticks() <= 0 || bar.RawLow.Ticks() <= 0 || bar.RawClose.Ticks() <= 0 {
		return false
	}
	if bar.RawLow.Ticks() > bar.RawOpen.Ticks() || bar.RawLow.Ticks() > bar.RawClose.Ticks() ||
		bar.RawOpen.Ticks() > bar.RawHigh.Ticks() || bar.RawClose.Ticks() > bar.RawHigh.Ticks() {
		return false
	}
	if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date) {
		return false
	}
	return true
}

func minPrice(a, b fixed.Price) fixed.Price {
	if a.Ticks() <= b.Ticks() {
		return a
	}
	return b
}

func maxPrice(a, b fixed.Price) fixed.Price {
	if a.Ticks() >= b.Ticks() {
		return a
	}
	return b
}

func validateOrderSubmission(ord execution.OrderRequest, seenIDs, delistedSyms map[string]bool, latestBars map[string]pit.MarketBar, allowShort bool) string {
	if ord.ClientOrderID == "" {
		return "empty_client_order_id"
	}
	if seenIDs[ord.ClientOrderID] {
		return "duplicate_client_order_id"
	}
	seenIDs[ord.ClientOrderID] = true
	if ord.Symbol == "" {
		return "empty_symbol"
	}
	if delistedSyms[ord.Symbol] {
		return "delisted"
	}
	if ord.Side != ledger.SideBuy && ord.Side != ledger.SideSell {
		return "invalid_side"
	}
	if ord.Qty.Ticks() <= 0 {
		return "zero_qty"
	}
	effMarket := ord.Market
	if effMarket == 0 {
		if b, ok := latestBars[ord.Symbol]; ok {
			effMarket = b.Market
		}
	}
	if isKRXMarket(effMarket) && ord.Qty.Ticks()%fixed.Scale != 0 {
		return "fractional_krx_qty"
	}
	if ord.TIF != 0 && ord.TIF != execution.TIFDay && ord.TIF != execution.TIFGTC && ord.TIF != execution.TIFMOO && ord.TIF != execution.TIFMOC {
		return "invalid_tif"
	}
	isAuctionTIF := ord.TIF == execution.TIFMOO || ord.TIF == execution.TIFMOC
	switch ord.Type {
	case execution.OrderMarket:
		if !ord.LimitPrice.IsZero() {
			return "market_order_with_limit_price"
		}
		if !ord.StopPrice.IsZero() {
			return "unexpected_stop_price"
		}
	case execution.OrderLimit:
		if isAuctionTIF {
			return "auction_tif_requires_market"
		}
		if ord.LimitPrice.Ticks() <= 0 {
			return "zero_limit_price"
		}
		if !ord.StopPrice.IsZero() {
			return "unexpected_stop_price"
		}
	case execution.OrderStop:
		if isAuctionTIF {
			return "auction_tif_requires_market"
		}
		if ord.StopPrice.Ticks() <= 0 {
			return "zero_stop_price"
		}
		if !ord.LimitPrice.IsZero() {
			return "unexpected_limit_price"
		}
	case execution.OrderStopLimit:
		if isAuctionTIF {
			return "auction_tif_requires_market"
		}
		if ord.StopPrice.Ticks() <= 0 {
			return "zero_stop_price"
		}
		if ord.LimitPrice.Ticks() <= 0 {
			return "zero_limit_price"
		}
	default:
		return "invalid_order_type"
	}
	if ord.ReduceOnly && ord.Side != ledger.SideSell && !allowShort {
		return "reduce_only_buy_forbidden"
	}
	return ""
}

func Run(stream *timeline.Stream, strat Strategy, cfg RunConfig) (*RunResult, error) {
	if err := cfg.Costs.Validate(); err != nil {
		return nil, err
	}
	if cfg.FillDelayBars < 1 {
		return nil, ErrInvalidDelay
	}
	if cfg.MaxParticipationBps.Int64() < 0 || cfg.MaxParticipationBps.Int64() > fixed.BpsDenom {
		return nil, ErrInvalidParticipationCap
	}
	if cfg.ShortMaturityDays < 0 || cfg.ShortMaturityDays > 365 || cfg.ShortCollateralBps.Int64() < 0 || cfg.DefaultBorrowFeeBps.Int64() < 0 {
		return nil, ErrInvalidShortConfig
	}
	effCollateralBps := cfg.ShortCollateralBps
	if cfg.AllowShort && effCollateralBps.Int64() == 0 {
		effCollateralBps = fixed.NewBps(10500)
	}
	effMaturityDays := cfg.ShortMaturityDays
	if cfg.AllowShort && effMaturityDays == 0 {
		effMaturityDays = 90
	}
	effectiveStream := stream
	if cfg.allowHoldout {
		if cfg.HoldoutStart.IsZero() {
			return nil, ErrHoldoutSealed
		}
		if cfg.holdoutSession == nil || !cfg.holdoutSession.minted || cfg.holdoutSession.preregSHA256 == "" || cfg.holdoutSession.hypothesisID == "" {
			return nil, ErrHoldoutSealed
		}
		if cfg.holdoutSession.closed.Load() || !cfg.holdoutSession.consumed.CompareAndSwap(false, true) {
			return nil, ErrHoldoutTokenUsed
		}
		effectiveStream = FilterHoldoutStream(stream, cfg.HoldoutStart)
	} else if !cfg.HoldoutStart.IsZero() {
		effectiveStream = FilterDevStream(stream, cfg.HoldoutStart)
	}

	times := effectiveStream.DecisionTimes()
	led := ledger.New(cfg.InitialCash, cfg.Accounting)
	res := &RunResult{
		Mode:                  cfg.Mode,
		FinalLedger:           led,
		EquityCurve:           make([]EquityPoint, 0, len(times)),
		AllFillsVerifiedRaw:   true,
		Marks:                 make(map[string]fixed.Price),
		VerifiedMarks:         make(map[string]bool),
		ZeroBasisEntitlements: make(map[string]bool),
	}

	latestBars := make(map[string]pit.MarketBar)
	directBarMark := make(map[string]bool)
	delistedSyms := make(map[string]bool)
	seenOrderIDs := make(map[string]bool)
	entitlementSpecs := make(map[string]entitlementMarkSpec)
	discIdx := pit.NewDisclosureIndex()
	fundIdx := pit.NewFundamentalIndex()
	seriesIdx := pit.NewSeriesIndex()

	parentSym := make(map[string]string)
	childrenByRoot := make(map[string][]string)
	activeEpisodes := make(map[string]*symbolEpisode)
	reparentEpisodeTree := func(childSym, targetParentSym string) error {
		if childSym == "" || targetParentSym == "" {
			return nil
		}
		cRoot := rootSym(parentSym, childSym)
		pRoot := rootSym(parentSym, targetParentSym)
		if cRoot == pRoot {
			return nil
		}
		parentSym[cRoot] = pRoot
		addChildSym(childrenByRoot, pRoot, cRoot)
		for _, desc := range childrenByRoot[cRoot] {
			parentSym[desc] = pRoot
			addChildSym(childrenByRoot, pRoot, desc)
		}
		delete(childrenByRoot, cRoot)
		if epChild := activeEpisodes[cRoot]; epChild != nil {
			if epParent := activeEpisodes[pRoot]; epParent != nil {
				var err error
				epParent.netPnLTicks, err = fixed.CheckedAdd(epParent.netPnLTicks, epChild.netPnLTicks)
				if err != nil {
					return err
				}
				epParent.entryCostTicks, err = fixed.CheckedAdd(epParent.entryCostTicks, epChild.entryCostTicks)
				if err != nil {
					return err
				}
				if !epChild.entryDate.IsZero() && (epParent.entryDate.IsZero() || epChild.entryDate.Before(epParent.entryDate)) {
					epParent.entryDate = epChild.entryDate
				}
				if epChild.exitDate.After(epParent.exitDate) {
					epParent.exitDate = epChild.exitDate
				}
			} else {
				epChild.symbol = pRoot
				activeEpisodes[pRoot] = epChild
			}
			delete(activeEpisodes, cRoot)
		}
		return nil
	}

	var queued []pendingOrder
	var stepFactsBuf []timeline.Causal[timeline.Fact]
	var stepBars []pit.MarketBar
	var stepActions []ledger.CorpAction
	barsBySym := make(map[string][]pit.MarketBar)
	pendingBySym := make(map[string]int)

	cur := effectiveStream.Cursor()
	var prevAcctDate timeline.Date
	var lastCtxDate timeline.Date
	missingBarLimit := max(MaxMissingBarSessions, cfg.FillDelayBars+4)

	for _, dt := range times {
		if cfg.StopAfterDecision.Micros() > 0 && dt.Micros() > cfg.StopAfterDecision.Micros() {
			break
		}
		stepFactsBuf = stepFactsBuf[:0]
		stepBars = stepBars[:0]
		stepActions = stepActions[:0]
		var explicitDate timeline.Date

		for {
			cf, ok := cur.NextAt(dt)
			if !ok {
				break
			}
			stepFactsBuf = append(stepFactsBuf, cf)
			f := cf.Value()
			switch f.Kind {
			case timeline.FactBar:
				if bar, ok := f.Payload.(pit.MarketBar); ok {
					stepBars = append(stepBars, bar)
					latestBars[bar.Symbol] = bar
					if bar.IsDelisted {
						delistedSyms[bar.Symbol] = true
					}
					if bar.Date.After(explicitDate) {
						explicitDate = bar.Date
					}
				}
			case timeline.FactDisclosure:
				if disc, ok := f.Payload.(pit.DisclosureRecord); ok {
					if err := discIdx.Add(disc); err != nil {
						return nil, err
					}
				}
			case timeline.FactCorpAction:
				if act, ok := f.Payload.(ledger.CorpAction); ok {
					stepActions = append(stepActions, act)
					if act.Date.After(explicitDate) {
						explicitDate = act.Date
					}
				}
			case timeline.FactFundamental:
				rec, ok := f.Payload.(pit.FundamentalRecord)
				if !ok {
					return nil, fmt.Errorf("%w: FactFundamental got %T", ErrInvalidFactPayload, f.Payload)
				}
				if f.Symbol == "" || rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
					return nil, fmt.Errorf("%w: FactFundamental metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
				}
				if err := fundIdx.Add(rec); err != nil {
					return nil, err
				}
			case timeline.FactSeries:
				rec, ok := f.Payload.(pit.SeriesRecord)
				if !ok {
					return nil, fmt.Errorf("%w: FactSeries got %T", ErrInvalidFactPayload, f.Payload)
				}
				if rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
					return nil, fmt.Errorf("%w: FactSeries metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
				}
				if err := seriesIdx.Add(rec); err != nil {
					return nil, err
				}
			}
		}

		ctxDate := explicitDate
		if ctxDate.IsZero() {
			ctxDate = timeline.DateFromKSTMicros(dt.Micros())
		}

		acctDate := prevAcctDate
		if !explicitDate.IsZero() {
			if acctDate.IsZero() || explicitDate.After(acctDate) {
				acctDate = explicitDate
			}
		} else {
			kstDay := timeline.DateFromKSTMicros(dt.Micros())
			candAcct := kstDay
			if dt.Micros() < kstDay.KSTMarketOpenMicros() {
				candAcct = kstDay.AddDays(-1)
			}
			if acctDate.IsZero() {
				if !cfg.HoldoutStart.IsZero() && cfg.allowHoldout && candAcct.Before(cfg.HoldoutStart) {
					candAcct = cfg.HoldoutStart
				}
				acctDate = candAcct
			} else if candAcct.After(acctDate) {
				acctDate = candAcct
			}
		}

		if !prevAcctDate.IsZero() && acctDate.After(prevAcctDate) {
			days := acctDate.DaysSince(prevAcctDate)
			if err := led.AccrueIdleCashInterestWithMarks(res.Marks, cfg.IdleCashRateBps, days); err != nil {
				return nil, err
			}
			if err := led.AccrueShortBorrowFees(res.Marks, days); err != nil {
				return nil, err
			}
		}
		if err := led.SettlePending(acctDate); err != nil {
			return nil, err
		}

		for _, act := range stepActions {
			beforeCash := led.Cash
			beforeDiv := led.DividendsEarned
			beforeDivComp := led.DivCompPaid
			hadSymbolPos := false
			var preLongQtyTicks, preShortQtyTicks int64
			if pos := led.Positions[act.Symbol]; pos != nil && !pos.Qty.IsZero() {
				hadSymbolPos = true
				preLongQtyTicks = pos.Qty.Ticks()
			}
			if sp := led.ShortPositions[act.Symbol]; sp != nil && !sp.Qty.IsZero() {
				hadSymbolPos = true
				preShortQtyTicks = sp.Qty.Ticks()
			}
			hadEntPos := false
			if act.EntitlementSymbol != "" {
				if pos := led.Positions[act.EntitlementSymbol]; pos != nil && !pos.Qty.IsZero() {
					hadEntPos = true
				}
			}
			if err := led.ApplyCorpAction(act); err != nil {
				return nil, err
			}
			switch act.Kind {
			case ledger.CorpCashDividend:
				if hadSymbolPos {
					deltaDiv, err := fixed.CheckedSub(led.DividendsEarned.Ticks(), beforeDiv.Ticks())
					if err != nil {
						return nil, err
					}
					deltaDivComp, err := fixed.CheckedSub(led.DivCompPaid.Ticks(), beforeDivComp.Ticks())
					if err != nil {
						return nil, err
					}
					netDiv, err := fixed.CheckedSub(deltaDiv, deltaDivComp)
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, netDiv)
						if err != nil {
							return nil, err
						}
					}
				}
			case ledger.CorpSplit:
				if act.Num != act.Den && act.Num > 0 && act.Den > 0 {
					delete(res.VerifiedMarks, act.Symbol)
					if oldMark, ok := res.Marks[act.Symbol]; ok && oldMark.Ticks() > 0 {
						scaledTicks, err := fixed.MulDivTrunc(oldMark.Ticks(), act.Den, act.Num)
						if err != nil {
							return nil, err
						}
						if scaledTicks == 0 {
							scaledTicks = 1
						}
						scaledMark, err := fixed.NewPrice(scaledTicks)
						if err != nil {
							return nil, err
						}
						res.Marks[act.Symbol] = scaledMark
					}
					for entSym, spec := range entitlementSpecs {
						if spec.underlying != act.Symbol {
							continue
						}
						delete(res.VerifiedMarks, entSym)
						if !spec.subPrice.IsZero() {
							scaledSubTicks, err := fixed.MulDivCeil(spec.subPrice.Ticks(), act.Den, act.Num)
							if err != nil {
								return nil, err
							}
							scaledSub, err := fixed.NewPrice(scaledSubTicks)
							if err != nil {
								return nil, err
							}
							spec.subPrice = scaledSub
							entitlementSpecs[entSym] = spec
						}
					}
					if len(queued) > 0 {
						var adjErr error
						queued, adjErr = adjustQueuedOrdersForSplit(queued, act, latestBars, led, preLongQtyTicks, preShortQtyTicks, dt, &res.RejectedOrders)
						if adjErr != nil {
							return nil, adjErr
						}
					}
				}
				if hadSymbolPos {
					deltaCash, err := fixed.CheckedSub(led.Cash.Ticks(), beforeCash.Ticks())
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, deltaCash)
						if err != nil {
							return nil, err
						}
					}
				}
			case ledger.CorpRightsEntitlement:
				if act.EntitlementSymbol != "" && act.Symbol != "" {
					if hadSymbolPos {
						if err := reparentEpisodeTree(act.EntitlementSymbol, act.Symbol); err != nil {
							return nil, err
						}
					}
					entitlementSpecs[act.EntitlementSymbol] = entitlementMarkSpec{
						underlying: act.Symbol,
						subPrice:   act.CashPerShare,
					}
				}
			case ledger.CorpRightsExercise:
				if hadEntPos {
					outflow, err := fixed.CheckedSub(beforeCash.Ticks(), led.Cash.Ticks())
					if err != nil {
						return nil, err
					}
					if err := reparentEpisodeTree(act.EntitlementSymbol, act.Symbol); err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					ep := activeEpisodes[r]
					if ep == nil {
						ep = &symbolEpisode{
							symbol:    r,
							entryDate: ctxDate,
						}
						activeEpisodes[r] = ep
					}
					ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
					if err != nil {
						return nil, err
					}
					ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, outflow)
					if err != nil {
						return nil, err
					}
					if led.Positions[act.EntitlementSymbol] == nil {
						delete(res.Marks, act.EntitlementSymbol)
						delete(res.VerifiedMarks, act.EntitlementSymbol)
						delete(res.ZeroBasisEntitlements, act.EntitlementSymbol)
						delete(directBarMark, act.EntitlementSymbol)
					}
					if pos := led.Positions[act.Symbol]; pos != nil && !pos.Qty.IsZero() {
						if _, hasMark := res.Marks[act.Symbol]; !hasMark {
							provMark := act.CashPerShare
							if provMark.Ticks() <= 0 && pos.CostBasisTicks > 0 {
								if avgTicks, avgErr := fixed.MulDivTrunc(pos.CostBasisTicks, fixed.Scale, pos.Qty.Ticks()); avgErr == nil && avgTicks >= 0 {
									provMark, _ = fixed.NewPrice(avgTicks)
								}
							}
							if provMark.Ticks() < 0 {
								provMark = fixed.Price{}
							}
							res.Marks[act.Symbol] = provMark
							delete(res.VerifiedMarks, act.Symbol)
						}
					}
				}
			case ledger.CorpDelist:
				delistedSyms[act.Symbol] = true
				if hadSymbolPos {
					deltaCash, err := fixed.CheckedSub(led.Cash.Ticks(), beforeCash.Ticks())
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, deltaCash)
						if err != nil {
							return nil, err
						}
					}
				}
				delete(res.Marks, act.Symbol)
				delete(res.VerifiedMarks, act.Symbol)
				delete(res.ZeroBasisEntitlements, act.Symbol)
				delete(directBarMark, act.Symbol)
			case ledger.CorpTenderProRata, ledger.CorpAppraisalSettle:
				if hadSymbolPos {
					deltaCash, err := fixed.CheckedSub(led.Cash.Ticks(), beforeCash.Ticks())
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, deltaCash)
						if err != nil {
							return nil, err
						}
					}
				}
			case ledger.CorpSpinOff:
				if hadSymbolPos {
					if err := reparentEpisodeTree(act.EntitlementSymbol, act.Symbol); err != nil {
						return nil, err
					}
				}
				delete(res.VerifiedMarks, act.Symbol)
				if cPos := led.Positions[act.EntitlementSymbol]; cPos != nil && !cPos.Qty.IsZero() {
					if _, hasMark := res.Marks[act.EntitlementSymbol]; !hasMark {
						provMark := fixed.Price{}
						if cPos.CostBasisTicks > 0 {
							if avgTicks, avgErr := fixed.MulDivTrunc(cPos.CostBasisTicks, fixed.Scale, cPos.Qty.Ticks()); avgErr == nil && avgTicks >= 0 {
								if pm, pmErr := fixed.NewPrice(avgTicks); pmErr == nil {
									provMark = pm
								}
							}
						}
						res.Marks[act.EntitlementSymbol] = provMark
					}
					delete(res.VerifiedMarks, act.EntitlementSymbol)
				}
			}
		}

		var preCloseMarks map[string]fixed.Price
		var openMarks map[string]fixed.Price
		if (len(queued) > 0 || len(led.ShortPositions) > 0) && len(stepBars) > 0 {
			preCloseMarks = make(map[string]fixed.Price, len(res.Marks))
			openMarks = make(map[string]fixed.Price, len(res.Marks)+len(stepBars))
			for k, v := range res.Marks {
				preCloseMarks[k] = v
				openMarks[k] = v
			}
			for _, b := range stepBars {
				if !delistedSyms[b.Symbol] && b.RawOpen.Ticks() > 0 {
					if isValidVerifiedCloseMark(b) {
						openMarks[b.Symbol] = b.RawOpen
					} else if prev, ok := openMarks[b.Symbol]; ok {
						openMarks[b.Symbol] = minPrice(prev, b.RawOpen)
					} else if !b.IsHalted && !b.IsVITriggered {
						openMarks[b.Symbol] = b.RawOpen
					}
				}
			}
		}

		for _, bar := range stepBars {
			if !delistedSyms[bar.Symbol] && isValidVerifiedCloseMark(bar) {
				res.Marks[bar.Symbol] = bar.RawClose
				res.VerifiedMarks[bar.Symbol] = true
				directBarMark[bar.Symbol] = true
				delete(res.ZeroBasisEntitlements, bar.Symbol)
			} else {
				delete(res.VerifiedMarks, bar.Symbol)
				_, hasExistingMark := res.Marks[bar.Symbol]
				if !hasExistingMark && bar.RawClose.Ticks() > 0 && (!delistedSyms[bar.Symbol] || led.Positions[bar.Symbol] != nil) {
					res.Marks[bar.Symbol] = bar.RawClose
					directBarMark[bar.Symbol] = true
					delete(res.ZeroBasisEntitlements, bar.Symbol)
				}
			}
		}

		if len(entitlementSpecs) > 0 {
			for entSym, pos := range led.Positions {
				if pos == nil || pos.Qty.IsZero() || directBarMark[entSym] {
					continue
				}
				spec, ok := entitlementSpecs[entSym]
				if !ok {
					continue
				}
				if spec.subPrice.IsZero() {
					zeroMark, err := fixed.NewPrice(0)
					if err != nil {
						return nil, err
					}
					res.Marks[entSym] = zeroMark
					res.ZeroBasisEntitlements[entSym] = true
					delete(res.VerifiedMarks, entSym)
				} else if uMark, hasUnder := res.Marks[spec.underlying]; hasUnder {
					intrTicks := max(int64(0), uMark.Ticks()-spec.subPrice.Ticks())
					intrMark, err := fixed.NewPrice(intrTicks)
					if err != nil {
						return nil, err
					}
					res.Marks[entSym] = intrMark
					if res.VerifiedMarks[spec.underlying] {
						res.VerifiedMarks[entSym] = true
					} else {
						delete(res.VerifiedMarks, entSym)
					}
					delete(res.ZeroBasisEntitlements, entSym)
				} else {
					delete(res.VerifiedMarks, entSym)
				}
			}
		}

		if len(queued) > 0 || len(led.ShortPositions) > 0 {
			for k := range barsBySym {
				barsBySym[k] = barsBySym[k][:0]
			}
			for _, b := range stepBars {
				barsBySym[b.Symbol] = append(barsBySym[b.Symbol], b)
			}
		}

		type barCapKey struct {
			sym string
			idx int
		}
		barFilledQtyTicks := make(map[barCapKey]int64)

		if len(led.ShortPositions) > 0 {
			shortSyms := make([]string, 0, len(led.ShortPositions))
			for sym := range led.ShortPositions {
				shortSyms = append(shortSyms, sym)
			}
			sort.Strings(shortSyms)
			for _, sym := range shortSyms {
				symBars := barsBySym[sym]
				if len(symBars) == 0 {
					continue
				}
				for barIdx, bar := range symBars {
					expQty, expErr := led.ExpiredShortQty(sym, acctDate)
					if expErr != nil {
						return nil, expErr
					}
					if expQty.IsZero() {
						break
					}
					if bar.RawOpen.Ticks() <= 0 || !bar.VerifiedRaw || pit.CheckKRXBarHygiene(bar, true) != pit.HygieneOK {
						continue
					}
					coverQty := expQty
					capKey := barCapKey{sym: sym, idx: barIdx}
					if cfg.MaxParticipationBps.Int64() > 0 {
						capTicks, capErr := fixed.MulDivFloor(bar.Volume.Ticks(), cfg.MaxParticipationBps.Int64(), fixed.BpsDenom)
						if capErr != nil {
							return nil, capErr
						}
						if isKRXMarket(bar.Market) {
							capTicks = (capTicks / fixed.Scale) * fixed.Scale
						}
						availCap := capTicks - barFilledQtyTicks[capKey]
						if availCap <= 0 {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: fmt.Sprintf("auto-cover:%s:%s", sym, bar.Date.ISO()),
								Symbol:        sym,
								Side:          ledger.SideBuy,
								Reason:        "participation_cap_exceeded",
							})
							continue
						}
						if coverQty.Ticks() > availCap {
							cq, cqErr := fixed.NewQty(availCap)
							if cqErr != nil {
								return nil, cqErr
							}
							coverQty = cq
						}
					}
					effSlipBps := cfg.Costs.SlippageBps
					if bar.Session == instrument.SessionNXTPre || bar.Session == instrument.SessionNXTAfter {
						sumSlip, slipErr := fixed.CheckedAdd(effSlipBps.Int64(), cfg.Costs.NXTSlippageExtraBps.Int64())
						if slipErr != nil {
							return nil, slipErr
						}
						effSlipBps = fixed.NewBps(sumSlip)
					}
					fillPrice, err := fixed.ApplySlippage(bar.RawOpen, effSlipBps, true)
					if err != nil {
						return nil, err
					}
					notional, err := fixed.CalcNotionalCeil(fillPrice, coverQty)
					if err != nil {
						return nil, err
					}
					if notional.Ticks() <= 0 {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: fmt.Sprintf("auto-cover:%s:%s", sym, bar.Date.ISO()),
							Symbol:        sym,
							Side:          ledger.SideBuy,
							Reason:        ledger.ErrZeroNotional.Error(),
						})
						continue
					}
					fee, err := notional.FeeCeil(cfg.Costs.BuyFeeBps)
					if err != nil {
						return nil, err
					}
					zeroTax, _ := fixed.NewNotional(0)
					ev := ledger.FillEvent{
						Date:       bar.Date,
						SettleDate: bar.Date,
						Symbol:     sym,
						Side:       ledger.SideBuy,
						Qty:        coverQty,
						Price:      fillPrice,
						Fee:        fee,
						Tax:        zeroTax,
					}
					if err := led.ApplyFill(ev); err != nil {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: fmt.Sprintf("auto-cover:%s:%s", sym, bar.Date.ISO()),
							Symbol:        sym,
							Side:          ledger.SideBuy,
							Reason:        err.Error(),
						})
						continue
					}
					barFilledQtyTicks[capKey] += coverQty.Ticks()
					res.Fills = append(res.Fills, ev)
					res.FillDecisionTimes = append(res.FillDecisionTimes, dt)
					res.AllFillsVerifiedRaw = res.AllFillsVerifiedRaw && bar.VerifiedRaw
					r := rootSym(parentSym, sym)
					if ep := activeEpisodes[r]; ep != nil {
						outflow, err := fixed.CheckedAdd(notional.Ticks(), fee.Ticks())
						if err != nil {
							return nil, err
						}
						ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
						if err != nil {
							return nil, err
						}
						ep.exitDate = bar.Date
					}
				}
			}
		}

		if len(queued) > 0 {
			nextQueued := queued[:0]
			for _, po := range queued {
				symBars := barsBySym[po.req.Symbol]
				hasBar := len(symBars) > 0
				if delistedSyms[po.req.Symbol] {
					rejDate := ctxDate
					if hasBar {
						rejDate = symBars[0].Date
					}
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          rejDate,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        "delisted",
					})
					continue
				}
				if !hasBar {
					ordMarket := po.req.Market
					if ordMarket == 0 {
						if lb, ok := latestBars[po.req.Symbol]; ok {
							ordMarket = lb.Market
						}
					}
					hasEligibleSessionBar := false
					for _, sb := range stepBars {
						if BarOpenMicros(sb) <= po.submittedAt.Micros() {
							continue
						}
						if ordMarket == 0 {
							if sb.Symbol == po.req.Symbol {
								hasEligibleSessionBar = true
								break
							}
							continue
						}
						if sb.Market == ordMarket {
							hasEligibleSessionBar = true
							break
						}
					}
					if hasEligibleSessionBar && ctxDate.After(po.lastCheckedBarDate) {
						po.lastCheckedBarDate = ctxDate
						po.missingBarSessions++
						if po.missingBarSessions >= missingBarLimit {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          ctxDate,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "expired_missing_bar",
							})
							continue
						}
					}
					nextQueued = append(nextQueued, po)
					continue
				}
				barIdx := -1
				for i, cand := range symBars {
					if BarOpenMicros(cand) > po.submittedAt.Micros() {
						barIdx = i
						break
					}
				}
				if barIdx < 0 {
					nextQueued = append(nextQueued, po)
					continue
				}
				bar := symBars[barIdx]
				capKey := barCapKey{sym: bar.Symbol, idx: barIdx}
				po.missingBarSessions = 0
				po.lastCheckedBarDate = bar.Date
				po.barsRemaining--
				if po.barsRemaining > 0 {
					nextQueued = append(nextQueued, po)
					continue
				}
				if isKRXMarket(bar.Market) && po.req.Qty.Ticks()%fixed.Scale != 0 {
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          bar.Date,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        "fractional_krx_qty",
					})
					continue
				}
				if po.req.ReduceOnly {
					if po.req.Side == ledger.SideSell {
						pos := led.Positions[po.req.Symbol]
						if pos == nil || pos.Qty.IsZero() {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "reduce_only_no_position",
							})
							continue
						}
						if po.req.Qty.Ticks() > pos.Qty.Ticks() {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "reduce_only_exceeds_position",
							})
							continue
						}
						if pos.LockedQty.Ticks() > 0 && po.req.Qty.Ticks() > led.UnlockedQty(po.req.Symbol).Ticks() {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "shares_locked",
							})
							continue
						}
					} else if po.req.Side == ledger.SideBuy && cfg.AllowShort {
						sp := led.ShortPositions[po.req.Symbol]
						if sp == nil || sp.Qty.IsZero() {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "reduce_only_no_short",
							})
							continue
						}
						if po.req.Qty.Ticks() > sp.Qty.Ticks() {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "reduce_only_exceeds_short",
							})
							continue
						}
					} else {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "reduce_only_buy_forbidden",
						})
						continue
					}
				}

				isBuy := po.req.Side == ledger.SideBuy
				hyg := pit.CheckKRXBarHygiene(bar, isBuy)
				if hyg != pit.HygieneOK {
					if (po.req.Type == execution.OrderLimit || po.req.Type == execution.OrderStop || po.req.Type == execution.OrderStopLimit) &&
						po.req.TIF == execution.TIFGTC &&
						(hyg == pit.HygieneHalted || hyg == pit.HygieneVIHalt || hyg == pit.HygieneLimitUpLock || hyg == pit.HygieneLimitDownLock) {
						if isKRXMarket(bar.Market) {
							if (po.req.Type == execution.OrderLimit || po.req.Type == execution.OrderStopLimit) &&
								!instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
								res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
									DecisionTime:  dt,
									Date:          bar.Date,
									ClientOrderID: po.req.ClientOrderID,
									Symbol:        po.req.Symbol,
									Side:          po.req.Side,
									Reason:        "limit_price_off_tick_grid",
								})
								continue
							}
							if (po.req.Type == execution.OrderStop || (po.req.Type == execution.OrderStopLimit && !po.stopTriggered)) &&
								!instrument.IsOnKRXTickGrid(po.req.StopPrice, bar.Market, bar.Date) {
								res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
									DecisionTime:  dt,
									Date:          bar.Date,
									ClientOrderID: po.req.ClientOrderID,
									Symbol:        po.req.Symbol,
									Side:          po.req.Side,
									Reason:        "stop_price_off_tick_grid",
								})
								continue
							}
						}
						if bar.Date.After(po.lastGTCSessionDate) {
							po.lastGTCSessionDate = bar.Date
							po.gtcBarsSeen++
						}
						if po.gtcBarsSeen >= MaxGTCSessions {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "expired_gtc_ttl",
							})
							continue
						}
						po.barsRemaining = 1
						nextQueued = append(nextQueued, po)
						continue
					}
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          bar.Date,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        hyg.String(),
					})
					continue
				}

				if (po.req.TIF == execution.TIFMOO || po.req.TIF == execution.TIFMOC) && bar.Session != instrument.SessionRegular {
					po.barsRemaining = 1
					nextQueued = append(nextQueued, po)
					continue
				}

				effSlipBps := cfg.Costs.SlippageBps
				if bar.Session == instrument.SessionNXTPre || bar.Session == instrument.SessionNXTAfter {
					sumSlip, slipErr := fixed.CheckedAdd(effSlipBps.Int64(), cfg.Costs.NXTSlippageExtraBps.Int64())
					if slipErr != nil {
						return nil, slipErr
					}
					effSlipBps = fixed.NewBps(sumSlip)
				}

				requeueGTC := func(notFilledReason string) {
					if po.req.TIF == execution.TIFGTC {
						if bar.Date.After(po.lastGTCSessionDate) {
							po.lastGTCSessionDate = bar.Date
							po.gtcBarsSeen++
						}
						if po.gtcBarsSeen >= MaxGTCSessions {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "expired_gtc_ttl",
							})
							return
						}
						po.barsRemaining = 1
						nextQueued = append(nextQueued, po)
						return
					}
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          bar.Date,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        notFilledReason,
					})
				}

				var fillPrice fixed.Price
				var uptickBasePx fixed.Price
				var err error
				switch po.req.Type {
				case execution.OrderLimit:
					if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "limit_price_off_tick_grid",
						})
						continue
					}
					reachable := false
					if isBuy {
						reachable = bar.RawLow.Ticks() <= po.req.LimitPrice.Ticks()
					} else {
						reachable = bar.RawHigh.Ticks() >= po.req.LimitPrice.Ticks()
					}
					if !reachable {
						requeueGTC("limit_not_reached")
						continue
					}
					if isBuy {
						rawBase := minPrice(bar.RawOpen, po.req.LimitPrice)
						uptickBasePx = rawBase
						slipped, slipErr := fixed.ApplySlippage(rawBase, effSlipBps, true)
						if slipErr != nil {
							return nil, slipErr
						}
						fillPrice = minPrice(slipped, po.req.LimitPrice)
					} else {
						rawBase := maxPrice(bar.RawOpen, po.req.LimitPrice)
						uptickBasePx = rawBase
						slipped, slipErr := fixed.ApplySlippage(rawBase, effSlipBps, false)
						if slipErr != nil {
							return nil, slipErr
						}
						fillPrice = maxPrice(slipped, po.req.LimitPrice)
					}
				case execution.OrderStop:
					if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(po.req.StopPrice, bar.Market, bar.Date) {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "stop_price_off_tick_grid",
						})
						continue
					}
					triggered := false
					var rawBase fixed.Price
					if isBuy {
						triggered = bar.RawHigh.Ticks() >= po.req.StopPrice.Ticks()
						rawBase = maxPrice(bar.RawOpen, po.req.StopPrice)
					} else {
						triggered = bar.RawLow.Ticks() <= po.req.StopPrice.Ticks()
						rawBase = minPrice(bar.RawOpen, po.req.StopPrice)
					}
					if !triggered {
						requeueGTC("stop_not_triggered")
						continue
					}
					uptickBasePx = rawBase
					fillPrice, err = fixed.ApplySlippage(rawBase, effSlipBps, isBuy)
					if err != nil {
						return nil, err
					}
				case execution.OrderStopLimit:
					if isKRXMarket(bar.Market) {
						if !po.stopTriggered && !instrument.IsOnKRXTickGrid(po.req.StopPrice, bar.Market, bar.Date) {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "stop_price_off_tick_grid",
							})
							continue
						}
						if !instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "limit_price_off_tick_grid",
							})
							continue
						}
					}
					var rawBase fixed.Price
					fillable := false
					if po.stopTriggered {
						if isBuy {
							rawBase = minPrice(bar.RawOpen, po.req.LimitPrice)
							fillable = bar.RawLow.Ticks() <= po.req.LimitPrice.Ticks()
						} else {
							rawBase = maxPrice(bar.RawOpen, po.req.LimitPrice)
							fillable = bar.RawHigh.Ticks() >= po.req.LimitPrice.Ticks()
						}
					} else if isBuy {
						if bar.RawHigh.Ticks() >= po.req.StopPrice.Ticks() {
							po.stopTriggered = true
							rawBase = maxPrice(bar.RawOpen, po.req.StopPrice)
							fillable = rawBase.Ticks() <= po.req.LimitPrice.Ticks()
						}
					} else {
						if bar.RawLow.Ticks() <= po.req.StopPrice.Ticks() {
							po.stopTriggered = true
							rawBase = minPrice(bar.RawOpen, po.req.StopPrice)
							fillable = rawBase.Ticks() >= po.req.LimitPrice.Ticks()
						}
					}
					if !fillable {
						requeueGTC("stop_limit_not_filled")
						continue
					}
					uptickBasePx = rawBase
					slipped, slipErr := fixed.ApplySlippage(rawBase, effSlipBps, isBuy)
					if slipErr != nil {
						return nil, slipErr
					}
					if isBuy {
						fillPrice = minPrice(slipped, po.req.LimitPrice)
					} else {
						fillPrice = maxPrice(slipped, po.req.LimitPrice)
					}
				default:
					basePx := bar.RawOpen
					if po.req.TIF == execution.TIFMOC {
						basePx = bar.RawClose
					}
					uptickBasePx = basePx
					fillPrice, err = fixed.ApplySlippage(basePx, effSlipBps, isBuy)
					if err != nil {
						return nil, err
					}
				}

				execQty := po.req.Qty
				partialFill := false
				if cfg.MaxParticipationBps.Int64() > 0 {
					capTicks, capErr := fixed.MulDivFloor(bar.Volume.Ticks(), cfg.MaxParticipationBps.Int64(), fixed.BpsDenom)
					if capErr != nil {
						return nil, capErr
					}
					if isKRXMarket(bar.Market) {
						capTicks = (capTicks / fixed.Scale) * fixed.Scale
					}
					availCap := capTicks - barFilledQtyTicks[capKey]
					if availCap <= 0 {
						requeueGTC("participation_cap_exceeded")
						continue
					}
					if execQty.Ticks() > availCap {
						eq, eqErr := fixed.NewQty(availCap)
						if eqErr != nil {
							return nil, eqErr
						}
						execQty = eq
						partialFill = true
					}
				}

				var longQtyTicks int64
				if lp := led.Positions[po.req.Symbol]; lp != nil {
					if !isBuy && lp.LockedQty.Ticks() > 0 && execQty.Ticks() > led.UnlockedQty(po.req.Symbol).Ticks() {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "shares_locked",
						})
						continue
					}
					longQtyTicks = lp.Qty.Ticks()
				}
				opensShort := !isBuy && execQty.Ticks() > longQtyTicks
				if opensShort {
					if !cfg.AllowShort {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "short_disabled",
						})
						continue
					}
					if po.req.LocateID == "" {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "locate_required",
						})
						continue
					}
					if isKRXMarket(bar.Market) {
						refPrevClose := bar.PrevClose
						if refPrevClose.IsZero() && preCloseMarks != nil {
							refPrevClose = preCloseMarks[bar.Symbol]
						}
						if refPrevClose.IsZero() || uptickBasePx.Ticks() < refPrevClose.Ticks() {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "uptick_rule_violation",
							})
							continue
						}
					}
				}

				notional, err := calcFillNotional(led, po.req.Symbol, isBuy, fillPrice, execQty)
				if err != nil {
					if errors.Is(err, ledger.ErrZeroNotional) {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        err.Error(),
						})
						continue
					}
					return nil, err
				}
				feeBps := cfg.Costs.SellFeeBps
				if isBuy {
					feeBps = cfg.Costs.BuyFeeBps
				}
				fee, err := notional.FeeCeil(feeBps)
				if err != nil {
					return nil, err
				}
				settleDate := bar.Date
				if !isBuy && longQtyTicks > 0 {
					if bar.Market == instrument.MarketUS {
						settleDate = instrument.AddNYSETradingDays(bar.Date, 1)
					} else {
						settleDate = instrument.AddKRXTradingDays(bar.Date, 2)
					}
				}
				tax, _ := fixed.NewNotional(0)
				if !isBuy {
					tax, err = notional.FeeCeil(cfg.Costs.SellTaxBpsForMarket(bar.Market, settleDate))
					if err != nil {
						return nil, err
					}
				}
				ev := ledger.FillEvent{
					Date:         bar.Date,
					SettleDate:   settleDate,
					Symbol:       po.req.Symbol,
					Side:         po.req.Side,
					Qty:          execQty,
					Price:        fillPrice,
					Fee:          fee,
					Tax:          tax,
					AllowShort:   opensShort && cfg.AllowShort,
					LocateID:     po.req.LocateID,
					BorrowFeeBps: cfg.DefaultBorrowFeeBps,
					MaturityDays: effMaturityDays,
				}
				if opensShort {
					simLed := led.Clone()
					if err := simLed.ApplyFill(ev); err != nil {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        err.Error(),
						})
						continue
					}
					baseMarks := res.Marks
					if po.req.TIF != execution.TIFMOC && openMarks != nil {
						baseMarks = openMarks
					}
					collMarks := make(map[string]fixed.Price, len(baseMarks)+1)
					for k, v := range baseMarks {
						collMarks[k] = v
					}
					collMarks[po.req.Symbol] = fillPrice
					eqAfter, eqErr := simLed.Equity(collMarks)
					if eqErr != nil {
						return nil, eqErr
					}
					reqColl, colErr := simLed.ShortCollateralRequired(collMarks, effCollateralBps)
					if colErr != nil {
						return nil, colErr
					}
					if eqAfter.Ticks() < reqColl.Ticks() {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        ledger.ErrInsufficientMargin.Error(),
						})
						continue
					}
				}
				if err := led.ApplyFill(ev); err != nil {
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          bar.Date,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        err.Error(),
					})
					continue
				}
				barFilledQtyTicks[capKey] += execQty.Ticks()
				res.Fills = append(res.Fills, ev)
				res.FillDecisionTimes = append(res.FillDecisionTimes, dt)
				res.AllFillsVerifiedRaw = res.AllFillsVerifiedRaw && bar.VerifiedRaw
				if partialFill {
					remTicks := po.req.Qty.Ticks() - execQty.Ticks()
					if po.req.TIF == execution.TIFGTC && remTicks > 0 {
						remQty, rqErr := fixed.NewQty(remTicks)
						if rqErr != nil {
							return nil, rqErr
						}
						po.req.Qty = remQty
						if bar.Date.After(po.lastGTCSessionDate) {
							po.lastGTCSessionDate = bar.Date
							po.gtcBarsSeen++
						}
						if po.gtcBarsSeen >= MaxGTCSessions {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "expired_gtc_ttl",
							})
						} else {
							po.barsRemaining = 1
							nextQueued = append(nextQueued, po)
						}
					} else {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "partial_fill_participation_cap",
						})
					}
				}

				r := rootSym(parentSym, po.req.Symbol)
				totalCost, err := fixed.CheckedAdd(fee.Ticks(), tax.Ticks())
				if err != nil {
					return nil, err
				}
				if isBuy {
					ep := activeEpisodes[r]
					if ep == nil {
						ep = &symbolEpisode{
							symbol:    r,
							entryDate: bar.Date,
						}
						activeEpisodes[r] = ep
					}
					outflow, err := fixed.CheckedAdd(notional.Ticks(), totalCost)
					if err != nil {
						return nil, err
					}
					ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, outflow)
					if err != nil {
						return nil, err
					}
					ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
					if err != nil {
						return nil, err
					}
				} else {
					ep := activeEpisodes[r]
					if ep == nil && opensShort {
						ep = &symbolEpisode{
							symbol:    r,
							entryDate: bar.Date,
						}
						activeEpisodes[r] = ep
					}
					if ep != nil {
						netProceeds, err := fixed.CheckedSub(notional.Ticks(), totalCost)
						if err != nil {
							return nil, err
						}
						if opensShort {
							ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, notional.Ticks())
							if err != nil {
								return nil, err
							}
						}
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, netProceeds)
						if err != nil {
							return nil, err
						}
						ep.exitDate = bar.Date
					}
				}
			}
			for i := len(nextQueued); i < len(queued); i++ {
				queued[i] = pendingOrder{}
			}
			queued = nextQueued
		}

		if len(activeEpisodes) > 0 {
			var closedRoots []string
			for r := range activeEpisodes {
				if episodeTotalQtyTicks(led, r, childrenByRoot[r]) == 0 {
					closedRoots = append(closedRoots, r)
				}
			}
			if len(closedRoots) > 0 {
				sort.Strings(closedRoots)
				for _, r := range closedRoots {
					ep := activeEpisodes[r]
					entryCost, err := fixed.NewNotional(ep.entryCostTicks)
					if err != nil {
						return nil, err
					}
					res.TradePnLs = append(res.TradePnLs, TradePnL{
						EntryDate: ep.entryDate,
						ExitDate:  ctxDate,
						Symbol:    r,
						NetPnL:    fixed.NewCash(ep.netPnLTicks),
						EntryCost: entryCost,
						Closed:    true,
					})
					delete(activeEpisodes, r)
					for _, ch := range childrenByRoot[r] {
						delete(parentSym, ch)
					}
					delete(parentSym, r)
					delete(childrenByRoot, r)
				}
			}
		}

		clear(pendingBySym)
		for _, po := range queued {
			pendingBySym[po.req.Symbol]++
		}

		ctx := CausalContext{
			decision:     dt,
			date:         ctxDate,
			stream:       effectiveStream,
			stepFacts:    stepFactsBuf,
			led:          led,
			marks:        res.Marks,
			latestBars:   latestBars,
			discIdx:      discIdx,
			fundIdx:      fundIdx,
			seriesIdx:    seriesIdx,
			pendingBySym: pendingBySym,
		}
		orders, err := invokeOnDecision(strat, &ctx)
		if err != nil {
			return nil, fmt.Errorf("strategy %s at %d: %w", strat.Name(), dt.Micros(), err)
		}
		if len(orders) > 0 {
			canonical := make([]execution.OrderRequest, len(orders))
			copy(canonical, orders)
			sort.SliceStable(canonical, func(i, j int) bool {
				return CompareOrderRequests(canonical[i], canonical[j]) < 0
			})
			res.Decisions = append(res.Decisions, DecisionRecord{
				DecisionTime: dt,
				Orders:       canonical,
			})
			for _, ord := range canonical {
				if reason := validateOrderSubmission(ord, seenOrderIDs, delistedSyms, latestBars, cfg.AllowShort); reason != "" {
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          ctxDate,
						ClientOrderID: ord.ClientOrderID,
						Symbol:        ord.Symbol,
						Side:          ord.Side,
						Reason:        reason,
					})
					continue
				}
				queued = append(queued, pendingOrder{
					req:                ord,
					submittedAt:        dt,
					submittedDate:      ctxDate,
					barsRemaining:      cfg.FillDelayBars,
					lastCheckedBarDate: ctxDate,
				})
			}
		}

		if err := led.VerifyConservation(res.Marks); err != nil {
			res.ConservationErr = err
			return res, err
		}
		eq, err := led.Equity(res.Marks)
		if err != nil {
			return nil, err
		}
		pend, err := led.PendingCash()
		if err != nil {
			return nil, err
		}
		res.EquityCurve = append(res.EquityCurve, EquityPoint{
			Date:         acctDate,
			DecisionTime: dt,
			Equity:       eq,
			Cash:         led.Cash,
			PendingCash:  pend,
		})
		prevAcctDate = acctDate
		lastCtxDate = ctxDate
	}

	if len(activeEpisodes) > 0 {
		openRoots := make([]string, 0, len(activeEpisodes))
		for r := range activeEpisodes {
			openRoots = append(openRoots, r)
		}
		sort.Strings(openRoots)
		for _, r := range openRoots {
			ep := activeEpisodes[r]
			mtmTicks, err := episodeMTMTicks(led, res.Marks, r, childrenByRoot[r])
			if err != nil {
				return nil, err
			}
			netTicks, err := fixed.CheckedAdd(ep.netPnLTicks, mtmTicks)
			if err != nil {
				return nil, err
			}
			entryCost, err := fixed.NewNotional(ep.entryCostTicks)
			if err != nil {
				return nil, err
			}
			res.TradePnLs = append(res.TradePnLs, TradePnL{
				EntryDate: ep.entryDate,
				ExitDate:  lastCtxDate,
				Symbol:    r,
				NetPnL:    fixed.NewCash(netTicks),
				EntryCost: entryCost,
				Closed:    false,
			})
		}
	}

	return res, nil
}
