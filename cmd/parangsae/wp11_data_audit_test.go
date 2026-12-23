package main

import (
	"fmt"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (d wp11OracleDate) timeline() timeline.Date {
	return timeline.MakeDate(d.y, time.Month(d.m), d.d)
}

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

func wp11PriceFromOracleTicks(v *big.Int) (fixed.Price, bool) {
	if !v.IsInt64() {
		return fixed.Price{}, false
	}
	p, err := fixed.NewPrice(v.Int64())
	return p, err == nil
}

func wp11KrxPriceLimitBandWon(prevWon int64, market instrument.Market, d timeline.Date) (int64, int64) {
	limitBps := instrument.KRXPriceLimitBps(d).Int64()
	up := prevWon * (10000 + limitBps) / 10000
	up -= up % instrument.KRXTickSizeWon(up, market, d)
	lowNum := prevWon * (10000 - limitBps)
	down := lowNum / 10000
	if lowNum%10000 != 0 {
		down++
	}
	if step := instrument.KRXTickSizeWon(down, market, d); down%step != 0 {
		down += step - down%step
	}
	return up, down
}

func wp11AuditTickGridAndPriceBand(recs []wp11OracleRecord) []string {
	type lastBar struct {
		date  wp11OracleDate
		close *big.Int
	}
	prevBySym := map[string]lastBar{}
	actionDays := map[string][]wp11OracleDate{}
	for _, r := range recs {
		if r.kind == "corp_action" {
			actionDays[r.symbol] = append(actionDays[r.symbol], r.date)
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
		market, err := ParseMarket(r.market)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s %s has unknown market %q", r.symbol, r.date.iso(), r.market))
			continue
		}
		if !instrument.IsKRXExchangeMarket(market) {
			continue
		}
		b := r.bar
		prev, hasPrev := prevBySym[r.symbol]
		prevBySym[r.symbol] = lastBar{r.date, b.close}
		if b.halted || b.volume.Sign() == 0 {
			continue
		}
		d := r.date.timeline()
		for _, px := range []struct {
			name string
			v    *big.Int
		}{{"open", b.open}, {"high", b.high}, {"low", b.low}, {"close", b.close}} {
			p, ok := wp11PriceFromOracleTicks(px.v)
			if !ok || !instrument.IsOnKRXTickGrid(p, market, d) {
				issues = append(issues, fmt.Sprintf("%s %s %s=%s is off the %s tick grid", r.symbol, r.date.iso(), px.name, wp11OracleFmt(px.v), r.market))
				break
			}
		}
		if !hasPrev || prev.close.Sign() <= 0 || actionBetween(r.symbol, prev.date, r.date) {
			continue
		}
		prevWon := new(big.Int).Quo(prev.close, scale).Int64()
		up, down := wp11KrxPriceLimitBandWon(prevWon, market, d)
		highWon := new(big.Int).Quo(b.high, scale).Int64()
		lowWon := new(big.Int).Quo(b.low, scale).Int64()
		if highWon > up || lowWon < down {
			issues = append(issues, fmt.Sprintf("%s %s high=%d low=%d outside the price-limit band [%d,%d] from previous close %d on %s", r.symbol, r.date.iso(), highWon, lowWon, down, up, prevWon, prev.date.iso()))
		}
	}
	return issues
}

func wp11AuditFixtureBar(t *testing.T, sym, market, date string, o, h, l, c, vol int64) wp11OracleRecord {
	t.Helper()
	rec, err := wp11OracleRecordFromJSON(wp11JSONRecord{Kind: "bar", Date: date, Symbol: sym, Market: market, Bar: &wp11JSONBar{
		RawOpen: fmt.Sprint(o), RawHigh: fmt.Sprint(h), RawLow: fmt.Sprint(l), RawClose: fmt.Sprint(c), PrevClose: "0", Volume: fmt.Sprint(vol), VerifiedRaw: true, IsHalted: vol == 0,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func wp11AuditFixtureAction(t *testing.T, sym, date string) wp11OracleRecord {
	t.Helper()
	rec, err := wp11OracleRecordFromJSON(wp11JSONRecord{Kind: "corp_action", Date: date, Symbol: sym, Market: "KRX_KOSPI", CorpAction: &wp11JSONCorpAction{ActionKind: "SPLIT", Num: 10, Den: 1, CashPerShare: "1000"}})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func wp11AssertAuditIssues(t *testing.T, name string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s issues:\n got: %q\nwant: %q", name, got, want)
	}
}

func TestWP11BarCalendarAuditFindsBarsOnClosedDaysAndMissingSessions(t *testing.T) {
	t.Parallel()
	recs := []wp11OracleRecord{
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-20", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-23", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100020", "KRX_KOSPI", "2023-01-26", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100010", "KRX_KOSPI", "2023-01-28", 5000, 5000, 5000, 5000, 10),
		wp11AuditFixtureBar(t, "100020", "KRX_KOSPI", "2023-01-30", 5000, 5000, 5000, 5000, 10),
	}
	wp11AssertAuditIssues(t, "calendar", wp11AuditBarCalendar(recs, instrument.IsKRXTradingDay), []string{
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
	wp11AssertAuditIssues(t, "clean calendar", wp11AuditBarCalendar(clean, instrument.IsKRXTradingDay), nil)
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

func TestWP11RealDataBarCalendarMatchesKRXCalendar(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	for _, name := range wp11RealDataCanonicalStreams {
		t.Run(name, func(t *testing.T) {
			issues := wp11AuditBarCalendar(wp11LoadOracleRecords(t, realDataFile(t, dir, name)), instrument.IsKRXTradingDay)
			for _, issue := range issues {
				t.Errorf("%s: %s", name, issue)
			}
		})
	}
}

func TestWP11RealDataBarsRespectTickGridAndPriceBand(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	for _, name := range wp11RealDataCanonicalStreams {
		t.Run(name, func(t *testing.T) {
			issues := wp11AuditTickGridAndPriceBand(wp11LoadOracleRecords(t, realDataFile(t, dir, name)))
			for _, issue := range issues {
				t.Errorf("%s: %s", name, issue)
			}
		})
	}
}
