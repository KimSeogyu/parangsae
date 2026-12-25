package main

import (
	"fmt"
	"math/big"
	"sort"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp11AuditBarCalendar(recs []wp11OracleRecord, isTradingDay func(timeline.Date) bool) []string {
	symbolsByDay := map[int][]string{}
	var first, last wp11OracleDate
	for _, r := range recs {
		if r.kind != "bar" {
			continue
		}
		symbolsByDay[r.date.key()] = append(symbolsByDay[r.date.key()], r.symbol)
		if first.isZero() || r.date.key() < first.key() {
			first = r.date
		}
		if r.date.key() > last.key() {
			last = r.date
		}
	}
	if first.isZero() {
		return []string{"stream has no bars"}
	}
	var issues []string
	for d := first; d.key() <= last.key(); d = d.addDays(1) {
		syms := symbolsByDay[d.key()]
		trading := isTradingDay(d.timeline())
		switch {
		case trading && len(syms) == 0:
			issues = append(issues, fmt.Sprintf("%s is a KRX trading day but no symbol has a bar", d.iso()))
		case !trading && len(syms) > 0:
			sort.Strings(syms)
			issues = append(issues, fmt.Sprintf("%s is not a KRX trading day but has bars for %s", d.iso(), strings.Join(syms, ",")))
		}
	}
	return issues
}

const (
	filingWindowSessionsBefore = 20
	filingWindowSessionsAfter  = 60
)

func auditFilingWindowCalendar(recs []wp11OracleRecord) []string {
	cal := wp9KRXCal()
	barDays := map[string]map[timeline.Date]bool{}
	symbolsOnClosedDays := map[timeline.Date][]string{}
	delisted := map[string]timeline.Date{}
	var first, last timeline.Date
	for _, r := range recs {
		d := r.date.timeline()
		switch {
		case r.kind == "bar":
			if barDays[r.symbol] == nil {
				barDays[r.symbol] = map[timeline.Date]bool{}
			}
			barDays[r.symbol][d] = true
			if first.IsZero() || d.Before(first) {
				first = d
			}
			if d.After(last) {
				last = d
			}
			if !cal.IsTradingDay(d) {
				symbolsOnClosedDays[d] = append(symbolsOnClosedDays[d], r.symbol)
			}
		case r.kind == "corp_action" && r.ca.kind == "DELIST":
			delisted[r.symbol] = d
		}
	}
	if first.IsZero() {
		return []string{"stream has no bars"}
	}
	var issues []string
	for d, syms := range symbolsOnClosedDays {
		sort.Strings(syms)
		issues = append(issues, fmt.Sprintf("%s is not a KRX trading day but has bars for %s", d.ISO(), strings.Join(syms, ",")))
	}
	reported := map[string]bool{}
	filings := 0
	for _, r := range recs {
		if r.kind != "disclosure" {
			continue
		}
		filings++
		anchor := cal.NextOrSameTradingDay(r.date.timeline())
		end := cal.AddTradingDays(anchor, filingWindowSessionsAfter)
		for d := cal.AddTradingDays(anchor, -filingWindowSessionsBefore); !d.After(end); d = cal.AddTradingDays(d, 1) {
			gone, isDelisted := delisted[r.symbol]
			if d.Before(first) || d.After(last) || (isDelisted && !d.Before(gone)) || barDays[r.symbol][d] {
				continue
			}
			issue := fmt.Sprintf("%s is a KRX trading day inside a filing window of %s but %s has no bar", d.ISO(), r.symbol, r.symbol)
			if !reported[issue] {
				reported[issue] = true
				issues = append(issues, issue)
			}
		}
	}
	if filings == 0 {
		issues = append(issues, "stream has no filings, so no filing window was checked")
	}
	sort.Strings(issues)
	return issues
}

func wp11Int128FromOracleTicks(v *big.Int) (fixed.Int128, bool) {
	p, err := wp11BigIntToInt128(v)
	return p, err == nil
}

func wp11KrxPriceLimitBandWon(prevWon int64, board spec.Board, d timeline.Date) (int64, int64) {
	limitBps := spec.KRXPriceLimitBps(d).Int64()
	up := prevWon * (10000 + limitBps) / 10000
	if step, err := spec.KRXTickSize(wp9Px(up), board, d).WholeInt64(); err == nil && step > 0 {
		up -= up % step
	}
	lowNum := prevWon * (10000 - limitBps)
	down := lowNum / 10000
	if lowNum%10000 != 0 {
		down++
	}
	if step, err := spec.KRXTickSize(wp9Px(down), board, d).WholeInt64(); err == nil && step > 0 && down%step != 0 {
		down += step - down%step
	}
	return up, down
}

const (
	krxLiquidationSessions = 7
	maxResumptionFactor    = 2
)

type bandReference struct {
	date        wp11OracleDate
	close       *big.Int
	halted      bool
	tradedDate  wp11OracleDate
	tradedClose *big.Int
}

func (b bandReference) isPrecedingSessionOf(cal spec.Calendar, d timeline.Date) bool {
	return !b.date.isZero() && cal.AddTradingDays(b.date.timeline(), 1) == d
}

func (b bandReference) after(cal spec.Calendar, r wp11OracleRecord) bandReference {
	next := bandReference{date: r.date, close: r.bar.close, halted: r.bar.halted || r.bar.volume.Sign() == 0}
	if b.isPrecedingSessionOf(cal, r.date.timeline()) {
		next.tradedDate, next.tradedClose = b.tradedDate, b.tradedClose
	}
	if !next.halted {
		next.tradedDate, next.tradedClose = r.date, r.bar.close
	}
	return next
}

func (b bandReference) basePrice(cal spec.Calendar, r wp11OracleRecord, acted bool) (*big.Int, error) {
	precedes := b.isPrecedingSessionOf(cal, r.date.timeline())
	if precedes && !b.halted {
		return b.close, nil
	}
	base := r.bar.prevClose
	if base.Sign() <= 0 {
		return nil, fmt.Errorf("follows a halt or a gap on %s without a prev_close, so its price limit is unknown", b.date.iso())
	}
	if !precedes || b.tradedClose == nil || acted {
		return base, nil
	}
	factor := wp11Int(maxResumptionFactor)
	if base.Cmp(wp11Mul(b.tradedClose, factor)) > 0 || wp11Mul(base, factor).Cmp(b.tradedClose) < 0 {
		return nil, fmt.Errorf("resumes from a halt with prev_close=%s, more than %dx away from the last traded close %s on %s, without a corporate action", wp11OracleFmt(base), maxResumptionFactor, wp11OracleFmt(b.tradedClose), b.tradedDate.iso())
	}
	return base, nil
}

func inLiquidationTrading(cal spec.Calendar, d, delisting timeline.Date) bool {
	return !delisting.IsZero() && d.Before(delisting) && !d.Before(cal.AddTradingDays(delisting, -krxLiquidationSessions))
}

func wp11AuditTickGridAndPriceBand(recs []wp11OracleRecord) []string {
	cal := wp9KRXCal()
	references := map[string]bandReference{}
	actionDays := map[string][]wp11OracleDate{}
	delistings := map[string]timeline.Date{}
	for _, r := range recs {
		if r.kind != "corp_action" {
			continue
		}
		actionDays[r.symbol] = append(actionDays[r.symbol], r.date)
		if r.ca.kind == "DELIST" {
			delistings[r.symbol] = r.date.timeline()
		}
	}
	actionBetween := func(sym string, after, upTo wp11OracleDate) bool {
		for _, d := range actionDays[sym] {
			if d.key() > after.key() && d.key() <= upTo.key() {
				return true
			}
		}
		return false
	}
	scale := wp11Int(wp11Scale)
	var issues []string
	for _, r := range recs {
		if r.kind != "bar" {
			continue
		}
		if r.market == "US" || r.market == "BINANCE" {
			continue
		}
		board, ok := wp11BoardFromOracleMarket(r.market)
		if !ok {
			issues = append(issues, fmt.Sprintf("%s %s has unknown market %q", r.symbol, r.date.iso(), r.market))
			continue
		}
		b := r.bar
		ref, hasRef := references[r.symbol]
		references[r.symbol] = ref.after(cal, r)
		if b.halted || b.volume.Sign() == 0 {
			continue
		}
		d := r.date.timeline()
		for _, px := range []struct {
			name string
			v    *big.Int
		}{{"open", b.open}, {"high", b.high}, {"low", b.low}, {"close", b.close}} {
			p, ok := wp11Int128FromOracleTicks(px.v)
			if !ok || !spec.IsOnKRXTickGrid(p, board, d) {
				issues = append(issues, fmt.Sprintf("%s %s %s=%s is off the %s tick grid", r.symbol, r.date.iso(), px.name, wp11OracleFmt(px.v), r.market))
				break
			}
		}
		if !hasRef || ref.close.Sign() <= 0 || actionBetween(r.symbol, ref.date, r.date) || inLiquidationTrading(cal, d, delistings[r.symbol]) {
			continue
		}
		base, err := ref.basePrice(cal, r, actionBetween(r.symbol, ref.tradedDate, r.date))
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s %s %v", r.symbol, r.date.iso(), err))
			continue
		}
		prevWon := new(big.Int).Quo(base, scale).Int64()
		up, down := wp11KrxPriceLimitBandWon(prevWon, board, d)
		highWon := new(big.Int).Quo(b.high, scale).Int64()
		lowWon := new(big.Int).Quo(b.low, scale).Int64()
		if highWon > up || lowWon < down {
			issues = append(issues, fmt.Sprintf("%s %s high=%d low=%d outside the price-limit band [%d,%d] from previous close %d on %s", r.symbol, r.date.iso(), highWon, lowWon, down, up, prevWon, ref.date.iso()))
		}
	}
	return issues
}

func wp11AuditFixtureBar(t *testing.T, sym, market, date string, o, h, l, c, vol int64) wp11OracleRecord {
	t.Helper()
	d := wp11MustOracleDate(t, date)
	board, _ := wp11BoardFromOracleMarket(market)
	return wp11OracleRecord{
		kind: "bar", date: d, availableUs: d.closeUs(), symbol: sym, market: market, board: board,
		bar: &wp11OracleBar{
			open: wp11Mul(wp11Int(o), wp11Int(wp11Scale)), high: wp11Mul(wp11Int(h), wp11Int(wp11Scale)),
			low: wp11Mul(wp11Int(l), wp11Int(wp11Scale)), close: wp11Mul(wp11Int(c), wp11Int(wp11Scale)),
			prevClose: wp11Int(0), volume: wp11Mul(wp11Int(vol), wp11Int(wp11Scale)),
			verified: true, halted: vol == 0,
		},
	}
}

func wp11AuditFixtureAction(t *testing.T, sym, date string) wp11OracleRecord {
	t.Helper()
	d := wp11MustOracleDate(t, date)
	return wp11OracleRecord{
		kind: "corp_action", date: d, availableUs: d.openUs(), symbol: sym, market: "KRX_KOSPI", board: spec.BoardKOSPI,
		ca: &wp11OracleCorpAction{kind: "SPLIT", num: 10, den: 1, cashPerShare: wp11Mul(wp11Int(1000), wp11Int(wp11Scale))},
	}
}

func wp11AssertAuditIssues(t *testing.T, name string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s issues:\n got: %q\nwant: %q", name, got, want)
	}
}

func TestWP11BarCalendarAuditFindsBarsOnClosedDaysAndMissingSessions(t *testing.T) {
	t.Parallel()
	cal := wp9KRXCal()
	recs := []wp11OracleRecord{
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-20", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-23", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100020", "KRX_KOSPI", "2023-01-26", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-28", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100020", "KRX_KOSPI", "2023-01-30", 5000, 5000, 5000, 5000, 10),
	}
	wp11AssertAuditIssues(t, "calendar", wp11AuditBarCalendar(recs, cal.IsTradingDay), []string{
		"2023-01-23 is not a KRX trading day but has bars for 100010",
		"2023-01-25 is a KRX trading day but no symbol has a bar",
		"2023-01-27 is a KRX trading day but no symbol has a bar",
		"2023-01-28 is not a KRX trading day but has bars for 100010",
	})
	clean := []wp11OracleRecord{recs[0], recs[2], recs[4]}
	clean = append(clean,
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-25", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-27", 5000, 5000, 5000, 5000, 10),
	)
	wp11AssertAuditIssues(t, "clean calendar", wp11AuditBarCalendar(clean, cal.IsTradingDay), nil)
}

func TestWP11TickGridAndPriceBandAuditFindsViolations(t *testing.T) {
	t.Parallel()
	recs := []wp11OracleRecord{
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-02-01", 10000, 10100, 9900, 10000, 1000),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-02-02", 10000, 13000, 9900, 12990, 1000),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-02-03", 12990, 16890, 12990, 16880, 1000),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-02-06", 16880, 16880, 16880, 16881, 1000),
		wp11AuditFixtureBar(t, "100020", "KRX_KOSDAQ", "2022-12-28", 60000, 60000, 60000, 60000, 1000),
		wp11AuditFixtureBar(t, "100020", "KRX_KOSDAQ", "2022-12-29", 60000, 60050, 60000, 60000, 1000),
		wp11AuditFixtureBar(t, "100030", "KRX_KOSPI", "2023-02-01", 100000, 100000, 100000, 100000, 1000),
		wp11AuditFixtureBar(t, "100030", "KRX_KOSPI", "2023-02-02", 100000, 100000, 100000, 100000, 0),
		wp11AuditFixtureAction(t, "100030", "2023-02-04"),
		wp11AuditFixtureBar(t, "100030", "KRX_KOSPI", "2023-02-06", 10000, 10100, 9900, 10000, 1000),
		wp11AuditFixtureBar(t, "100030", "KRX_KOSPI", "2023-02-07", 10000, 10100, 6990, 7000, 1000),
		wp11AuditFixtureBar(t, "100040", "", "2023-02-01", 10001, 19000, 9900, 10000, 1000),
		wp11AuditFixtureBar(t, "100050", "BOGUS", "2023-02-01", 10001, 19000, 9900, 10000, 1000),
		wp11AuditFixtureBar(t, "AAPL", "US", "2023-02-01", 10001, 10001, 10001, 10001, 1000),
		wp11AuditFixtureBar(t, "AAPL", "US", "2023-02-02", 10001, 19000, 9900, 19000, 1000),
	}
	wp11AssertAuditIssues(t, "tick/band", wp11AuditTickGridAndPriceBand(recs), []string{
		"100010 2023-02-03 high=16890 low=12990 outside the price-limit band [9100,16880] from previous close 12990 on 2023-02-02",
		"100010 2023-02-06 close=16881 is off the KRX_KOSPI tick grid",
		"100020 2022-12-29 high=60050 is off the KRX_KOSDAQ tick grid",
		"100030 2023-02-07 high=10100 low=6990 outside the price-limit band [7000,13000] from previous close 10000 on 2023-02-06",
		"100040 2023-02-01 has unknown market \"\"",
		"100050 2023-02-01 has unknown market \"BOGUS\"",
	})
}

func auditFixturePrevClose(t *testing.T, bar wp11OracleRecord, won int64) wp11OracleRecord {
	t.Helper()
	bar.bar.prevClose = wp11Mul(wp11Int(won), wp11Int(wp11Scale))
	return bar
}

func auditFixtureDelisting(t *testing.T, sym, date string) wp11OracleRecord {
	t.Helper()
	rec := wp11AuditFixtureAction(t, sym, date)
	rec.ca.kind = "DELIST"
	return rec
}

func TestPriceBandAuditUsesTheExchangeBasePriceAfterAHaltOrAGap(t *testing.T) {
	t.Parallel()
	bar := func(sym, date string, prev, o, h, l, c, vol int64) wp11OracleRecord {
		return auditFixturePrevClose(t, wp11AuditFixtureBar(t, sym, "KRX_KOSPI", date, o, h, l, c, vol), prev)
	}
	recs := []wp11OracleRecord{
		bar("rebased_by_auction", "2021-12-01", 950, 950, 950, 950, 950, 10),
		bar("rebased_by_auction", "2021-12-02", 950, 950, 950, 950, 950, 0),
		bar("rebased_by_auction", "2021-12-03", 1500, 1500, 1725, 1280, 1415, 10),
		bar("outside_rebased_band", "2021-12-01", 950, 950, 950, 950, 950, 10),
		bar("outside_rebased_band", "2021-12-02", 950, 950, 950, 950, 950, 0),
		bar("outside_rebased_band", "2021-12-03", 1500, 1500, 1955, 1500, 1500, 10),
		bar("consolidated_in_halt", "2023-07-21", 188000, 188000, 188000, 188000, 188000, 10),
		bar("consolidated_in_halt", "2023-07-24", 188000, 188000, 188000, 188000, 188000, 0),
		bar("consolidated_in_halt", "2023-07-25", 188000, 1880000, 1880000, 1880000, 1880000, 0),
		bar("consolidated_in_halt", "2023-07-26", 1880000, 1900000, 1900000, 1900000, 1900000, 10),
		bar("recorded_consolidation", "2023-07-21", 188000, 188000, 188000, 188000, 188000, 10),
		wp11AuditFixtureAction(t, "recorded_consolidation", "2023-07-24"),
		bar("recorded_consolidation", "2023-07-24", 1880000, 1880000, 1880000, 1880000, 1880000, 0),
		bar("recorded_consolidation", "2023-07-25", 1880000, 1900000, 1900000, 1900000, 1900000, 10),
		bar("next_filing_window", "2015-08-10", 10000, 10000, 10000, 10000, 10000, 10),
		bar("next_filing_window", "2017-05-18", 30000, 30000, 39000, 30000, 30000, 10),
		bar("outside_after_gap", "2015-08-10", 10000, 10000, 10000, 10000, 10000, 10),
		bar("outside_after_gap", "2017-05-18", 30000, 30000, 39050, 30000, 30000, 10),
		bar("unknown_base", "2015-08-10", 10000, 10000, 10000, 10000, 10000, 10),
		bar("unknown_base", "2017-05-18", 0, 10000, 10000, 10000, 10000, 10),
		bar("prev_close_is_no_excuse", "2023-02-01", 10000, 10000, 10000, 10000, 10000, 10),
		bar("prev_close_is_no_excuse", "2023-02-02", 20000, 20000, 20000, 20000, 20000, 10),
	}
	wp11AssertAuditIssues(t, "band after halt or gap", wp11AuditTickGridAndPriceBand(recs), []string{
		"outside_rebased_band 2021-12-03 high=1955 low=1500 outside the price-limit band [1050,1950] from previous close 1500 on 2021-12-02",
		"consolidated_in_halt 2023-07-26 resumes from a halt with prev_close=1880000, more than 2x away from the last traded close 188000 on 2023-07-21, without a corporate action",
		"outside_after_gap 2017-05-18 high=39050 low=30000 outside the price-limit band [21000,39000] from previous close 30000 on 2015-08-10",
		"unknown_base 2017-05-18 follows a halt or a gap on 2015-08-10 without a prev_close, so its price limit is unknown",
		"prev_close_is_no_excuse 2023-02-02 high=20000 low=20000 outside the price-limit band [7000,13000] from previous close 10000 on 2023-02-01",
	})
}

func TestPriceBandAuditExemptsOnlyTheSevenSessionsBeforeADelisting(t *testing.T) {
	t.Parallel()
	recs := []wp11OracleRecord{
		wp11AuditFixtureBar(t, "900130", "KRX_KOSDAQ", "2017-07-12", 1000, 1000, 1000, 1000, 10),
		wp11AuditFixtureBar(t, "900130", "KRX_KOSDAQ", "2017-07-13", 1000, 1400, 1000, 1000, 10),
		wp11AuditFixtureBar(t, "900130", "KRX_KOSDAQ", "2017-07-14", 1000, 2000, 500, 1000, 10),
		wp11AuditFixtureBar(t, "900130", "KRX_KOSDAQ", "2017-07-17", 1000, 1000, 1000, 1001, 10),
		wp11AuditFixtureBar(t, "900130", "KRX_KOSDAQ", "2017-07-24", 100, 100, 100, 100, 10),
		auditFixtureDelisting(t, "900130", "2017-07-25"),
	}
	wp11AssertAuditIssues(t, "liquidation trading", wp11AuditTickGridAndPriceBand(recs), []string{
		"900130 2017-07-13 high=1400 low=1000 outside the price-limit band [700,1300] from previous close 1000 on 2017-07-12",
		"900130 2017-07-17 close=1001 is off the KRX_KOSDAQ tick grid",
	})
}

func TestFilingWindowCalendarAuditFindsMissingSessionsAndBarsOnClosedDays(t *testing.T) {
	t.Parallel()
	cal := wp9KRXCal()
	from, to := wp9Date("2023-01-02"), wp9Date("2023-12-28")
	filing := wp11OracleRecord{kind: "disclosure", symbol: "100010", date: wp11MustOracleDate(t, "2023-03-02")}
	lastInWindow := wp9Date("2023-05-30")
	recs := []wp11OracleRecord{filing}
	for d := from; !d.After(to); d = cal.AddTradingDays(d, 1) {
		recs = append(recs, wp11AuditFixtureBar(t, "100020", "KRX_KOSPI", d.ISO(), 5000, 5000, 5000, 5000, 10))
		inWindow := !d.Before(wp9Date("2023-02-01")) && !d.After(lastInWindow)
		if inWindow && d.ISO() != "2023-03-15" && d != lastInWindow {
			recs = append(recs, wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", d.ISO(), 5000, 5000, 5000, 5000, 10))
		}
	}
	missing := []string{
		"2023-03-15 is a KRX trading day inside a filing window of 100010 but 100010 has no bar",
		"2023-05-30 is a KRX trading day inside a filing window of 100010 but 100010 has no bar",
	}
	wp11AssertAuditIssues(t, "missing sessions", auditFilingWindowCalendar(recs), missing)
	closed := append(recs, wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-03-01", 5000, 5000, 5000, 5000, 10))
	wp11AssertAuditIssues(t, "bar on a holiday", auditFilingWindowCalendar(closed), append([]string{"2023-03-01 is not a KRX trading day but has bars for 100010"}, missing...))
	delisted := append(recs, auditFixtureDelisting(t, "100010", "2023-05-30"))
	wp11AssertAuditIssues(t, "delisted inside the window", auditFilingWindowCalendar(delisted), missing[:1])
	wp11AssertAuditIssues(t, "no filings", auditFilingWindowCalendar(recs[1:2]), []string{"stream has no filings, so no filing window was checked"})
	wp11AssertAuditIssues(t, "no bars", auditFilingWindowCalendar(recs[:1]), []string{"stream has no bars"})
}

func TestWP11RealDataBarCalendarMatchesKRXCalendar(t *testing.T) {
	t.Parallel()
	cal := wp9KRXCal()
	dir := realDataDir(t)
	for _, s := range wp11RealDataCanonicalStreams {
		t.Run(s.name, func(t *testing.T) {
			recs := realDataRecords(t, dir, s.name)
			var issues []string
			if s.filingWindows {
				issues = auditFilingWindowCalendar(recs)
			} else {
				issues = wp11AuditBarCalendar(recs, cal.IsTradingDay)
			}
			for _, issue := range issues {
				t.Errorf("%s: %s: %s", causeInput, s.name, issue)
			}
		})
	}
}

func TestWP11RealDataBarsRespectTickGridAndPriceBand(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	for _, s := range wp11RealDataCanonicalStreams {
		t.Run(s.name, func(t *testing.T) {
			for _, issue := range wp11AuditTickGridAndPriceBand(realDataRecords(t, dir, s.name)) {
				t.Errorf("%s: %s: %s", causeInput, s.name, issue)
			}
		})
	}
}
