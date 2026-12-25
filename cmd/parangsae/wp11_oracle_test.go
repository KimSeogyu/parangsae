package main

import (
	"fmt"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const wp11Scale = fixed.Scale

var wp11KST = time.FixedZone("KST", 9*3600)

type wp11OracleDate struct{ y, m, d int }

func wp11ParseOracleDate(s string) (wp11OracleDate, error) {
	tm, err := time.Parse("2006-01-02", s)
	if err != nil {
		return wp11OracleDate{}, err
	}
	return wp11OracleDate{tm.Year(), int(tm.Month()), tm.Day()}, nil
}

func (d wp11OracleDate) timeline() timeline.Date {
	return timeline.MakeDate(d.y, time.Month(d.m), d.d)
}
func (d wp11OracleDate) utc() time.Time {
	return time.Date(d.y, time.Month(d.m), d.d, 0, 0, 0, 0, time.UTC)
}
func (d wp11OracleDate) key() int     { return d.y*10000 + d.m*100 + d.d }
func (d wp11OracleDate) iso() string  { return fmt.Sprintf("%04d-%02d-%02d", d.y, d.m, d.d) }
func (d wp11OracleDate) isZero() bool { return d.y == 0 }
func (d wp11OracleDate) openUs() int64 {
	return time.Date(d.y, time.Month(d.m), d.d, 9, 0, 0, 0, wp11KST).UnixMicro()
}
func (d wp11OracleDate) closeUs() int64 {
	return time.Date(d.y, time.Month(d.m), d.d, 15, 30, 0, 0, wp11KST).UnixMicro()
}
func (d wp11OracleDate) addDays(n int) wp11OracleDate {
	t := d.utc().AddDate(0, 0, n)
	return wp11OracleDate{t.Year(), int(t.Month()), t.Day()}
}

func wp11OracleKSTDate(us int64) wp11OracleDate {
	t := time.UnixMicro(us).In(wp11KST)
	return wp11OracleDate{t.Year(), int(t.Month()), t.Day()}
}

func wp11OracleDateFromTimeline(d timeline.Date) wp11OracleDate {
	y, m, day := d.TimeUTC().Date()
	return wp11OracleDate{y, int(m), day}
}

type wp11OracleBar struct {
	open, high, low, close, prevClose, volume *big.Int
	halted, delisted, verified, vi            bool
}

type wp11OracleCorpAction struct {
	kind         string
	num, den     int64
	cashPerShare *big.Int
}

type wp11OracleRecord struct {
	kind        string
	date        wp11OracleDate
	availableUs int64
	symbol      string
	market      string
	id          spec.InstrumentID
	board       spec.Board
	bar         *wp11OracleBar
	ca          *wp11OracleCorpAction
}

func wp11OracleBoardLabel(board spec.Board, venue spec.VenueID) string {
	if venue != "" && venue != spec.VenueIDKRX {
		return string(venue)
	}
	switch board {
	case spec.BoardKOSPI:
		return "KRX_KOSPI"
	case spec.BoardKOSDAQ:
		return "KRX_KOSDAQ"
	case spec.BoardETF:
		return "KRX_ETF"
	default:
		return string(board)
	}
}

func wp11BoardFromOracleMarket(mkt string) (spec.Board, bool) {
	switch mkt {
	case "KRX_KOSPI":
		return spec.BoardKOSPI, true
	case "KRX_KOSDAQ":
		return spec.BoardKOSDAQ, true
	case "KRX_ETF":
		return spec.BoardETF, true
	default:
		return "", false
	}
}

func wp11OracleRecordsFromFacts(facts []timeline.Fact, interner spec.InstrumentInterner) []wp11OracleRecord {
	cal := wp9KRXCal()
	out := make([]wp11OracleRecord, 0, len(facts))
	for _, f := range facts {
		rec := wp11OracleRecordFromFact(f, interner, cal)
		if rec.kind != "" {
			out = append(out, rec)
		}
	}
	return out
}

func wp11OracleRecordFromFact(f timeline.Fact, interner spec.InstrumentInterner, cal spec.Calendar) wp11OracleRecord {
	id, _ := interner.InstrumentByKey(f.InstrumentKey)
	board, _ := interner.BoardFor(id)
	d := cal.TradingDateAt(f.TS.SourceAvailable)
	if id.VenueID != "" && id.VenueID != spec.VenueIDKRX {
		d = timeline.DateFromUTCMicros(timeline.UtcMicros(f.TS.SourceAvailable))
	}
	out := wp11OracleRecord{
		date: wp11OracleDateFromTimeline(d), availableUs: f.TS.SourceAvailable,
		symbol: id.NativeSymbol, market: wp11OracleBoardLabel(board, id.VenueID), id: id, board: board,
	}
	switch f.Kind {
	case timeline.FactBar:
		b, ok := f.Bar()
		if !ok {
			return wp11OracleRecord{}
		}
		out.kind = "bar"
		out.bar = &wp11OracleBar{
			open: b.Open.BigInt(), high: b.High.BigInt(), low: b.Low.BigInt(),
			close: b.Close.BigInt(), prevClose: b.PrevClose.BigInt(), volume: b.Volume.BigInt(),
			halted: f.Flags&timeline.FactFlagBarHalted != 0, delisted: f.Flags&timeline.FactFlagBarDelisted != 0,
			verified: f.Flags&timeline.FactFlagBarVerifiedRaw != 0, vi: f.Flags&timeline.FactFlagBarVITriggered != 0,
		}
	case timeline.FactCorpAction:
		ca, ok := f.CorpActionData()
		if !ok {
			return wp11OracleRecord{}
		}
		out.kind = "corp_action"
		out.ca = &wp11OracleCorpAction{
			kind: strings.ToUpper(ca.Kind.String()), num: ca.Num, den: ca.Den, cashPerShare: ca.CashPerShare.BigInt(),
		}
	case timeline.FactDisclosure:
		out.kind = "disclosure"
	case timeline.FactSeries:
		out.kind = "series"
	case timeline.FactUniverseStatus:
		out.kind = "universe_status"
	case timeline.FactFXRate:
		out.kind = "fx_rate"
	case timeline.FactMarkIndex:
		out.kind = "mark_index"
	case timeline.FactFundingRate:
		out.kind = "funding_rate"
	}
	return out
}

func wp11OracleSellTaxBps(market string, d wp11OracleDate) (int64, error) {
	board, ok := wp11BoardFromOracleMarket(market)
	if !ok {
		return 0, fmt.Errorf("oracle has no sell tax for market %q", market)
	}
	return spec.KRXSellTaxBps(board, d.timeline()).Int64(), nil
}

func wp11OracleTickWon(px int64, market string, d wp11OracleDate) int64 {
	if market == "KRX_ETF" {
		if d.key() >= 20231211 && px < 2000 {
			return 1
		}
		return 5
	}
	if d.key() >= 20230125 {
		switch {
		case px < 2000:
			return 1
		case px < 5000:
			return 5
		case px < 20000:
			return 10
		case px < 50000:
			return 50
		case px < 200000:
			return 100
		case px < 500000:
			return 500
		default:
			return 1000
		}
	}
	switch {
	case px < 1000:
		return 1
	case px < 5000:
		return 5
	case px < 10000:
		return 10
	case px < 50000:
		return 50
	case market == "KRX_KOSDAQ":
		return 100
	case px < 100000:
		return 100
	case px < 500000:
		return 500
	default:
		return 1000
	}
}

func wp11OracleOnGrid(p *big.Int, market string, d wp11OracleDate) bool {
	q, r := new(big.Int).QuoRem(p, big.NewInt(wp11Scale), new(big.Int))
	if r.Sign() != 0 {
		return false
	}
	w := q.Int64()
	return w%wp11OracleTickWon(w, market, d) == 0
}

func wp11OraclePriceLimitBps(d wp11OracleDate) int64 {
	if d.key() < 20150615 {
		return 1500
	}
	return 3000
}

func wp11OracleClosingAuctionLock(br *wp11OracleBar, market string, d wp11OracleDate, isBuy bool) string {
	if market != "KRX_KOSPI" && market != "KRX_KOSDAQ" && market != "KRX_ETF" {
		return ""
	}
	pc := br.prevClose
	if pc.Sign() == 0 {
		if (isBuy && br.close.Cmp(br.high) == 0) || (!isBuy && br.close.Cmp(br.low) == 0) {
			return "missing_prev_close"
		}
		return ""
	}
	scale := wp11Int(wp11Scale)
	wonDenom := wp11Mul(wp11Int(10000), scale)
	limitBps := wp11OraclePriceLimitBps(d)
	if isBuy {
		upWon := new(big.Int).Quo(wp11Mul(pc, wp11Int(10000+limitBps)), wonDenom).Int64()
		upWon -= upWon % wp11OracleTickWon(upWon, market, d)
		if br.close.Cmp(wp11Mul(wp11Int(upWon), scale)) >= 0 {
			return "limit_up_lock"
		}
		return ""
	}
	widthWon := new(big.Int).Quo(wp11Mul(pc, wp11Int(limitBps)), wonDenom).Int64()
	widthWon -= widthWon % wp11OracleTickWon(new(big.Int).Quo(pc, scale).Int64(), market, d)
	if br.close.Cmp(new(big.Int).Sub(pc, wp11Mul(wp11Int(widthWon), scale))) <= 0 {
		return "limit_down_lock"
	}
	return ""
}

func wp11OracleCeilDiv(a, b *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(a, b, new(big.Int))
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func wp11OracleFloorDiv(a, b *big.Int) *big.Int {
	q, r := new(big.Int).QuoRem(a, b, new(big.Int))
	if r.Sign() < 0 {
		q.Sub(q, big.NewInt(1))
	}
	return q
}

func wp11OracleAccrueInterest(cash *big.Int, rateBps, days int64) *big.Int {
	if cash.Sign() <= 0 || rateBps <= 0 || days <= 0 {
		return wp11Int(0)
	}
	denom := wp11Int(10000 * 365)
	rate := wp11Int(rateBps)
	acc := new(big.Int).Set(cash)
	for range days {
		step := new(big.Int).Quo(wp11Mul(acc, rate), denom)
		acc.Add(acc, step)
	}
	return new(big.Int).Sub(acc, cash)
}

func wp11Mul(a, b *big.Int) *big.Int { return new(big.Int).Mul(a, b) }
func wp11Int(v int64) *big.Int       { return big.NewInt(v) }

type wp11OracleLot struct{ qty, basis *big.Int }

type wp11OraclePosition struct {
	qty, basis *big.Int
	lots       []wp11OracleLot
}

type wp11OraclePending struct {
	settleUs int64
	amt      *big.Int
}

type wp11OracleQueued struct {
	cid            string
	intent         runtime.Intent
	submitUs       int64
	delayRemaining int
}

type wp11OracleFill struct {
	submitUs                    int64
	date, sym                   string
	buy                         bool
	qty, px, notional, fee, tax *big.Int
}

type wp11OracleEquity struct {
	us     int64
	equity *big.Int
}

type wp11OracleReject struct {
	us     int64
	id     string
	reason string
}

type wp11DecisionRecord struct {
	AvailUs     int64
	DecisionSeq uint64
	Intents     []runtime.Intent
}

type wp11OracleParams struct {
	initialKRW             int64
	buyFeeBps              int64
	sellFeeBps             int64
	slipBps                int64
	rateBps                int64
	delay                  int
	holdout                wp11OracleDate
	maxPartBps             int64
	allowSubmitSessionFill bool
	skipClosingAuctionLock bool
	zeroCapUnbounded       bool
	etfLiquidityProvider   bool
}

type wp11OracleResult struct {
	fills               []wp11OracleFill
	equity              []wp11OracleEquity
	rejects             []wp11OracleReject
	cancels             map[string]int
	interest            *big.Int
	fees                *big.Int
	taxes               *big.Int
	cash                *big.Int
	pendingCash         *big.Int
	realized            *big.Int
	dividends           *big.Int
	positions           map[string]*wp11OraclePosition
	marks               map[string]*big.Int
	capLimited          int
	sameSessionBarSkips int
	closingAuctionLocks map[string]int
	splitHeld           map[string]bool
}

type wp11OracleState struct {
	res             wp11OracleResult
	p               wp11OracleParams
	cal             spec.Calendar
	cash            *big.Int
	pending         []wp11OraclePending
	queue           []wp11OracleQueued
	delisted        map[string]bool
	lastMarket      map[string]string
	lastInterestDay timeline.Date
	eqBuckets       map[int64]int
}

func wp11NewOracleState(p wp11OracleParams) *wp11OracleState {
	scale := wp11Int(wp11Scale)
	return &wp11OracleState{
		res: wp11OracleResult{
			cancels: map[string]int{}, positions: map[string]*wp11OraclePosition{},
			marks: map[string]*big.Int{}, closingAuctionLocks: map[string]int{}, splitHeld: map[string]bool{},
			interest: wp11Int(0), fees: wp11Int(0), taxes: wp11Int(0),
			pendingCash: wp11Int(0), realized: wp11Int(0), dividends: wp11Int(0),
		},
		p: p, cal: wp9KRXCal(),
		cash: wp11Mul(wp11Int(p.initialKRW), scale), delisted: map[string]bool{}, lastMarket: map[string]string{},
		eqBuckets: map[int64]int{},
	}
}

func wp11OracleRun(recs []wp11OracleRecord, decisions []wp11DecisionRecord, p wp11OracleParams) (wp11OracleResult, error) {
	byTs := map[int64][]wp11OracleRecord{}
	var tsList []int64
	for _, r := range recs {
		if !p.holdout.isZero() && r.date.key() >= p.holdout.key() {
			continue
		}
		if _, ok := byTs[r.availableUs]; !ok {
			tsList = append(tsList, r.availableUs)
		}
		byTs[r.availableUs] = append(byTs[r.availableUs], r)
	}
	slices.Sort(tsList)
	decByUs := map[int64][]wp11DecisionRecord{}
	for _, d := range decisions {
		decByUs[d.AvailUs] = append(decByUs[d.AvailUs], d)
	}
	st := wp11NewOracleState(p)
	for _, us := range tsList {
		if err := st.runStep(us, byTs[us], decByUs[us]); err != nil {
			return st.res, err
		}
	}
	st.res.cash = st.cash
	for _, pe := range st.pending {
		st.res.pendingCash.Add(st.res.pendingCash, pe.amt)
	}
	return st.res, nil
}

func (st *wp11OracleState) runStep(us int64, step []wp11OracleRecord, decs []wp11DecisionRecord) error {
	st.step1PreOpen(us, step)
	var bars []wp11OracleRecord
	barBySym := map[string]wp11OracleRecord{}
	for _, r := range step {
		if r.kind == "bar" {
			bars = append(bars, r)
			st.lastMarket[r.symbol] = r.market
			if r.bar.delisted {
				st.delisted[r.symbol] = true
			}
			barBySym[r.symbol] = r
		}
	}
	if err := st.step2aMatch(us, barBySym); err != nil {
		return err
	}
	for _, b := range bars {
		if b.bar.close.Sign() > 0 {
			st.res.marks[b.symbol] = new(big.Int).Set(b.bar.close)
		}
	}
	if err := st.step2bMOC(us, barBySym); err != nil {
		return err
	}
	st.step4Accept(us, decs)
	return st.sampleEquity(us)
}

func (st *wp11OracleState) step1PreOpen(us int64, step []wp11OracleRecord) {
	day := st.cal.TradingDateAt(us)
	if !st.lastInterestDay.IsZero() && day.After(st.lastInterestDay) {
		days := day.DaysSince(st.lastInterestDay)
		it := wp11OracleAccrueInterest(st.cash, st.p.rateBps, days)
		st.cash.Add(st.cash, it)
		st.res.interest.Add(st.res.interest, it)
	}
	if st.lastInterestDay.IsZero() || day.After(st.lastInterestDay) {
		st.lastInterestDay = day
	}
	for _, r := range step {
		if r.kind == "corp_action" {
			st.applyCorpAction(us, r)
			st.cancelOrdersForAction(r.symbol, r.ca.kind)
		}
	}
	var keep []wp11OraclePending
	for _, pe := range st.pending {
		if pe.settleUs <= us {
			st.cash.Add(st.cash, pe.amt)
		} else {
			keep = append(keep, pe)
		}
	}
	st.pending = keep
}

func (st *wp11OracleState) cancelOrdersForAction(sym, kind string) {
	switch kind {
	case "STOCK_DIVIDEND", "SPLIT", "REVERSE_SPLIT", "SPINOFF", "CAPITAL_REDUCTION", "DELIST":
	default:
		return
	}
	var nq []wp11OracleQueued
	for _, q := range st.queue {
		if q.intent.InstrumentID.NativeSymbol == sym {
			st.res.cancels["corp_action"]++
			continue
		}
		nq = append(nq, q)
	}
	st.queue = nq
}

func (st *wp11OracleState) applyCorpAction(us int64, a wp11OracleRecord) {
	ca := a.ca
	scale := wp11Int(wp11Scale)
	switch ca.kind {
	case "SPLIT", "REVERSE_SPLIT", "STOCK_DIVIDEND":
		if ca.num <= 0 || ca.den <= 0 {
			return
		}
		if m, ok := st.res.marks[a.symbol]; ok && m.Sign() > 0 {
			st.res.marks[a.symbol] = new(big.Int).Quo(wp11Mul(m, wp11Int(ca.den)), wp11Int(ca.num))
		}
		pos := st.res.positions[a.symbol]
		if pos == nil {
			return
		}
		uTotal := wp11Mul(pos.qty, wp11Int(ca.num))
		whole := new(big.Int).Quo(uTotal, wp11Mul(scale, wp11Int(ca.den)))
		newQty := wp11Mul(whole, scale)
		rem := new(big.Int).Sub(uTotal, wp11Mul(newQty, wp11Int(ca.den)))
		cil, cilBasis := wp11Int(0), wp11Int(0)
		if rem.Sign() > 0 && uTotal.Sign() > 0 {
			if ca.cashPerShare.Sign() > 0 {
				cil = new(big.Int).Quo(wp11Mul(ca.cashPerShare, rem), wp11Mul(scale, wp11Int(ca.den)))
			}
			if pos.basis.Sign() > 0 {
				cilBasis = new(big.Int).Quo(wp11Mul(pos.basis, rem), uTotal)
			}
		}
		st.cash.Add(st.cash, cil)
		st.res.realized.Add(st.res.realized, new(big.Int).Sub(cil, cilBasis))
		if len(pos.lots) != 1 {
			st.res.splitHeld[a.symbol] = true
		}
		if newQty.Sign() == 0 {
			delete(st.res.positions, a.symbol)
			return
		}
		pos.qty = newQty
		pos.basis.Sub(pos.basis, cilBasis)
		pos.lots = []wp11OracleLot{{new(big.Int).Set(pos.qty), new(big.Int).Set(pos.basis)}}
	case "CASH_DIVIDEND":
		if pos := st.res.positions[a.symbol]; pos != nil {
			div := wp11OracleFloorDiv(wp11Mul(ca.cashPerShare, pos.qty), scale)
			st.cash.Add(st.cash, div)
			st.res.dividends.Add(st.res.dividends, div)
		}
	case "DELIST":
		st.delisted[a.symbol] = true
		if pos := st.res.positions[a.symbol]; pos != nil {
			proceeds := wp11OracleFloorDiv(wp11Mul(ca.cashPerShare, pos.qty), scale)
			st.cash.Add(st.cash, proceeds)
			st.res.realized.Add(st.res.realized, new(big.Int).Sub(proceeds, pos.basis))
			delete(st.res.positions, a.symbol)
		}
	}
}

func (st *wp11OracleState) step2aMatch(us int64, barBySym map[string]wp11OracleRecord) error {
	slices.SortFunc(st.queue, func(a, b wp11OracleQueued) int { return strings.Compare(a.cid, b.cid) })
	var nq []wp11OracleQueued
	for _, q := range st.queue {
		if q.intent.TIF == spec.TIFMOC {
			nq = append(nq, q)
			continue
		}
		if q.delayRemaining > 0 {
			q.delayRemaining--
			if q.delayRemaining > 0 {
				nq = append(nq, q)
				continue
			}
		}
		done, err := st.tryFillOrder(us, &q, barBySym, false)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		if st.shouldExpireTIF(us, q.intent) {
			st.res.cancels["expired"]++
			continue
		}
		nq = append(nq, q)
	}
	st.queue = nq
	return nil
}

func (st *wp11OracleState) step2bMOC(us int64, barBySym map[string]wp11OracleRecord) error {
	slices.SortFunc(st.queue, func(a, b wp11OracleQueued) int { return strings.Compare(a.cid, b.cid) })
	var nq []wp11OracleQueued
	for _, q := range st.queue {
		if q.intent.TIF != spec.TIFMOC {
			nq = append(nq, q)
			continue
		}
		if q.delayRemaining > 0 {
			q.delayRemaining--
			if q.delayRemaining > 0 {
				nq = append(nq, q)
				continue
			}
		}
		sym := q.intent.InstrumentID.NativeSymbol
		b, has := barBySym[sym]
		if has && !st.p.skipClosingAuctionLock {
			if lock := wp11OracleClosingAuctionLock(b.bar, b.market, b.date, q.intent.Side == spec.SideBuy); lock != "" {
				st.res.closingAuctionLocks[lock]++
				st.res.cancels["expired"]++
				continue
			}
		}
		done, err := st.tryFillOrder(us, &q, barBySym, true)
		if err != nil {
			return err
		}
		if !done {
			st.res.cancels["expired"]++
		}
	}
	st.queue = nq
	return nil
}

func (st *wp11OracleState) shouldExpireTIF(us int64, in runtime.Intent) bool {
	if in.TIF == spec.TIFIOC || in.TIF == spec.TIFFOK || in.TIF == spec.TIFMOO || in.TIF == spec.TIFMOC {
		return true
	}
	if in.TIF == spec.TIFDay {
		return us >= st.cal.SessionCloseMicros(st.cal.TradingDateAt(us))
	}
	return false
}

func (st *wp11OracleState) barEligible(q wp11OracleQueued, b wp11OracleRecord) bool {
	br := b.bar
	if br.halted || br.vi || br.delisted || br.volume.Sign() <= 0 || !br.verified {
		return false
	}
	o, h, l, c := br.open, br.high, br.low, br.close
	if o.Sign() <= 0 || h.Sign() <= 0 || l.Sign() <= 0 || c.Sign() <= 0 || l.Cmp(o) > 0 || l.Cmp(c) > 0 || o.Cmp(h) > 0 || c.Cmp(h) > 0 {
		return false
	}
	if !wp11OracleOnGrid(o, b.market, b.date) || !wp11OracleOnGrid(h, b.market, b.date) || !wp11OracleOnGrid(l, b.market, b.date) || !wp11OracleOnGrid(c, b.market, b.date) {
		return false
	}
	isBuy := q.intent.Side == spec.SideBuy
	tb := timeline.BarPayload{
		Date:      b.date.timeline(),
		Open:      wp11BigIntToInt128OrZero(o),
		High:      wp11BigIntToInt128OrZero(h),
		Low:       wp11BigIntToInt128OrZero(l),
		Close:     wp11BigIntToInt128OrZero(c),
		PrevClose: wp11BigIntToInt128OrZero(br.prevClose),
		Volume:    wp11BigIntToInt128OrZero(br.volume),
		Flags:     timeline.FactFlagBarVerifiedRaw,
	}
	return spec.CheckKRXBarHygiene(tb, b.board, isBuy) == spec.HygieneOK
}

func (st *wp11OracleState) tryFillOrder(us int64, q *wp11OracleQueued, barBySym map[string]wp11OracleRecord, isMOC bool) (bool, error) {
	sym := q.intent.InstrumentID.NativeSymbol
	b, has := barBySym[sym]
	if !has || !st.barEligible(*q, b) {
		return false, nil
	}
	if b.date.openUs() <= q.submitUs && st.p.allowSubmitSessionFill {
		st.res.sameSessionBarSkips++
	}
	isBuy := q.intent.Side == spec.SideBuy
	base := b.bar.open
	if isMOC {
		base = b.bar.close
	}
	bps := wp11Int(10000)
	delta := wp11OracleCeilDiv(wp11Mul(base, wp11Int(st.p.slipBps)), bps)
	px := new(big.Int)
	if isBuy {
		px.Add(base, delta)
	} else {
		px.Sub(base, delta)
		if px.Sign() < 1 {
			px = wp11Int(1)
		}
	}
	remQty := q.intent.Qty.BigInt()
	execQty := st.capAndClampQty(q.intent, b, px, remQty)
	if execQty.Sign() <= 0 {
		if q.intent.TIF == spec.TIFFOK {
			st.res.cancels["insufficient_cash"]++
			return true, nil
		}
		return false, nil
	}
	if err := st.bookFill(us, *q, b, px, execQty); err != nil {
		return false, err
	}
	if execQty.Cmp(remQty) < 0 && isBuy && q.intent.OrderType == spec.OrderMarket {
		st.res.cancels["insufficient_cash"]++
		return true, nil
	}
	if execQty.Cmp(remQty) < 0 {
		q.intent.Qty = wp11BigIntToInt128OrZero(new(big.Int).Sub(remQty, execQty))
		return false, nil
	}
	return true, nil
}

func (st *wp11OracleState) capAndClampQty(in runtime.Intent, b wp11OracleRecord, px, remQty *big.Int) *big.Int {
	scale := wp11Int(wp11Scale)
	bps := wp11Int(10000)
	execQty := new(big.Int).Set(remQty)
	if (!st.p.etfLiquidityProvider || b.market != "KRX_ETF") && !st.p.zeroCapUnbounded && st.p.maxPartBps > 0 {
		capQty := new(big.Int).Quo(wp11Mul(b.bar.volume, wp11Int(st.p.maxPartBps)), bps)
		capQty = wp11Mul(new(big.Int).Quo(capQty, scale), scale)
		if capQty.Cmp(remQty) < 0 {
			st.res.capLimited++
		}
		if capQty.Cmp(execQty) < 0 {
			execQty = capQty
		}
	}
	if in.TIF == spec.TIFFOK && execQty.Cmp(remQty) < 0 {
		return wp11Int(0)
	}
	if in.Side == spec.SideBuy && execQty.Sign() > 0 {
		unitFee := wp11OracleCeilDiv(wp11Mul(px, wp11Int(st.p.buyFeeBps)), bps)
		unitCost := new(big.Int).Add(px, unitFee)
		if unitCost.Sign() > 0 {
			maxAfford := new(big.Int).Quo(wp11Mul(st.cash, scale), unitCost)
			maxAfford = wp11Mul(new(big.Int).Quo(maxAfford, scale), scale)
			if maxAfford.Cmp(execQty) < 0 {
				execQty = maxAfford
			}
		}
	}
	return execQty
}

func (st *wp11OracleState) bookFill(us int64, q wp11OracleQueued, b wp11OracleRecord, px, qty *big.Int) error {
	scale := wp11Int(wp11Scale)
	bps := wp11Int(10000)
	sym := b.symbol
	isBuy := q.intent.Side == spec.SideBuy
	notional := new(big.Int).Quo(wp11Mul(px, qty), scale)
	feeBps := st.p.sellFeeBps
	if isBuy {
		feeBps = st.p.buyFeeBps
	}
	fee := wp11OracleCeilDiv(wp11Mul(notional, wp11Int(feeBps)), bps)
	tax := wp11Int(0)
	if !isBuy {
		taxBps, err := wp11OracleSellTaxBps(b.market, b.date)
		if err != nil {
			return err
		}
		tax = wp11OracleCeilDiv(wp11Mul(notional, wp11Int(taxBps)), bps)
	}
	if isBuy {
		out := new(big.Int).Add(notional, fee)
		st.cash.Sub(st.cash, out)
		pos := st.res.positions[sym]
		if pos == nil {
			pos = &wp11OraclePosition{qty: wp11Int(0), basis: wp11Int(0)}
			st.res.positions[sym] = pos
		}
		pos.qty.Add(pos.qty, qty)
		pos.basis.Add(pos.basis, notional)
		pos.lots = append(pos.lots, wp11OracleLot{new(big.Int).Set(qty), new(big.Int).Set(notional)})
	} else {
		if err := st.bookSellFill(sym, b.date.timeline(), qty, notional, fee, tax); err != nil {
			return err
		}
	}
	st.res.fees.Add(st.res.fees, fee)
	st.res.taxes.Add(st.res.taxes, tax)
	st.res.fills = append(st.res.fills, wp11OracleFill{
		submitUs: q.submitUs, date: b.date.iso(), sym: sym, buy: isBuy, qty: qty, px: px, notional: notional, fee: fee, tax: tax,
	})
	return nil
}

func (st *wp11OracleState) bookSellFill(sym string, bd timeline.Date, qty, notional, fee, tax *big.Int) error {
	pos := st.res.positions[sym]
	if pos == nil || pos.qty.Cmp(qty) < 0 {
		return fmt.Errorf("oracle lot ledger for %s cannot cover sell of %s", sym, qty)
	}
	removed := wp11Int(0)
	toSell := new(big.Int).Set(qty)
	var remaining []wp11OracleLot
	for _, lot := range pos.lots {
		if toSell.Sign() == 0 {
			remaining = append(remaining, lot)
			continue
		}
		if lot.qty.Cmp(toSell) <= 0 {
			removed.Add(removed, lot.basis)
			toSell.Sub(toSell, lot.qty)
			continue
		}
		part := new(big.Int).Quo(wp11Mul(lot.basis, toSell), lot.qty)
		removed.Add(removed, part)
		remaining = append(remaining, wp11OracleLot{new(big.Int).Sub(lot.qty, toSell), new(big.Int).Sub(lot.basis, part)})
		toSell = wp11Int(0)
	}
	pos.lots = remaining
	st.res.realized.Add(st.res.realized, new(big.Int).Sub(notional, removed))
	pos.basis.Sub(pos.basis, removed)
	pos.qty.Sub(pos.qty, qty)
	if pos.qty.Sign() == 0 {
		delete(st.res.positions, sym)
	}
	net := new(big.Int).Sub(notional, fee)
	net.Sub(net, tax)
	matUs := st.cal.DayStartMicros(st.cal.AddTradingDays(bd, 2))
	if net.Sign() > 0 {
		st.pending = append(st.pending, wp11OraclePending{settleUs: matUs, amt: net})
	} else {
		st.cash.Add(st.cash, net)
	}
	return nil
}

func (st *wp11OracleState) step4Accept(us int64, decs []wp11DecisionRecord) {
	for _, d := range decs {
		for idx, in := range d.Intents {
			if in.Action == runtime.IntentCancel {
				continue
			}
			fm := st.freeMargin()
			if rej := st.preTradeReject(in, fm); rej != "" {
				st.res.rejects = append(st.res.rejects, wp11OracleReject{us: us, id: in.IntentID, reason: rej})
				continue
			}
			if in.Qty.Cmp(fixed.ScaleInt128) < 0 {
				st.res.rejects = append(st.res.rejects, wp11OracleReject{us: us, id: in.IntentID, reason: "below_lot_step"})
				continue
			}
			realm := in.Realm
			if realm.VenueID == "" {
				realm = wp9KRXRealm()
			}
			sleeve := in.SleeveID
			if sleeve == "" {
				sleeve = "default"
			}
			cid := runtime.DeriveIntentClientOrderID(realm, sleeve, d.DecisionSeq, idx)
			st.queue = append(st.queue, wp11OracleQueued{cid: cid, intent: in, submitUs: us, delayRemaining: st.p.delay})
		}
	}
}

func (st *wp11OracleState) freeMargin() *big.Int {
	scale := wp11Int(wp11Scale)
	fm := new(big.Int).Set(st.cash)
	for _, q := range st.queue {
		if q.intent.ReduceOnly || q.intent.Side != spec.SideBuy {
			continue
		}
		px := q.intent.LimitPrice.BigInt()
		if px.Sign() <= 0 {
			px = st.res.marks[q.intent.InstrumentID.NativeSymbol]
		}
		if px != nil && px.Sign() > 0 {
			fm.Sub(fm, wp11OracleCeilDiv(wp11Mul(q.intent.Qty.BigInt(), px), scale))
		}
	}
	if fm.Sign() < 0 {
		return wp11Int(0)
	}
	return fm
}

func (st *wp11OracleState) preTradeReject(in runtime.Intent, freeMargin *big.Int) string {
	sym := in.InstrumentID.NativeSymbol
	pos := st.res.positions[sym]
	posQty := wp11Int(0)
	if pos != nil {
		posQty = pos.qty
	}
	if in.Side == spec.SideSell && in.Qty.BigInt().Cmp(posQty) > 0 {
		if in.InstrumentID.MarketType == spec.MarketETF {
			return "short_not_allowed"
		}
		if !in.ReduceOnly && in.LocateID == "" {
			return "locate_required"
		}
	}
	if !in.ReduceOnly && in.Side == spec.SideBuy {
		px := in.LimitPrice.BigInt()
		if px.Sign() <= 0 {
			if m, ok := st.res.marks[sym]; ok {
				px = m
			}
		}
		if px.Sign() > 0 {
			need := wp11OracleCeilDiv(wp11Mul(in.Qty.BigInt(), px), wp11Int(wp11Scale))
			if freeMargin.Cmp(need) < 0 {
				return "insufficient_cash"
			}
		}
	}
	return ""
}

func (st *wp11OracleState) sampleEquity(us int64) error {
	scale := wp11Int(wp11Scale)
	eq := new(big.Int).Set(st.cash)
	for _, pe := range st.pending {
		eq.Add(eq, pe.amt)
	}
	for sym, pos := range st.res.positions {
		m, ok := st.res.marks[sym]
		if !ok {
			return fmt.Errorf("oracle has no mark for held %s at %d", sym, us)
		}
		eq.Add(eq, new(big.Int).Quo(wp11Mul(m, pos.qty), scale))
	}
	bkey := int64(st.cal.TradingDateAt(us).Int())
	pt := wp11OracleEquity{us: us, equity: eq}
	if idx, ok := st.eqBuckets[bkey]; ok {
		st.res.equity[idx] = pt
		return nil
	}
	st.eqBuckets[bkey] = len(st.res.equity)
	st.res.equity = append(st.res.equity, pt)
	return nil
}

func wp11BigIntToInt128(v *big.Int) (fixed.Int128, error) {
	if v == nil || v.Sign() == 0 {
		return fixed.Int128{}, nil
	}
	neg := v.Sign() < 0
	abs := new(big.Int).Abs(v)
	q, r := new(big.Int).QuoRem(abs, wp11Int(wp11Scale), new(big.Int))
	sign := ""
	if neg {
		sign = "-"
	}
	return fixed.ParseInt128(fmt.Sprintf("%s%s.%012d", sign, q.String(), r.Int64()))
}

func wp11BigIntToInt128OrZero(v *big.Int) fixed.Int128 {
	out, err := wp11BigIntToInt128(v)
	if err != nil {
		return fixed.Int128{}
	}
	return out
}

func wp11OracleFmt(v *big.Int) string {
	if v == nil {
		return "0"
	}
	f, err := wp11BigIntToInt128(v)
	if err == nil {
		return f.String()
	}
	return "overflow:" + v.String()
}

type wp11Telemetry struct {
	cal       spec.Calendar
	fills     []wp11OracleFill
	rejects   []wp11OracleReject
	cash      *big.Int
	pending   *big.Int
	interest  *big.Int
	fees      *big.Int
	taxes     *big.Int
	realized  *big.Int
	dividends *big.Int
	posQty    map[string]*big.Int
	posCost   map[string]*big.Int
}

func newWP11Telemetry() *wp11Telemetry {
	return &wp11Telemetry{
		cal: wp9KRXCal(), cash: wp11Int(0), pending: wp11Int(0),
		interest: wp11Int(0), fees: wp11Int(0), taxes: wp11Int(0),
		realized: wp11Int(0), dividends: wp11Int(0),
		posQty: map[string]*big.Int{}, posCost: map[string]*big.Int{},
	}
}

func (t *wp11Telemetry) OnStep(_ int64, _ runtime.Hash32, _, _ bool) {}

func (t *wp11Telemetry) OnReject(reasonCode string, corr spec.CorrelationEnvelope) {
	t.rejects = append(t.rejects, wp11OracleReject{us: corr.DecisionTimeUs, id: corr.IntentID, reason: reasonCode})
}

func (t *wp11Telemetry) OnJournal(entry ledger.JournalEntry) {
	t.updateBalances(entry)
	if entry.Kind != "fill" {
		return
	}
	t.recordFill(entry)
}

func (t *wp11Telemetry) updateBalances(entry ledger.JournalEntry) {
	for _, ln := range entry.Lines {
		d, c := ln.Debit.BigInt(), ln.Credit.BigInt()
		diffDC := new(big.Int).Sub(d, c)
		diffCD := new(big.Int).Sub(c, d)
		sym := ln.Key.InstrumentID.NativeSymbol
		switch ln.Key.Bucket {
		case ledger.BucketSettledCash:
			t.cash.Add(t.cash, diffDC)
		case ledger.BucketUnsettledCash:
			t.pending.Add(t.pending, diffDC)
		case ledger.BucketInterestIncome:
			t.interest.Add(t.interest, diffCD)
		case ledger.BucketFeeExpense:
			t.fees.Add(t.fees, diffDC)
		case ledger.BucketTaxExpense:
			t.taxes.Add(t.taxes, diffDC)
		case ledger.BucketRealizedPnL:
			t.realized.Add(t.realized, diffCD)
		case ledger.BucketDividendIncome:
			t.dividends.Add(t.dividends, diffCD)
		case ledger.BucketPositionInventory:
			if t.posQty[sym] == nil {
				t.posQty[sym] = wp11Int(0)
			}
			t.posQty[sym].Add(t.posQty[sym], diffDC)
		case ledger.BucketPositionCost:
			if t.posCost[sym] == nil {
				t.posCost[sym] = wp11Int(0)
			}
			t.posCost[sym].Add(t.posCost[sym], diffDC)
		}
	}
}

func (t *wp11Telemetry) recordFill(entry ledger.JournalEntry) {
	sym := entry.Correlation.InstrumentID.NativeSymbol
	bd := t.cal.TradingDateAt(entry.AvailUs)
	f := wp11OracleFill{date: bd.ISO(), sym: sym, qty: wp11Int(0), notional: wp11Int(0), fee: wp11Int(0), tax: wp11Int(0)}
	var costDr, costCr, pnlNet *big.Int
	costDr, costCr, pnlNet = wp11Int(0), wp11Int(0), wp11Int(0)
	for _, ln := range entry.Lines {
		switch ln.Key.Bucket {
		case ledger.BucketPositionInventory:
			if ln.Debit.Sign() > 0 {
				f.buy = true
				f.qty.Add(f.qty, ln.Debit.BigInt())
			} else if ln.Credit.Sign() > 0 {
				f.qty.Add(f.qty, ln.Credit.BigInt())
			}
		case ledger.BucketPositionCost:
			costDr.Add(costDr, ln.Debit.BigInt())
			costCr.Add(costCr, ln.Credit.BigInt())
		case ledger.BucketRealizedPnL:
			pnlNet.Add(pnlNet, new(big.Int).Sub(ln.Credit.BigInt(), ln.Debit.BigInt()))
		case ledger.BucketFeeExpense:
			f.fee.Add(f.fee, ln.Debit.BigInt())
		case ledger.BucketTaxExpense:
			f.tax.Add(f.tax, ln.Debit.BigInt())
		}
	}
	if f.buy {
		f.notional = costDr
	} else {
		f.notional = new(big.Int).Add(costCr, pnlNet)
	}
	if f.qty.Sign() > 0 {
		t.fills = append(t.fills, f)
	}
}

func wp11CompareEngineWithOracle(res runtime.RunResult, tel *wp11Telemetry, or wp11OracleResult) []string {
	var diffs []string
	diffs = append(diffs, wp11CompareFills(tel.fills, or.fills)...)
	diffs = append(diffs, wp11CompareEquity(res.EquityCurve, or.equity)...)
	diffs = append(diffs, wp11CompareRejects(tel.rejects, or.rejects)...)
	diffs = append(diffs, wp11CompareLedger(tel, or)...)
	diffs = append(diffs, wp11ComparePositions(tel, or)...)
	return diffs
}

func wp11SortFills(src []wp11OracleFill) []wp11OracleFill {
	out := slices.Clone(src)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.date != b.date {
			return a.date < b.date
		}
		if a.sym != b.sym {
			return a.sym < b.sym
		}
		if a.buy != b.buy {
			return a.buy
		}
		if c := a.qty.Cmp(b.qty); c != 0 {
			return c < 0
		}
		return a.notional.Cmp(b.notional) < 0
	})
	return out
}

func wp11CompareFills(gotSrc, wantSrc []wp11OracleFill) []string {
	gotFills, wantFills := wp11SortFills(gotSrc), wp11SortFills(wantSrc)
	var diffs []string
	n := max(len(gotFills), len(wantFills))
	for i := 0; i < n; i++ {
		if i >= len(gotFills) {
			o := wantFills[i]
			diffs = append(diffs, fmt.Sprintf("fill #%d missing in engine; oracle=%s %s buy=%v qty=%s", i, o.date, o.sym, o.buy, wp11OracleFmt(o.qty)))
			continue
		}
		f := gotFills[i]
		got := fmt.Sprintf("%s|%s|%v|%s|%s|%s|%s", f.date, f.sym, f.buy, wp11OracleFmt(f.qty), wp11OracleFmt(f.notional), wp11OracleFmt(f.fee), wp11OracleFmt(f.tax))
		if i >= len(wantFills) {
			diffs = append(diffs, fmt.Sprintf("fill #%d missing in oracle; engine=%s", i, got))
			continue
		}
		o := wantFills[i]
		want := fmt.Sprintf("%s|%s|%v|%s|%s|%s|%s", o.date, o.sym, o.buy, wp11OracleFmt(o.qty), wp11OracleFmt(o.notional), wp11OracleFmt(o.fee), wp11OracleFmt(o.tax))
		if got != want {
			diffs = append(diffs, fmt.Sprintf("fill #%d engine=%s oracle=%s", i, got, want))
		}
	}
	return diffs
}

func wp11CompareEquity(gotEq []timeline.EquityPoint, wantEq []wp11OracleEquity) []string {
	var diffs []string
	if len(gotEq) != len(wantEq) {
		diffs = append(diffs, fmt.Sprintf("equity curve length engine=%d oracle=%d", len(gotEq), len(wantEq)))
	}
	for i := 0; i < min(len(gotEq), len(wantEq)); i++ {
		e, o := gotEq[i], wantEq[i]
		got := fmt.Sprintf("%d|%s", e.AvailUs, e.Equity.String())
		want := fmt.Sprintf("%d|%s", o.us, wp11OracleFmt(o.equity))
		if got != want {
			diffs = append(diffs, fmt.Sprintf("equity step %d engine=%s oracle=%s", i, got, want))
		}
	}
	return diffs
}

func wp11CompareRejects(gotRej, wantRej []wp11OracleReject) []string {
	eng := map[string]string{}
	for _, r := range gotRej {
		eng[r.id] += fmt.Sprintf("%d:%s;", r.us, r.reason)
	}
	ora := map[string]string{}
	for _, r := range wantRej {
		ora[r.id] += fmt.Sprintf("%d:%s;", r.us, r.reason)
	}
	var diffs []string
	for id, v := range eng {
		if ora[id] != v {
			diffs = append(diffs, fmt.Sprintf("reject %s engine=%s oracle=%s", id, v, ora[id]))
		}
	}
	for id, v := range ora {
		if _, ok := eng[id]; !ok {
			diffs = append(diffs, fmt.Sprintf("reject %s engine=<none> oracle=%s", id, v))
		}
	}
	sort.Strings(diffs)
	return diffs
}

func wp11CompareLedger(tel *wp11Telemetry, or wp11OracleResult) []string {
	var diffs []string
	for _, kv := range []struct {
		name        string
		got, oracle *big.Int
	}{
		{"fees", tel.fees, or.fees},
		{"taxes", tel.taxes, or.taxes},
		{"realized", tel.realized, or.realized},
		{"dividends", tel.dividends, or.dividends},
	} {
		if kv.got.Cmp(kv.oracle) != 0 {
			diffs = append(diffs, fmt.Sprintf("final %s engine=%s oracle=%s", kv.name, wp11OracleFmt(kv.got), wp11OracleFmt(kv.oracle)))
		}
	}
	return diffs
}

func wp11ComparePositions(tel *wp11Telemetry, or wp11OracleResult) []string {
	var diffs []string
	for sym, q := range tel.posQty {
		if q.Sign() == 0 {
			continue
		}
		op := or.positions[sym]
		if op == nil {
			diffs = append(diffs, "engine-only position "+sym)
			continue
		}
		if op.qty.Cmp(q) != 0 {
			diffs = append(diffs, fmt.Sprintf("position %s qty engine=%s oracle=%s", sym, wp11OracleFmt(q), wp11OracleFmt(op.qty)))
		}
		if !or.splitHeld[sym] {
			cost := tel.posCost[sym]
			if cost == nil {
				cost = wp11Int(0)
			}
			if op.basis.Cmp(cost) != 0 {
				diffs = append(diffs, fmt.Sprintf("position %s basis engine=%s oracle=%s", sym, wp11OracleFmt(cost), wp11OracleFmt(op.basis)))
			}
		}
	}
	for sym := range or.positions {
		if tel.posQty[sym] == nil || tel.posQty[sym].Sign() == 0 {
			diffs = append(diffs, "oracle-only position "+sym)
		}
	}
	sort.Strings(diffs)
	return diffs
}
