package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

const wp11Scale = fixed.Scale

var wp11KST = time.FixedZone("KST", 9*3600)

type wp11JSONBar struct {
	RawOpen       string `json:"raw_open"`
	RawHigh       string `json:"raw_high"`
	RawLow        string `json:"raw_low"`
	RawClose      string `json:"raw_close"`
	PrevClose     string `json:"prev_close"`
	Volume        string `json:"volume"`
	IsHalted      bool   `json:"is_halted"`
	IsDelisted    bool   `json:"is_delisted"`
	VerifiedRaw   bool   `json:"verified_raw"`
	IsVITriggered bool   `json:"is_vi_triggered,omitempty"`
}

type wp11JSONCorpAction struct {
	ActionKind   string `json:"action_kind"`
	Num          int64  `json:"num,omitempty"`
	Den          int64  `json:"den,omitempty"`
	CashPerShare string `json:"cash_per_share,omitempty"`
}

type wp11JSONSeries struct {
	Series string `json:"series"`
	Unit   string `json:"unit"`
	Value  int64  `json:"value"`
}

type wp11JSONRecord struct {
	Kind        string              `json:"kind"`
	Date        string              `json:"date"`
	EventTs     int64               `json:"event_ts"`
	AvailableTs int64               `json:"available_ts"`
	ReceivedTs  int64               `json:"received_ts"`
	Symbol      string              `json:"symbol"`
	Market      string              `json:"market,omitempty"`
	Bar         *wp11JSONBar        `json:"bar,omitempty"`
	CorpAction  *wp11JSONCorpAction `json:"corp_action,omitempty"`
	Series      *wp11JSONSeries     `json:"series,omitempty"`
}

type wp11OracleDate struct{ y, m, d int }

func wp11ParseOracleDate(s string) (wp11OracleDate, error) {
	tm, err := time.Parse("2006-01-02", s)
	if err != nil {
		return wp11OracleDate{}, err
	}
	return wp11OracleDate{tm.Year(), int(tm.Month()), tm.Day()}, nil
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
func (d wp11OracleDate) daysSince(o wp11OracleDate) int64 {
	return int64(d.utc().Sub(o.utc()) / (24 * time.Hour))
}
func (d wp11OracleDate) addDays(n int) wp11OracleDate {
	t := d.utc().AddDate(0, 0, n)
	return wp11OracleDate{t.Year(), int(t.Month()), t.Day()}
}

func wp11OracleKSTDate(us int64) wp11OracleDate {
	t := time.UnixMicro(us).In(wp11KST)
	return wp11OracleDate{t.Year(), int(t.Month()), t.Day()}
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
	bar         *wp11OracleBar
	ca          *wp11OracleCorpAction
}

func wp11ParseOracleDecimal(s string) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return big.NewInt(0), nil
	}
	neg := s[0] == '-'
	if neg {
		s = s[1:]
	}
	ip, fp, _ := strings.Cut(s, ".")
	if len(fp) > 8 {
		return nil, fmt.Errorf("decimal %q has more than 8 fractional digits", s)
	}
	v, ok := new(big.Int).SetString(ip+fp+strings.Repeat("0", 8-len(fp)), 10)
	if !ok {
		return nil, fmt.Errorf("invalid decimal %q", s)
	}
	if neg {
		v.Neg(v)
	}
	return v, nil
}

func wp11OracleRecordFromJSON(r wp11JSONRecord) (wp11OracleRecord, error) {
	d, err := wp11ParseOracleDate(r.Date)
	if err != nil {
		return wp11OracleRecord{}, err
	}
	out := wp11OracleRecord{kind: r.Kind, date: d, availableUs: r.AvailableTs, symbol: r.Symbol, market: r.Market}
	if r.Bar != nil {
		b := &wp11OracleBar{halted: r.Bar.IsHalted, delisted: r.Bar.IsDelisted, verified: r.Bar.VerifiedRaw, vi: r.Bar.IsVITriggered}
		for _, f := range []struct {
			dst **big.Int
			raw string
		}{{&b.open, r.Bar.RawOpen}, {&b.high, r.Bar.RawHigh}, {&b.low, r.Bar.RawLow}, {&b.close, r.Bar.RawClose}, {&b.prevClose, r.Bar.PrevClose}, {&b.volume, r.Bar.Volume}} {
			v, err := wp11ParseOracleDecimal(f.raw)
			if err != nil {
				return wp11OracleRecord{}, err
			}
			*f.dst = v
		}
		out.bar = b
	}
	if r.CorpAction != nil {
		cps, err := wp11ParseOracleDecimal(r.CorpAction.CashPerShare)
		if err != nil {
			return wp11OracleRecord{}, err
		}
		out.ca = &wp11OracleCorpAction{kind: r.CorpAction.ActionKind, num: r.CorpAction.Num, den: r.CorpAction.Den, cashPerShare: cps}
	}
	return out, nil
}

func wp11ReadOracleRecords(path string) ([]wp11OracleRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []wp11OracleRecord
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var jr wp11JSONRecord
		if err := json.Unmarshal([]byte(line), &jr); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		rec, err := wp11OracleRecordFromJSON(jr)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		out = append(out, rec)
	}
	return out, nil
}

type wp11OracleCalendar map[int]bool

func wp11NewOracleCalendar(extra []wp11OracleDate, streams ...[]wp11OracleRecord) wp11OracleCalendar {
	cal := wp11OracleCalendar{}
	for _, recs := range streams {
		for _, r := range recs {
			if r.kind == "bar" {
				cal[r.date.key()] = true
			}
		}
	}
	for _, d := range extra {
		cal[d.key()] = true
	}
	return cal
}

const wp11OracleCalendarSearchDays = 31

func (c wp11OracleCalendar) addTradingDays(d wp11OracleDate, n int) (wp11OracleDate, bool) {
	cur := d
	for steps := 0; n > 0; steps++ {
		if steps > wp11OracleCalendarSearchDays*n {
			return wp11OracleDate{}, false
		}
		cur = cur.addDays(1)
		if c[cur.key()] {
			n--
		}
	}
	return cur, true
}

func wp11OracleSellTaxBps(market string, settle wp11OracleDate) (int64, error) {
	switch market {
	case "KRX_ETF":
		return 0, nil
	case "KRX_KOSPI", "KRX_KOSDAQ":
	default:
		return 0, fmt.Errorf("oracle has no sell tax for market %q", market)
	}
	switch {
	case settle.key() < 20190603:
		return 30, nil
	case settle.y <= 2020:
		return 25, nil
	case settle.y <= 2022:
		return 23, nil
	case settle.y == 2023:
		return 20, nil
	case settle.y == 2024:
		return 18, nil
	case settle.y == 2025:
		return 15, nil
	}
	return 20, nil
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

func wp11Mul(a, b *big.Int) *big.Int { return new(big.Int).Mul(a, b) }
func wp11Int(v int64) *big.Int       { return big.NewInt(v) }

type wp11OracleLot struct{ qty, basis *big.Int }

type wp11OraclePosition struct {
	qty, basis *big.Int
	lots       []wp11OracleLot
}

type wp11OraclePending struct {
	settle wp11OracleDate
	amt    *big.Int
}

type wp11OracleQueued struct {
	ord       execution.OrderRequest
	submitUs  int64
	barsRem   int
	missing   int
	lastCheck wp11OracleDate
	lastGTC   wp11OracleDate
	gtcSeen   int
}

type wp11OracleFill struct {
	id                string
	submitUs          int64
	date, settle, sym string
	buy               bool
	qty, px, fee, tax *big.Int
}

type wp11OracleEquity struct {
	us                 int64
	date               string
	equity, cash, pend *big.Int
}

type wp11OracleReject struct {
	us     int64
	id     string
	reason string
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
	fills     []wp11OracleFill
	equity    []wp11OracleEquity
	rejects   []wp11OracleReject
	interest  *big.Int
	fees      *big.Int
	taxes     *big.Int
	cash      *big.Int
	realized  *big.Int
	dividends *big.Int
	positions map[string]*wp11OraclePosition
	marks     map[string]*big.Int
	verified  map[string]bool
	splitHeld map[string]bool
	abort     string

	sameSessionBarSkips []string
	capLimited          int
	closingAuctionLocks map[string]int
}

var errWP11OracleUnsupported = errors.New("oracle does not model this input")

func wp11OracleRun(recs []wp11OracleRecord, decisions []engine.DecisionRecord, cal wp11OracleCalendar, p wp11OracleParams) (wp11OracleResult, error) {
	byTs := map[int64][]wp11OracleRecord{}
	var tsList []int64
	for _, r := range recs {
		if r.date.key() >= p.holdout.key() {
			continue
		}
		if r.kind != "bar" && r.kind != "corp_action" && r.kind != "disclosure" && r.kind != "fundamental" && r.kind != "series" {
			return wp11OracleResult{}, fmt.Errorf("%w: record kind %q", errWP11OracleUnsupported, r.kind)
		}
		if _, ok := byTs[r.availableUs]; !ok {
			tsList = append(tsList, r.availableUs)
		}
		byTs[r.availableUs] = append(byTs[r.availableUs], r)
	}
	sort.Slice(tsList, func(i, j int) bool { return tsList[i] < tsList[j] })
	decByUs := map[int64][]execution.OrderRequest{}
	for _, d := range decisions {
		us := int64(d.DecisionTime.Micros())
		decByUs[us] = append(decByUs[us], d.Orders...)
	}
	res := wp11OracleResult{
		positions: map[string]*wp11OraclePosition{}, marks: map[string]*big.Int{}, verified: map[string]bool{}, splitHeld: map[string]bool{},
		closingAuctionLocks: map[string]int{},
		interest:            wp11Int(0), fees: wp11Int(0), taxes: wp11Int(0), realized: wp11Int(0), dividends: wp11Int(0),
	}
	scale := wp11Int(wp11Scale)
	bps := wp11Int(10000)
	cash := wp11Mul(wp11Int(p.initialKRW), scale)
	var pending []wp11OraclePending
	delisted := map[string]bool{}
	seenIDs := map[string]bool{}
	var queue []wp11OracleQueued
	var prevAcct wp11OracleDate
	lastMarket := map[string]string{}
	for _, us := range tsList {
		step := byTs[us]
		var explicit wp11OracleDate
		var bars, acts []wp11OracleRecord
		for _, r := range step {
			switch r.kind {
			case "bar":
				bars = append(bars, r)
				lastMarket[r.symbol] = r.market
				if r.bar.delisted {
					delisted[r.symbol] = true
				}
				if r.date.key() > explicit.key() {
					explicit = r.date
				}
			case "corp_action":
				acts = append(acts, r)
				if r.date.key() > explicit.key() {
					explicit = r.date
				}
			}
		}
		ctxDate := explicit
		if ctxDate.isZero() {
			ctxDate = wp11OracleKSTDate(us)
		}
		acct := prevAcct
		if !explicit.isZero() {
			if acct.isZero() || explicit.key() > acct.key() {
				acct = explicit
			}
		} else {
			cand := wp11OracleKSTDate(us)
			if us < cand.openUs() {
				cand = cand.addDays(-1)
			}
			if acct.isZero() || cand.key() > acct.key() {
				acct = cand
			}
		}
		if !prevAcct.isZero() && acct.key() > prevAcct.key() {
			days := acct.daysSince(prevAcct)
			if cash.Sign() > 0 && p.rateBps > 0 && days > 0 {
				it := wp11OracleFloorDiv(wp11Mul(wp11Mul(cash, wp11Int(p.rateBps)), wp11Int(days)), wp11Int(10000*365))
				cash.Add(cash, it)
				res.interest.Add(res.interest, it)
			}
		}
		var keep []wp11OraclePending
		for _, pe := range pending {
			if pe.settle.key() <= acct.key() {
				cash.Add(cash, pe.amt)
			} else {
				keep = append(keep, pe)
			}
		}
		pending = keep
		for _, a := range acts {
			ca := a.ca
			switch ca.kind {
			case "SPLIT":
				if ca.num == ca.den {
					continue
				}
				var kq []wp11OracleQueued
				for _, q := range queue {
					if q.ord.Symbol != a.symbol {
						kq = append(kq, q)
						continue
					}
					nqt := new(big.Int).Quo(wp11Mul(wp11Int(q.ord.Qty.Ticks()), wp11Int(ca.num)), wp11Int(ca.den))
					nqt = wp11Mul(new(big.Int).Quo(nqt, scale), scale)
					if nqt.Sign() <= 0 {
						res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "canceled_corp_split_zero_qty"})
						continue
					}
					nqty, err := fixed.NewQty(nqt.Int64())
					if err != nil {
						return res, err
					}
					q.ord.Qty = nqty
					kq = append(kq, q)
				}
				queue = kq
				if m, ok := res.marks[a.symbol]; ok && m.Sign() > 0 {
					nm := new(big.Int).Quo(wp11Mul(m, wp11Int(ca.den)), wp11Int(ca.num))
					if nm.Sign() == 0 {
						nm = wp11Int(1)
					}
					res.marks[a.symbol] = nm
				}
				delete(res.verified, a.symbol)
				pos := res.positions[a.symbol]
				if pos == nil {
					continue
				}
				u := wp11Mul(pos.qty, wp11Int(ca.num))
				whole, rem := new(big.Int).QuoRem(u, wp11Mul(scale, wp11Int(ca.den)), new(big.Int))
				if rem.Sign() > 0 && ca.cashPerShare.Sign() <= 0 {
					res.abort = fmt.Sprintf("fractional SPLIT %d:%d of held %s (qty %s) on %s has zero cash_per_share", ca.num, ca.den, a.symbol, wp11OracleFmt(pos.qty), a.date.iso())
					res.cash = cash
					return res, nil
				}
				cil := wp11Int(0)
				if rem.Sign() > 0 {
					cil = new(big.Int).Quo(wp11Mul(ca.cashPerShare, rem), wp11Mul(scale, wp11Int(ca.den)))
				}
				cash.Add(cash, cil)
				if len(pos.lots) != 1 {
					res.splitHeld[a.symbol] = true
				}
				if whole.Sign() == 0 {
					res.realized.Add(res.realized, new(big.Int).Sub(cil, pos.basis))
					delete(res.positions, a.symbol)
					continue
				}
				cilBasis := wp11Int(0)
				if rem.Sign() > 0 {
					remKeep := new(big.Int).Sub(u, rem)
					for _, lot := range pos.lots {
						ui := wp11Mul(lot.qty, wp11Int(ca.num))
						if remKeep.Sign() == 0 {
							cilBasis.Add(cilBasis, lot.basis)
							continue
						}
						take := new(big.Int).Set(ui)
						if take.Cmp(remKeep) > 0 {
							take.Set(remKeep)
						}
						remKeep.Sub(remKeep, take)
						if take.Cmp(ui) < 0 {
							keepBasis := new(big.Int).Quo(wp11Mul(lot.basis, take), ui)
							cilBasis.Add(cilBasis, new(big.Int).Sub(lot.basis, keepBasis))
						}
					}
					res.realized.Add(res.realized, new(big.Int).Sub(cil, cilBasis))
				}
				pos.qty = wp11Mul(whole, scale)
				pos.basis.Sub(pos.basis, cilBasis)
				pos.lots = []wp11OracleLot{{new(big.Int).Set(pos.qty), new(big.Int).Set(pos.basis)}}
			case "CASH_DIVIDEND":
				if pos := res.positions[a.symbol]; pos != nil {
					div := wp11OracleFloorDiv(wp11Mul(ca.cashPerShare, pos.qty), scale)
					cash.Add(cash, div)
					res.dividends.Add(res.dividends, div)
				}
			case "DELIST":
				delisted[a.symbol] = true
				if pos := res.positions[a.symbol]; pos != nil {
					proceeds := wp11OracleFloorDiv(wp11Mul(ca.cashPerShare, pos.qty), scale)
					cash.Add(cash, proceeds)
					res.realized.Add(res.realized, new(big.Int).Sub(proceeds, pos.basis))
					delete(res.positions, a.symbol)
				}
				delete(res.marks, a.symbol)
				delete(res.verified, a.symbol)
			default:
				if res.positions[a.symbol] != nil {
					return res, fmt.Errorf("%w: corp action %s on held %s", errWP11OracleUnsupported, ca.kind, a.symbol)
				}
			}
		}
		for _, b := range bars {
			br := b.bar
			valid := br.verified && !br.delisted && !br.halted && !br.vi && br.volume.Sign() > 0 &&
				br.open.Sign() > 0 && br.high.Sign() > 0 && br.low.Sign() > 0 && br.close.Sign() > 0 &&
				br.low.Cmp(br.open) <= 0 && br.low.Cmp(br.close) <= 0 && br.open.Cmp(br.high) <= 0 && br.close.Cmp(br.high) <= 0 &&
				wp11OracleOnGrid(br.close, b.market, b.date) && !delisted[b.symbol]
			if valid {
				res.marks[b.symbol] = br.close
				res.verified[b.symbol] = true
				continue
			}
			delete(res.verified, b.symbol)
			if _, has := res.marks[b.symbol]; !has && br.close.Sign() > 0 && (!delisted[b.symbol] || res.positions[b.symbol] != nil) {
				res.marks[b.symbol] = br.close
			}
		}
		barBySym := map[string]wp11OracleRecord{}
		for _, b := range bars {
			barBySym[b.symbol] = b
		}
		capUsed := map[string]*big.Int{}
		var nq []wp11OracleQueued
		for _, q := range queue {
			sym := q.ord.Symbol
			b, has := barBySym[sym]
			if delisted[sym] {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "delisted"})
				continue
			}
			if has && !p.allowSubmitSessionFill && b.date.openUs() <= q.submitUs {
				has = false
				res.sameSessionBarSkips = append(res.sameSessionBarSkips, q.ord.ClientOrderID)
			}
			if !has {
				mkt := lastMarket[sym]
				eligible := false
				for _, sb := range bars {
					if sb.date.openUs() > q.submitUs && sb.market == mkt {
						eligible = true
						break
					}
				}
				if eligible && ctxDate.key() > q.lastCheck.key() {
					q.lastCheck = ctxDate
					q.missing++
					if q.missing >= max(5, p.delay+4) {
						res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "expired_missing_bar"})
						continue
					}
				}
				nq = append(nq, q)
				continue
			}
			bd := b.date
			q.missing = 0
			q.lastCheck = bd
			q.barsRem--
			if q.barsRem > 0 {
				nq = append(nq, q)
				continue
			}
			isBuy := q.ord.Side == ledger.SideBuy
			if q.ord.Qty.Ticks()%wp11Scale != 0 {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "fractional_krx_qty"})
				continue
			}
			pos := res.positions[sym]
			if q.ord.ReduceOnly {
				if pos == nil {
					res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "reduce_only_no_position"})
					continue
				}
				if wp11Int(q.ord.Qty.Ticks()).Cmp(pos.qty) > 0 {
					res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "reduce_only_exceeds_position"})
					continue
				}
			}
			br := b.bar
			o, h, l, c, pc := br.open, br.high, br.low, br.close, br.prevClose
			hyg := ""
			switch {
			case br.delisted:
				hyg = "delisted"
			case o.Sign() == 0 || h.Sign() == 0 || l.Sign() == 0 || c.Sign() == 0:
				hyg = "zero_price"
			case l.Cmp(o) > 0 || l.Cmp(c) > 0 || o.Cmp(h) > 0 || c.Cmp(h) > 0:
				hyg = "invalid_ohlc"
			case br.halted || br.volume.Sign() == 0:
				hyg = "halted"
			case br.vi:
				hyg = "vi_halt"
			case !br.verified:
				hyg = "unverified_raw_price"
			case !wp11OracleOnGrid(o, b.market, bd) || !wp11OracleOnGrid(h, b.market, bd) || !wp11OracleOnGrid(l, b.market, bd) || !wp11OracleOnGrid(c, b.market, bd):
				hyg = "tick_grid_distorted"
			case o.Cmp(h) == 0 && h.Cmp(l) == 0 && l.Cmp(c) == 0:
				switch {
				case pc.Sign() == 0:
					hyg = "missing_prev_close"
				case isBuy && c.Cmp(pc) > 0 && new(big.Int).Quo(wp11Mul(new(big.Int).Sub(c, pc), bps), pc).Int64() >= 2900:
					hyg = "limit_up_lock"
				case !isBuy && pc.Cmp(c) > 0 && new(big.Int).Quo(wp11Mul(new(big.Int).Sub(pc, c), bps), pc).Int64() >= 2900:
					hyg = "limit_down_lock"
				}
			}
			if hyg != "" {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, hyg})
				continue
			}
			if q.ord.TIF == execution.TIFMOC && !p.skipClosingAuctionLock {
				if lock := wp11OracleClosingAuctionLock(br, b.market, bd, isBuy); lock != "" {
					res.closingAuctionLocks[lock]++
					res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, lock})
					continue
				}
			}
			if q.ord.Type != execution.OrderMarket {
				return res, fmt.Errorf("%w: order type %v", errWP11OracleUnsupported, q.ord.Type)
			}
			base := o
			if q.ord.TIF == execution.TIFMOC {
				base = c
			}
			delta := wp11OracleCeilDiv(wp11Mul(base, wp11Int(p.slipBps)), bps)
			px := new(big.Int)
			if isBuy {
				px.Add(base, delta)
			} else {
				px.Sub(base, delta)
				if px.Sign() < 1 {
					px = wp11Int(1)
				}
			}
			qty := wp11Int(q.ord.Qty.Ticks())
			partial := false
			capBps := p.maxPartBps
			switch {
			case p.etfLiquidityProvider && b.market == "KRX_ETF":
				capBps = 1_000_000_000
			case capBps == 0 && p.zeroCapUnbounded:
				capBps = 1_000_000_000
			case capBps == 0:
				capBps = 10000
			}
			capQty := new(big.Int).Quo(wp11Mul(br.volume, wp11Int(capBps)), bps)
			capQty = wp11Mul(new(big.Int).Quo(capQty, scale), scale)
			if capUsed[sym] == nil {
				capUsed[sym] = wp11Int(0)
			}
			avail := new(big.Int).Sub(capQty, capUsed[sym])
			if avail.Sign() <= 0 || qty.Cmp(avail) > 0 {
				res.capLimited++
			}
			if avail.Sign() <= 0 {
				if q.ord.TIF == execution.TIFGTC {
					if bd.key() > q.lastGTC.key() {
						q.lastGTC = bd
						q.gtcSeen++
					}
					if q.gtcSeen >= 20 {
						res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "expired_gtc_ttl"})
						continue
					}
					q.barsRem = 1
					nq = append(nq, q)
					continue
				}
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "participation_cap_exceeded"})
				continue
			}
			if qty.Cmp(avail) > 0 {
				qty = avail
				partial = true
			}
			if !isBuy && (pos == nil || qty.Cmp(pos.qty) > 0) {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "short_disabled"})
				continue
			}
			var notional *big.Int
			if isBuy {
				notional = wp11OracleCeilDiv(wp11Mul(px, qty), scale)
			} else {
				notional = wp11OracleFloorDiv(wp11Mul(px, qty), scale)
			}
			if notional.Sign() <= 0 {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "zero_notional"})
				continue
			}
			feeBps := p.sellFeeBps
			if isBuy {
				feeBps = p.buyFeeBps
			}
			fee := wp11OracleCeilDiv(wp11Mul(notional, wp11Int(feeBps)), bps)
			settle := bd
			tax := wp11Int(0)
			if !isBuy {
				s, ok := cal.addTradingDays(bd, 2)
				if !ok {
					return res, fmt.Errorf("oracle calendar has no T+2 session after %s", bd.iso())
				}
				settle = s
				taxBps, err := wp11OracleSellTaxBps(b.market, settle)
				if err != nil {
					return res, err
				}
				tax = wp11OracleCeilDiv(wp11Mul(notional, wp11Int(taxBps)), bps)
			}
			if isBuy {
				out := new(big.Int).Add(notional, fee)
				if cash.Cmp(out) < 0 {
					res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "insufficient_cash"})
					continue
				}
				cash.Sub(cash, out)
				if pos == nil {
					pos = &wp11OraclePosition{qty: wp11Int(0), basis: wp11Int(0)}
					res.positions[sym] = pos
				}
				pos.qty.Add(pos.qty, qty)
				pos.basis.Add(pos.basis, notional)
				pos.lots = append(pos.lots, wp11OracleLot{new(big.Int).Set(qty), new(big.Int).Set(notional)})
			} else {
				net := new(big.Int).Sub(notional, fee)
				net.Sub(net, tax)
				removed := new(big.Int)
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
				if toSell.Sign() != 0 {
					return res, fmt.Errorf("oracle lot ledger for %s cannot cover sell of %s", sym, qty)
				}
				pos.lots = remaining
				res.realized.Add(res.realized, new(big.Int).Sub(notional, removed))
				pos.basis.Sub(pos.basis, removed)
				pos.qty.Sub(pos.qty, qty)
				if pos.qty.Sign() == 0 {
					delete(res.positions, sym)
				}
				if net.Sign() > 0 && settle.key() > bd.key() {
					pending = append(pending, wp11OraclePending{settle, net})
				} else {
					cash.Add(cash, net)
				}
			}
			res.fees.Add(res.fees, fee)
			res.taxes.Add(res.taxes, tax)
			res.fills = append(res.fills, wp11OracleFill{id: q.ord.ClientOrderID, submitUs: q.submitUs, date: bd.iso(), settle: settle.iso(), sym: sym, buy: isBuy, qty: qty, px: px, fee: fee, tax: tax})
			if capUsed[sym] == nil {
				capUsed[sym] = wp11Int(0)
			}
			capUsed[sym].Add(capUsed[sym], qty)
			if !partial {
				continue
			}
			rem := new(big.Int).Sub(wp11Int(q.ord.Qty.Ticks()), qty)
			if q.ord.TIF != execution.TIFGTC || rem.Sign() <= 0 {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "partial_fill_participation_cap"})
				continue
			}
			rq, err := fixed.NewQty(rem.Int64())
			if err != nil {
				return res, err
			}
			q.ord.Qty = rq
			if bd.key() > q.lastGTC.key() {
				q.lastGTC = bd
				q.gtcSeen++
			}
			if q.gtcSeen >= 20 {
				res.rejects = append(res.rejects, wp11OracleReject{us, q.ord.ClientOrderID, "expired_gtc_ttl"})
				continue
			}
			q.barsRem = 1
			nq = append(nq, q)
		}
		queue = nq
		for _, ord := range decByUs[us] {
			reason := ""
			switch {
			case ord.ClientOrderID == "":
				reason = "empty_client_order_id"
			case seenIDs[ord.ClientOrderID]:
				reason = "duplicate_client_order_id"
			}
			if reason == "" {
				seenIDs[ord.ClientOrderID] = true
				switch {
				case delisted[ord.Symbol]:
					reason = "delisted"
				case ord.Qty.Ticks() <= 0:
					reason = "zero_qty"
				case ord.Qty.Ticks()%wp11Scale != 0:
					reason = "fractional_krx_qty"
				case ord.ReduceOnly && ord.Side != ledger.SideSell:
					reason = "reduce_only_buy_forbidden"
				}
			}
			if reason != "" {
				res.rejects = append(res.rejects, wp11OracleReject{us, ord.ClientOrderID, reason})
				continue
			}
			queue = append(queue, wp11OracleQueued{ord: ord, submitUs: us, barsRem: p.delay, lastCheck: ctxDate})
		}
		eq := new(big.Int).Set(cash)
		pend := wp11Int(0)
		for _, pe := range pending {
			pend.Add(pend, pe.amt)
		}
		eq.Add(eq, pend)
		for sym, pos := range res.positions {
			m, ok := res.marks[sym]
			if !ok {
				return res, fmt.Errorf("oracle has no mark for held %s at %d", sym, us)
			}
			eq.Add(eq, new(big.Int).Quo(wp11Mul(m, pos.qty), scale))
		}
		res.equity = append(res.equity, wp11OracleEquity{us, acct.iso(), eq, new(big.Int).Set(cash), pend})
		prevAcct = acct
	}
	res.cash = cash
	return res, nil
}

func wp11OracleFmt(v *big.Int) string {
	if !v.IsInt64() {
		return "overflow:" + v.String()
	}
	return fixed.FormatDecimal(v.Int64())
}

func wp11NormalizeEngineRejectReason(s string) string {
	switch {
	case strings.Contains(s, "insufficient settled cash"), strings.Contains(s, "insufficient cash"):
		return "insufficient_cash"
	case strings.Contains(s, "zero notional"):
		return "zero_notional"
	}
	return s
}

func wp11CompareEngineWithOracle(res *engine.RunResult, or wp11OracleResult) []string {
	var diffs []string
	n := max(len(res.Fills), len(or.fills))
	for i := 0; i < n; i++ {
		if i >= len(res.Fills) {
			o := or.fills[i]
			diffs = append(diffs, fmt.Sprintf("fill #%d missing in engine; oracle=%s %s buy=%v qty=%s", i, o.date, o.sym, o.buy, wp11OracleFmt(o.qty)))
			continue
		}
		f := res.Fills[i]
		got := fmt.Sprintf("%s|%s|%s|%v|%s|%s|%s|%s", f.Date.ISO(), f.SettleDate.ISO(), f.Symbol, f.Side == ledger.SideBuy, fixed.FormatDecimal(f.Qty.Ticks()), fixed.FormatDecimal(f.Price.Ticks()), fixed.FormatDecimal(f.Fee.Ticks()), fixed.FormatDecimal(f.Tax.Ticks()))
		if i >= len(or.fills) {
			diffs = append(diffs, fmt.Sprintf("fill #%d missing in oracle; engine=%s", i, got))
			continue
		}
		o := or.fills[i]
		want := fmt.Sprintf("%s|%s|%s|%v|%s|%s|%s|%s", o.date, o.settle, o.sym, o.buy, wp11OracleFmt(o.qty), wp11OracleFmt(o.px), wp11OracleFmt(o.fee), wp11OracleFmt(o.tax))
		if got != want {
			diffs = append(diffs, fmt.Sprintf("fill #%d engine=%s oracle=%s", i, got, want))
		}
	}
	if len(res.EquityCurve) != len(or.equity) {
		diffs = append(diffs, fmt.Sprintf("equity curve length engine=%d oracle=%d", len(res.EquityCurve), len(or.equity)))
	}
	for i := 0; i < min(len(res.EquityCurve), len(or.equity)); i++ {
		e := res.EquityCurve[i]
		o := or.equity[i]
		got := fmt.Sprintf("%d|%s|%s|%s|%s", e.DecisionTime.Micros(), e.Date.ISO(), fixed.FormatDecimal(e.Equity.Ticks()), fixed.FormatDecimal(e.Cash.Ticks()), fixed.FormatDecimal(e.PendingCash.Ticks()))
		want := fmt.Sprintf("%d|%s|%s|%s|%s", o.us, o.date, wp11OracleFmt(o.equity), wp11OracleFmt(o.cash), wp11OracleFmt(o.pend))
		if got != want {
			diffs = append(diffs, fmt.Sprintf("equity step %d engine=%s oracle=%s", i, got, want))
		}
	}
	engineRejects := map[string]string{}
	for _, r := range res.RejectedOrders {
		engineRejects[r.ClientOrderID] += fmt.Sprintf("%d:%s;", r.DecisionTime.Micros(), wp11NormalizeEngineRejectReason(r.Reason))
	}
	oracleRejects := map[string]string{}
	for _, r := range or.rejects {
		oracleRejects[r.id] += fmt.Sprintf("%d:%s;", r.us, r.reason)
	}
	var rejectDiffs []string
	for id, v := range engineRejects {
		if oracleRejects[id] != v {
			rejectDiffs = append(rejectDiffs, fmt.Sprintf("reject %s engine=%s oracle=%s", id, v, oracleRejects[id]))
		}
	}
	for id, v := range oracleRejects {
		if _, ok := engineRejects[id]; !ok {
			rejectDiffs = append(rejectDiffs, fmt.Sprintf("reject %s engine=<none> oracle=%s", id, v))
		}
	}
	sort.Strings(rejectDiffs)
	diffs = append(diffs, rejectDiffs...)
	fl := res.FinalLedger
	for _, kv := range []struct {
		name   string
		engine int64
		oracle *big.Int
	}{
		{"cash", fl.Cash.Ticks(), or.cash},
		{"interest", fl.InterestEarned.Ticks(), or.interest},
		{"fees", fl.FeesPaid.Ticks(), or.fees},
		{"taxes", fl.TaxesPaid.Ticks(), or.taxes},
		{"realized", fl.RealizedPnL.Ticks(), or.realized},
		{"dividends", fl.DividendsEarned.Ticks(), or.dividends},
	} {
		if !kv.oracle.IsInt64() || kv.oracle.Int64() != kv.engine {
			diffs = append(diffs, fmt.Sprintf("final %s engine=%s oracle=%s", kv.name, fixed.FormatDecimal(kv.engine), wp11OracleFmt(kv.oracle)))
		}
	}
	var posDiffs []string
	for sym, p := range fl.Positions {
		op := or.positions[sym]
		if op == nil {
			posDiffs = append(posDiffs, "engine-only position "+sym)
			continue
		}
		if op.qty.Int64() != p.Qty.Ticks() {
			posDiffs = append(posDiffs, fmt.Sprintf("position %s qty engine=%d oracle=%s", sym, p.Qty.Ticks(), op.qty))
		}
		if !or.splitHeld[sym] && op.basis.Int64() != p.CostBasisTicks {
			posDiffs = append(posDiffs, fmt.Sprintf("position %s basis engine=%d oracle=%s", sym, p.CostBasisTicks, op.basis))
		}
		em := res.Marks[sym]
		if om := or.marks[sym]; om == nil || om.Int64() != em.Ticks() || or.verified[sym] != res.VerifiedMarks[sym] {
			posDiffs = append(posDiffs, fmt.Sprintf("position %s mark engine=%d/%v oracle=%v/%v", sym, em.Ticks(), res.VerifiedMarks[sym], om, or.verified[sym]))
		}
	}
	for sym := range or.positions {
		if fl.Positions[sym] == nil {
			posDiffs = append(posDiffs, "oracle-only position "+sym)
		}
	}
	sort.Strings(posDiffs)
	return append(diffs, posDiffs...)
}
