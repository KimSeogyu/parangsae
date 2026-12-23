package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8bReplayBar struct {
	date  timeline.Date
	open  int64
	close int64
}

func TestWP8bT1TenderDecisionReplayMatchesCourtOn003410(t *testing.T) {
	t.Parallel()
	const sym = "003410"
	filed := timeline.MakeDate(2024, time.February, 5)
	end := timeline.MakeDate(2024, time.March, 6)
	bars := []wp8bReplayBar{
		{timeline.MakeDate(2024, time.February, 1), 6_400, 6_410},
		{timeline.MakeDate(2024, time.February, 2), 6_410, 6_410},
		{timeline.MakeDate(2024, time.February, 5), 6_930, 6_940},
		{timeline.MakeDate(2024, time.February, 6), 6_930, 6_920},
		{timeline.MakeDate(2024, time.February, 7), 6_930, 6_930},
		{timeline.MakeDate(2024, time.February, 8), 6_930, 6_930},
	}

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00138224", corpName: "쌍용씨앤이", filed: filed, seq: 7, reportNm: "공개매수신고서", xml: wp8bOfferXML(7_000, filed, end, "")})
	v.setDartByRange([]opendart.ListItem{offer})

	c := newWP8bClockedRunner(t, v, f)
	closeOf := func(d timeline.Date) int64 {
		for _, b := range bars {
			if b.date == d {
				return b.close
			}
		}
		t.Fatalf("no replay bar for %s", d.ISO())
		return 0
	}
	v.setSpot(sym, closeOf(filed))
	if err := c.poll(wp8bKST(filed, 18, 30, 0)); err != nil {
		t.Fatalf("filing evening poll: %v", err)
	}
	for _, b := range bars[3:] {
		prev := instrument.AddKRXTradingDays(b.date, -1)
		v.setSpot(sym, closeOf(prev))
		for _, at := range []time.Time{wp8bKST(b.date, 9, 0, 30), wp8bKST(b.date, 13, 0, 0), wp8bKST(b.date, 18, 30, 0)} {
			if err := c.poll(at); err != nil {
				t.Fatalf("%s poll: %v", at.Format(time.RFC3339), err)
			}
		}
	}
	live := wp8bLiveEntryOrders(t, c.wal)

	var facts []timeline.Fact
	seq := uint64(1)
	for _, b := range bars {
		facts = append(facts, mkCLIBarFact(seq, b.date, sym, instrument.MarketKRXKOSPI, b.open, max(b.open, b.close), min(b.open, b.close), b.close, b.close))
		seq++
	}
	facts = append(facts, wp8bCourtDisclosureFact(t, seq, offer, v.zipBytes(offer.RceptNo), tender.Parser{}, ""))
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	rec := &wp8bCourtRecorder{inner: &tenderExchangeStrat{minDiscountBps: 100}}
	cash, _ := fixed.CashFromInt(50_000_000)
	res, err := engine.Run(stream, rec, engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: cash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1})
	if err != nil {
		t.Fatal(err)
	}
	var court []wp8bSessionOrder
	for _, o := range rec.orders {
		if o.req.Side != ledger.SideBuy {
			continue
		}
		var fillDate timeline.Date
		for _, fl := range res.Fills {
			if fl.Symbol == o.req.Symbol && fl.Side == ledger.SideBuy {
				fillDate = fl.Date
			}
		}
		court = append(court, wp8bSessionOrder{sym: o.req.Symbol, side: o.req.Side, rcept: wp8bRceptFromCID(o.req.ClientOrderID), session: fillDate, qty: o.req.Qty.WholeInt()})
		if o.date != timeline.MakeDate(2024, time.February, 6) {
			t.Fatalf("court fixture drifted: entry decided %s, want 2024-02-06 (86 bps on 02-05, 115 bps on 02-06)", o.date.ISO())
		}
	}
	got, want := wp8bSortOrders(live), wp8bSortOrders(court)
	if len(got) != len(want) || len(want) != 1 || got[0] != want[0] {
		t.Fatalf("live entries keyed by (symbol, side, rcept, dispatch session, qty) must equal court entries keyed by fill session\n live=%v\ncourt=%v", got, want)
	}
}

func TestWP8bT1AmendmentOfConsumedOfferIsNotReentered(t *testing.T) {
	t.Parallel()
	const sym = "005930"
	d0 := timeline.MakeDate(2026, time.December, 14)
	end := instrument.AddKRXTradingDays(d0, 4)
	exitDay := instrument.AddKRXTradingDays(end, -3)
	extended := instrument.AddKRXTradingDays(d0, 15)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: d0, seq: 21, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, d0, end, "")})
	v.setDartByRange([]opendart.ListItem{offer})
	c := newWP8bClockedRunner(t, v, f)

	if err := c.poll(wp8bKST(d0, 10, 0, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	buys := v.buyPosts()
	if len(buys) != 1 {
		t.Fatalf("setup: expected one entry, got %d", len(buys))
	}
	var qty int64
	for _, ch := range buys[0]["ORD_QTY"] {
		qty = qty*10 + int64(ch-'0')
	}
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	if err := c.poll(wp8bKST(d0, 10, 1, 0)); err != nil {
		t.Fatalf("entry fill poll: %v", err)
	}
	if livePosQty(c.runner.led, sym).WholeInt() != qty {
		t.Fatalf("setup: entry fill not applied, position %d want %d", livePosQty(c.runner.led, sym).WholeInt(), qty)
	}
	if err := c.poll(wp8bKST(exitDay, 10, 0, 0)); err != nil {
		t.Fatalf("exit poll: %v", err)
	}
	if got := v.orderPostCount(); got != 2 {
		t.Fatalf("setup: expected the scheduled exit on %s, posts=%d", exitDay.ISO(), got)
	}
	v.fillOrder("0000002", qty, qty*60_000, 60_000)
	if err := c.poll(wp8bKST(exitDay, 10, 1, 0)); err != nil {
		t.Fatalf("exit fill poll: %v", err)
	}
	if !livePosQty(c.runner.led, sym).IsZero() {
		t.Fatalf("setup: exit fill not applied, position %d", livePosQty(c.runner.led, sym).WholeInt())
	}

	amend := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: exitDay, seq: 31, reportNm: "[기재정정]공개매수신고서", xml: wp8bOfferXML(66_000, d0, extended, "정정대상 공시 접수번호 "+offer.RceptNo+" 공개매수기간 연장 ")})
	v.setDartByRange([]opendart.ListItem{offer, amend})
	for _, at := range []time.Time{wp8bKST(exitDay, 10, 2, 0), wp8bKST(instrument.AddKRXTradingDays(exitDay, 1), 10, 0, 0)} {
		if err := c.poll(at); err != nil {
			t.Fatalf("amendment poll %s: %v", at.Format(time.RFC3339), err)
		}
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("an amendment in the lineage of an already-filled offer must not be re-entered (court treats the root as consumed), got %d entries", got)
	}
}

func TestWP8bT1WithdrawalRelistedNextDayDoesNotReplaySideEffects(t *testing.T) {
	t.Parallel()
	const sym = "005930"
	dayN := timeline.MakeDate(2026, time.December, 14)
	dayN1 := instrument.AddKRXTradingDays(dayN, 1)
	end := instrument.AddKRXTradingDays(dayN, 12)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	first := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 21, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, dayN, end, "")})
	first.FlrNm = "갑홀딩스"
	withdrawal := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 22, reportNm: "공개매수철회신고서", xml: "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 " + first.RceptNo + "</P></DOCUMENT>"})
	withdrawal.FlrNm = "갑홀딩스"
	v.setDartByRange([]opendart.ListItem{first, withdrawal})
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(dayN, 10, 0, 0)); err != nil {
		t.Fatalf("day N poll: %v", err)
	}
	if got := v.orderPostCount(); got != 0 {
		t.Fatalf("withdrawn offer must not be entered, posts=%d", got)
	}

	rival := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN1, seq: 5, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, dayN1, end, "대항공개매수 ")})
	rival.FlrNm = "을파트너스"
	v.setDartByRange([]opendart.ListItem{first, withdrawal, rival})
	if err := c.poll(wp8bKST(dayN1, 10, 0, 0)); err != nil {
		t.Fatalf("day N+1 rival poll: %v", err)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("rival offer filed after the withdrawal must be entered once, got %d", got)
	}
	var qty int64
	for _, ch := range v.buyPosts()[0]["ORD_QTY"] {
		qty = qty*10 + int64(ch-'0')
	}
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	dayN2 := instrument.AddKRXTradingDays(dayN1, 1)
	for _, at := range []time.Time{wp8bKST(dayN1, 10, 1, 0), wp8bKST(dayN1, 10, 2, 0), wp8bKST(dayN2, 10, 0, 0)} {
		if err := c.poll(at); err != nil {
			t.Fatalf("follow-up poll %s: %v", at.Format(time.RFC3339), err)
		}
	}
	if livePosQty(c.runner.led, sym).WholeInt() != qty {
		t.Fatalf("rival entry fill not applied, position %d", livePosQty(c.runner.led, sym).WholeInt())
	}
	if got := v.orderPostCount(); got != 1 {
		t.Fatalf("the day-N withdrawal re-listed on day N+1 must not force-exit the rival position, posts=%d", got)
	}
	if exit := c.runner.state.targetExit[sym]; exit == dayN1 || exit == dayN2 {
		t.Fatalf("re-listed withdrawal re-ran its side effects and moved the rival exit to %s", exit.ISO())
	}
}

func TestWP8bT1WithdrawalHeldOpenAcrossPollsKeepsItsFilingTimeAsTheCancelCutoff(t *testing.T) {
	t.Parallel()
	const sym = "005930"
	dayN := timeline.MakeDate(2026, time.December, 14)
	dayN1 := instrument.AddKRXTradingDays(dayN, 1)
	end := instrument.AddKRXTradingDays(dayN, 12)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	first := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 21, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, dayN, end, "")})
	first.FlrNm = "갑홀딩스"
	v.setDartByRange([]opendart.ListItem{first})
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(dayN, 10, 0, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("setup: expected one working entry, got %d", got)
	}

	withdrawal := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 22, reportNm: "공개매수철회신고서", xml: "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 " + first.RceptNo + "</P></DOCUMENT>"})
	withdrawal.FlrNm = "갑홀딩스"
	v.setDartByRange([]opendart.ListItem{first, withdrawal})
	if err := c.poll(wp8bKST(dayN, 15, 40, 0)); err != nil {
		t.Fatalf("after-close withdrawal poll: %v", err)
	}
	if st := c.runner.state.filings[withdrawal.RceptNo].status; st != liveFilingActive {
		t.Fatalf("setup: the withdrawal must stay open while the entry is still working after the cancel window, status=%s", st)
	}

	rival := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 23, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, dayN, end, "대항공개매수 ")})
	rival.FlrNm = "을파트너스"
	v.setDartByRange([]opendart.ListItem{first, withdrawal, rival})
	for _, at := range []time.Time{wp8bKST(dayN, 15, 45, 0), wp8bKST(dayN, 15, 50, 0)} {
		if err := c.poll(at); err != nil {
			t.Fatalf("after-close poll %s: %v", at.Format(time.RFC3339), err)
		}
	}
	if st := c.runner.state.filings[withdrawal.RceptNo].status; st != liveFilingActive {
		t.Fatalf("setup: the withdrawal must be re-evaluated on every after-close poll, status=%s", st)
	}
	if st := c.runner.state.filings[rival.RceptNo].status; st != liveFilingActive {
		t.Fatalf("a rival offer filed after the withdrawal must stay eligible while the withdrawal is re-evaluated, status=%s", st)
	}

	v.expireUnfilledAtClose()
	if err := c.poll(wp8bKST(dayN1, 10, 0, 0)); err != nil {
		t.Fatalf("next session poll: %v", err)
	}
	buys := wp8bLiveEntryOrders(t, c.wal)
	if len(buys) != 2 || buys[1].rcept != rival.RceptNo || buys[1].session != dayN1 {
		t.Fatalf("the rival offer must be entered on %s once the withdrawn entry expired, entries=%v", dayN1.ISO(), wp8bSortOrders(buys))
	}
}

func TestWP8bT1WithdrawalReevaluatedAfterARivalEntryDoesNotForceTheRivalExit(t *testing.T) {
	t.Parallel()
	const sym = "005930"
	dayN := timeline.MakeDate(2026, time.December, 14)
	dayN1 := instrument.AddKRXTradingDays(dayN, 1)
	end := instrument.AddKRXTradingDays(dayN, 12)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	first := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 21, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, dayN, end, "")})
	first.FlrNm = "갑홀딩스"
	v.setDartByRange([]opendart.ListItem{first})
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(dayN, 10, 0, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	withdrawal := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 22, reportNm: "공개매수철회신고서", xml: "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 " + first.RceptNo + "</P></DOCUMENT>"})
	withdrawal.FlrNm = "갑홀딩스"
	v.setDartByRange([]opendart.ListItem{first, withdrawal})
	if err := c.poll(wp8bKST(dayN, 15, 40, 0)); err != nil {
		t.Fatalf("after-close withdrawal poll: %v", err)
	}
	rival := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: dayN, seq: 23, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, dayN, end, "대항공개매수 ")})
	rival.FlrNm = "을파트너스"
	v.setDartByRange([]opendart.ListItem{first, withdrawal, rival})
	if err := c.poll(wp8bKST(dayN, 15, 45, 0)); err != nil {
		t.Fatalf("rival booking poll: %v", err)
	}
	if st := c.runner.state.filings[withdrawal.RceptNo].status; st != liveFilingActive {
		t.Fatalf("setup: the withdrawal must stay open while the withdrawn entry is still working, status=%s", st)
	}

	v.expireUnfilledAtClose()
	v.mu.Lock()
	withdrawalZip := v.zips[withdrawal.RceptNo]
	delete(v.zips, withdrawal.RceptNo)
	v.mu.Unlock()
	if err := os.Remove(filepath.Join(f.cache, withdrawal.RceptNo+".zip")); err != nil {
		t.Fatal(err)
	}
	if err := c.poll(wp8bKST(dayN1, 9, 0, 30)); err == nil {
		t.Fatalf("setup: the poll must fail while the withdrawal document is unreadable")
	}
	buys := wp8bLiveEntryOrders(t, c.wal)
	if len(buys) != 2 || buys[1].rcept != rival.RceptNo {
		t.Fatalf("setup: the rival must be entered while the withdrawal is skipped, entries=%v", wp8bSortOrders(buys))
	}
	rivalExit := c.runner.state.targetExit[sym]
	var qty int64
	for _, ch := range v.buyPosts()[1]["ORD_QTY"] {
		qty = qty*10 + int64(ch-'0')
	}
	v.fillOrder("0000002", qty, qty*60_000, 60_000)

	v.mu.Lock()
	v.zips[withdrawal.RceptNo] = withdrawalZip
	v.mu.Unlock()
	if err := c.poll(wp8bKST(dayN1, 9, 1, 0)); err != nil {
		t.Fatalf("withdrawal re-evaluation poll: %v", err)
	}
	if livePosQty(c.runner.led, sym).WholeInt() != qty {
		t.Fatalf("rival fill not applied, position %d want %d", livePosQty(c.runner.led, sym).WholeInt(), qty)
	}
	if st := c.runner.state.filings[withdrawal.RceptNo].status; st != liveFilingDone {
		t.Fatalf("the withdrawal must settle once it is re-evaluated with no working order, status=%s", st)
	}
	if got := c.runner.state.targetExit[sym]; got != rivalExit {
		t.Fatalf("a withdrawal filed before the rival was seen must not reschedule the rival exit: %s -> %s", rivalExit.ISO(), got.ISO())
	}
	if got := v.orderPostCount(); got != 2 {
		t.Fatalf("the earlier withdrawal force-exited the rival position, posts=%d", got)
	}
}

func TestWP8bT1UnfilledEntryIsRetriedNextSessionWithinAttemptBudget(t *testing.T) {
	t.Parallel()
	d0 := timeline.MakeDate(2026, time.December, 14)
	end := instrument.AddKRXTradingDays(d0, 12)
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := v.addFiling(t, wp8bFiling{sym: "005930", corpCode: "00126380", corpName: "삼성전자", filed: d0, seq: 21, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, d0, end, "")})
	v.setDartByRange([]opendart.ListItem{offer})
	c := newWP8bClockedRunner(t, v, f)

	for _, at := range []time.Time{wp8bKST(d0, 10, 0, 0), wp8bKST(d0, 10, 0, 30), wp8bKST(d0, 14, 0, 0)} {
		if err := c.poll(at); err != nil {
			t.Fatalf("entry-day poll %s: %v", at.Format(time.RFC3339), err)
		}
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("setup: expected one working entry, got %d", got)
	}
	v.expireUnfilledAtClose()
	d1 := instrument.AddKRXTradingDays(d0, 1)
	if err := c.poll(wp8bKST(d1, 10, 0, 0)); err != nil {
		t.Fatalf("next session poll: %v", err)
	}
	intents := map[string]bool{}
	cids := wp8bEntryCIDs(t, c.wal)
	for _, rec := range c.wal.Records() {
		if rec.Kind == "PRE_SUBMIT" && rec.Side == ledger.SideBuy {
			intents[rec.IntentID] = true
		}
	}
	if len(cids) != 2 || len(intents) != 1 {
		t.Fatalf("an entry that expired unfilled must be retried once on the next session under the same intent (court retries an unfilled entry at its next decision), cids=%v intents=%v", cids, intents)
	}
	v.expireUnfilledAtClose()
	for _, d := range []timeline.Date{instrument.AddKRXTradingDays(d0, 2), instrument.AddKRXTradingDays(d0, 3)} {
		_ = c.poll(wp8bKST(d, 10, 0, 0))
	}
	if got := len(v.buyPosts()); got != 2 {
		t.Fatalf("retries must stop at the intent attempt budget, got %d entry POSTs", got)
	}
	if st := c.runner.state.filings[offer.RceptNo].status; st != liveFilingDone {
		t.Fatalf("filing must be settled once the intent attempt budget is spent, status=%s", st)
	}
	if err := c.poll(wp8bKST(instrument.AddKRXTradingDays(d0, 4), 10, 0, 0)); err != nil {
		t.Fatalf("poll after the budget is spent must be clean: %v", err)
	}
}

func TestWP8bT1ConcurrentRivalOfferStaysEnterableAfterHeldOfferExits(t *testing.T) {
	t.Parallel()
	const sym = "005930"
	d0 := timeline.MakeDate(2026, time.November, 16)
	endA := instrument.AddKRXTradingDays(d0, 5)
	endB := instrument.AddKRXTradingDays(d0, 20)
	exitA := instrument.AddKRXTradingDays(endA, -3)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offerA := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: d0, seq: 21, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, d0, endA, "")})
	offerA.FlrNm = "갑홀딩스"
	offerB := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "00126380", corpName: "삼성전자", filed: d0, seq: 22, reportNm: "공개매수신고서", xml: wp8bOfferXML(67_000, d0, endB, "대항공개매수 ")})
	offerB.FlrNm = "을파트너스"
	v.setDartByRange([]opendart.ListItem{offerA})
	c := newWP8bClockedRunner(t, v, f)

	if err := c.poll(wp8bKST(d0, 10, 0, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	var qty int64
	for _, ch := range v.buyPosts()[0]["ORD_QTY"] {
		qty = qty*10 + int64(ch-'0')
	}
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	if err := c.poll(wp8bKST(d0, 10, 1, 0)); err != nil {
		t.Fatalf("fill poll: %v", err)
	}
	v.setDartByRange([]opendart.ListItem{offerA, offerB})
	if err := c.poll(wp8bKST(d0, 10, 2, 0)); err != nil {
		t.Fatalf("rival listing poll: %v", err)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("rival offer must wait while offer A is held, got %d entries", got)
	}
	if err := c.poll(wp8bKST(exitA, 10, 0, 0)); err != nil {
		t.Fatalf("exit poll: %v", err)
	}
	v.fillOrder("0000002", qty, qty*60_000, 60_000)
	for _, at := range []time.Time{wp8bKST(exitA, 10, 1, 0), wp8bKST(exitA, 10, 2, 0)} {
		if err := c.poll(at); err != nil {
			t.Fatalf("post-exit poll: %v", err)
		}
	}
	live := map[string]bool{}
	for _, o := range wp8bLiveEntryOrders(t, c.wal) {
		live[o.rcept] = true
	}

	var facts []timeline.Fact
	seq := uint64(1)
	for d := instrument.AddKRXTradingDays(d0, -1); !d.After(instrument.AddKRXTradingDays(endB, 2)); d = instrument.AddKRXTradingDays(d, 1) {
		facts = append(facts, mkCLIBarFact(seq, d, sym, instrument.MarketKRXKOSPI, 60_000, 60_000, 60_000, 60_000, 60_000))
		seq++
	}
	facts = append(facts, wp8bCourtDisclosureFact(t, seq, offerA, v.zipBytes(offerA.RceptNo), tender.Parser{}, ""))
	facts = append(facts, wp8bCourtDisclosureFact(t, seq+1, offerB, v.zipBytes(offerB.RceptNo), tender.Parser{}, ""))
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	rec := &wp8bCourtRecorder{inner: &tenderExchangeStrat{minDiscountBps: 100}}
	cash, _ := fixed.CashFromInt(50_000_000)
	if _, err := engine.Run(stream, rec, engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: cash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}); err != nil {
		t.Fatal(err)
	}
	court := map[string]bool{}
	for _, o := range rec.orders {
		if o.req.Side == ledger.SideBuy {
			court[wp8bRceptFromCID(o.req.ClientOrderID)] = true
		}
	}
	if !court[offerA.RceptNo] || !court[offerB.RceptNo] || len(court) != 2 {
		t.Fatalf("court fixture drifted: expected entries on both lineages, got %v", court)
	}
	if len(live) != len(court) || !live[offerA.RceptNo] || !live[offerB.RceptNo] {
		t.Fatalf("a concurrent rival lineage must stay enterable after the held offer exits, as in court: live=%v court=%v", live, court)
	}
}
