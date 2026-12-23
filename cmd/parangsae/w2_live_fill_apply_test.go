package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2UnappliedWALFills(c *wp8bClockedRunner) []string {
	var out []string
	for _, e := range c.runner.uniqueWALOrderEntries() {
		if e.FilledQty.Ticks() != c.runner.state.appliedFills[e.ClientOrderID].qtyTicks {
			out = append(out, fmt.Sprintf("%s filled=%d applied=%d", e.Symbol, e.FilledQty.Ticks(), c.runner.state.appliedFills[e.ClientOrderID].qtyTicks))
		}
	}
	return out
}

func w2FeeFloorWon(amountWon int64) int64 {
	return amountWon * instrument.DefaultKRXSchedule(instrument.MarketKRXETF).BuyFeeBps.Int64() / fixed.BpsDenom
}

type w2FilledBook struct {
	v       *wp8bVenue
	f       wp8bLiveFiles
	cv      *wp8bChartVenue
	c       *wp8bClockedRunner
	bars    map[string][]pit.MarketBar
	before  []byte
	spent   int64
	fillErr error
}

func w2FillRiskParityBook(t *testing.T, led *ledger.Ledger, fillBps int64) *w2FilledBook {
	t.Helper()
	b := &w2FilledBook{}
	b.v, b.f = wp8bSetupLive(t, 100_000_000)
	b.f.windows = wp8bProductionSessionWindows
	w2SaveLedger(t, b.f, led, newLiveRuntimeState())
	universe := wp8bETFUniverse()
	b.bars = wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Tue, 80))
	b.cv = newWP8bChartVenue(t, b.v, b.bars)
	b.c = newWP8bAdapterRunner(t, b.v, b.f, "etf_risk_parity", universe, nil, b.cv.srv.URL)
	if err := b.c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	raw, err := os.ReadFile(b.f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	b.before = raw
	fill := w2BarWon(b.bars, w2Mon, fillBps)
	for _, p := range b.v.posts() {
		amount := w2OrdQty(t, p) * fill[p["PDNO"]]
		b.spent += amount + w2FeeFloorWon(amount)
	}
	b.v.fillAllOpenAt(fill)
	b.fillErr = b.c.poll(wp8bKST(w2Tue, 15, 31, 0))
	return b
}

func (b *w2FilledBook) brokerHoldings() map[string]int64 {
	out := make(map[string]int64)
	for _, e := range b.c.runner.uniqueWALOrderEntries() {
		out[e.Symbol] += e.FilledQty.WholeInt()
	}
	return out
}

func TestW2LiveBuyFilledAboveSettledCashIsBookedAgainstPendingProceeds(t *testing.T) {
	t.Parallel()
	led := w2SettledLedger(130_000_000)
	bought := instrument.AddKRXTradingDays(w2Mon, -5)
	w2ApplyFill(t, led, ledger.SideBuy, "005930", 500, 60_000, bought, bought)
	w2ApplyFill(t, led, ledger.SideSell, "005930", 500, 60_000, w2Mon, w2Wed)
	b := w2FillRiskParityBook(t, led, 10_250)
	if b.fillErr != nil {
		t.Fatalf("fills covered by pending proceeds must be booked: %v", b.fillErr)
	}
	if missing := w2UnappliedWALFills(b.c); len(missing) != 0 || b.c.runner.led.Cash.Ticks() >= 0 {
		t.Fatalf("missing fills %v, settled cash %d (fixture needs it below zero)", missing, b.c.runner.led.Cash.Ticks())
	}
	if err := b.c.poll(wp8bKST(w2Tue, 18, 0, 1)); err != nil {
		t.Fatalf("decision after the fills: %v", err)
	}
	for _, o := range b.c.runner.state.adapter.book {
		if o.side == ledger.SideBuy {
			t.Fatalf("a filled symbol is bought again: %v", wp8bBookOrders(b.c.runner.state.adapter))
		}
	}
	if err := b.c.wal.Close(); err != nil {
		t.Fatal(err)
	}
	b.v.setAccount(130_000_000-b.spent, b.brokerHoldings())
	args := b.f.adapterArgs(b.cv.srv.URL, "etf_risk_parity", wp8bETFUniverse())
	for name, restore := range map[string][]byte{"after_the_fills": nil, "before_the_fills": b.before} {
		if restore != nil {
			if err := os.WriteFile(b.f.ledger, restore, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if rc, out := b.f.runAt(t, wp8bKST(w2Tue, 18, 5, 0), args); rc != 0 {
			t.Fatalf("restart from the snapshot saved %s: rc=%d\n%s", name, rc, out)
		}
	}
	if rc, out := b.f.runAt(t, wp8bKST(w2Wed, 18, 5, 0), b.f.adapterArgs(b.cv.srv.URL, "etf_risk_parity", wp8bETFUniverse())); rc != 1 || !strings.Contains(out, "startup reconciliation passed") || !strings.Contains(out, "daily bar not published yet") {
		t.Fatalf("settlement-day restart must start and only miss the unpublished session bars: rc=%d\n%s", rc, out)
	}
	settled, _, err := loadLiveSnapshot(b.f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := w2HeldWhole(settled), b.brokerHoldings(); !maps.Equal(got, want) {
		t.Fatalf("holdings after restarts %v, broker holds %v", got, want)
	}
}

func TestW2LiveFlatLedgerWithCoveredNegativeCashReloads(t *testing.T) {
	t.Parallel()
	led := w2SettledLedger(1_000_000)
	w2ApplyFill(t, led, ledger.SideBuy, "005930", 10, 60_000, w2Mon, w2Mon)
	w2ApplyFill(t, led, ledger.SideSell, "005930", 10, 60_000, w2Tue, instrument.AddKRXTradingDays(w2Tue, 2))
	debit, _ := fixed.CashFromInt(-100_000)
	spare, _ := fixed.CashFromInt(500_000)
	led.Cash = debit
	led.Pending = append(led.Pending, ledger.PendingSettlement{SettleDate: w2Wed, Amount: spare, Tag: "069500"})
	path := filepath.Join(t.TempDir(), "flat.json")
	if err := saveLiveSnapshot(path, led, newLiveRuntimeState()); err != nil {
		t.Fatal(err)
	}
	got, _, err := loadLiveSnapshot(path)
	if err != nil {
		t.Fatalf("a flat ledger whose negative cash is covered by pending proceeds must reload: %v", err)
	}
	if got.Cash != debit || len(got.Pending) != 2 {
		t.Fatalf("reloaded cash=%d pending=%d", got.Cash.Ticks(), len(got.Pending))
	}
	led.Pending = led.Pending[:1]
	uncovered, _ := fixed.CashFromInt(-700_000)
	led.Cash = uncovered
	if err := saveLiveSnapshot(path, led, newLiveRuntimeState()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadLiveSnapshot(path); err == nil {
		t.Fatal("negative cash beyond the pending proceeds must be rejected")
	}
}

func TestW2LiveSnapshotWithoutBookedLossIsRejected(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "snapshot.json")
	for name, body := range map[string]string{
		"missing":      `{"initial_cash_ticks": 100000000000, "cash_ticks": 100000000000, "accounting": "FIFO", "applied_fills": {}}`,
		"bad_date":     `{"initial_cash_ticks": 100000000000, "cash_ticks": 100000000000, "accounting": "FIFO", "applied_fills": {}, "booked_loss_ticks": {"2026-13-01": 1}}`,
		"non_positive": `{"initial_cash_ticks": 100000000000, "cash_ticks": 100000000000, "accounting": "FIFO", "applied_fills": {}, "booked_loss_ticks": {"2026-12-22": 0}}`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadLiveSnapshot(path); err == nil || !strings.Contains(err.Error(), "booked_loss_ticks") {
			t.Fatalf("%s: want a booked_loss_ticks rejection, got %v", name, err)
		}
	}
}

func TestW2LiveUnbookableFillBlocksNewRiskUntilTheLedgerCatchesUp(t *testing.T) {
	t.Parallel()
	b := w2FillRiskParityBook(t, w2SettledLedger(100_000_000), 10_250)
	missing := w2UnappliedWALFills(b.c)
	if b.fillErr == nil || len(missing) == 0 {
		t.Fatalf("fixture: a fill above all cash must fail to book, err=%v missing=%v", b.fillErr, missing)
	}
	entries := b.v.orderPostCount()
	for _, at := range []time.Time{wp8bKST(w2Tue, 15, 31, 30), wp8bKST(w2Tue, 18, 0, 1), wp8bKST(w2Tue, 18, 0, 31)} {
		if err := b.c.poll(at); err == nil {
			t.Fatalf("poll %s must keep failing while a confirmed fill is missing from the ledger", at.Format(time.RFC3339))
		}
	}
	if st := b.c.runner.state.adapter; st.decidedThrough != w2Mon {
		t.Fatalf("a decision was made on a ledger missing %v: %v", missing, wp8bBookOrders(st))
	}

	held := liveHeldSymbols(b.c.runner.led)[0]
	sellQty := livePosQty(b.c.runner.led, held)
	px := b.bars[held][len(b.bars[held])-1].RawClose
	b.c.runner.state.adapter = &liveAdapterState{strategy: "kr_etf_risk_parity_v1", decidedThrough: w2Tue, book: []liveAdapterOrder{
		{symbol: held, market: instrument.MarketKRXETF, side: ledger.SideSell, tif: execution.TIFMOC, qty: sellQty, expected: px, reduceOnly: true},
		{symbol: "114800", market: instrument.MarketKRXETF, side: ledger.SideBuy, tif: execution.TIFMOC, qty: sellQty, expected: px},
	}}
	if err := b.c.poll(wp8bKST(w2Wed, 15, 21, 0)); err == nil {
		t.Fatal("poll must still fail before the ledger catches up")
	}
	if got := len(w2SellPosts(b.v)); got != 1 || b.v.orderPostCount() != entries+1 {
		t.Fatalf("while blocked only the reduce-only sell may go out: sells=%d new orders=%d", got, b.v.orderPostCount()-entries)
	}
	b.v.fillAllOpenAt(w2BarWon(b.bars, w2Tue, 10_000))
	if err := b.c.poll(wp8bKST(w2Wed, 15, 31, 0)); err != nil {
		t.Fatalf("sale proceeds cover the missing fill, so it must be booked now: %v", err)
	}
	if missing := w2UnappliedWALFills(b.c); len(missing) != 0 {
		t.Fatalf("still missing %v", missing)
	}
}

func TestW2LiveUnbookableFillRestartPointsToRebootstrap(t *testing.T) {
	t.Parallel()
	b := w2FillRiskParityBook(t, w2SettledLedger(100_000_000), 10_250)
	if err := b.c.wal.Close(); err != nil {
		t.Fatal(err)
	}
	b.v.setAccount(100_000_000-b.spent, b.brokerHoldings())
	at := wp8bKST(w2Tue, 16, 0, 0)
	rc, out := b.f.runAt(t, at, b.f.adapterArgs(b.cv.srv.URL, "etf_risk_parity", wp8bETFUniverse()))
	if rc != 1 || !strings.Contains(out, "--bootstrap-from-broker") {
		t.Fatalf("a restart that cannot book a fill must exit 1 and name the way out: rc=%d\n%s", rc, out)
	}
	if err := os.Remove(b.f.ledger); err != nil {
		t.Fatal(err)
	}
	for sym, won := range w2BarWon(b.bars, w2Tue, 10_000) {
		b.v.setSpot(sym, won)
	}
	if rc, out := b.f.runAt(t, at, b.f.adapterArgs(b.cv.srv.URL, "etf_risk_parity", wp8bETFUniverse(), "--bootstrap-from-broker")); rc != 0 {
		t.Fatalf("re-bootstrap over the same WAL: rc=%d\n%s", rc, out)
	}
}

func TestW2LiveUnbookableFillBlocksTenderEntries(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	end := w2SessionsAfterOffer(12)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, end, ""))
	c, qty := w2EnterTender(t, v, f, offer, w2OfferDay)
	other := v.addFiling(t, wp8bFiling{sym: "000660", corpCode: "00164779", corpName: "SK하이닉스", filed: w2OfferDay, seq: 41, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, w2OfferDay, end, "")})
	v.setDartByRange([]opendart.ListItem{offer, other})
	v.fillOrder("0000001", qty, 60_000_000, 60_000_000/qty)
	for i := range 2 {
		if err := c.poll(wp8bKST(w2OfferDay, 10, 1+i, 0)); err == nil {
			t.Fatalf("poll %d must fail while the entry fill is missing from the ledger", i)
		}
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("a new entry went out on a ledger that misses a confirmed fill, buys=%d", got)
	}
}

func w2LoggedDailyLossWon(t *testing.T, f wp8bLiveFiles, day timeline.Date) int64 {
	t.Helper()
	wal, err := execution.OpenWAL(f.wal)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	var total int64
	for _, rec := range wal.Records() {
		if rec.Kind == "DAILY_LOSS" && rec.Date == day.ISO() {
			total += rec.LossTicks
		}
	}
	return total / fixed.Scale
}

func w2DispatchBuy(t *testing.T, c *wp8bClockedRunner, cid string) execution.OrderReport {
	t.Helper()
	c.nowUs = timeline.UtcMicros(wp8bKST(w2Tue, 10, 0, 0).UnixMicro())
	qty, _ := fixed.QtyFromInt(10)
	px, _ := fixed.PriceFromInt(60_000)
	rep, err := c.guard.Dispatch(context.Background(), c.runner.led, execution.OrderRequest{
		ClientOrderID: cid, IntentID: "intent:" + cid, ApprovalEpoch: c.guard.CurrentHaltEpoch(), Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: qty, ExpectedPrice: px, DecisionTime: timeline.NewDecisionTime(c.nowUs), Date: w2Tue,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestW2LiveDailyLossCountsEachFillOnceAcrossCrashRecovery(t *testing.T) {
	t.Parallel()
	const feeWon = 120
	for _, tc := range []struct {
		name          string
		loggedQty     int64
		wantLoggedWon int64
	}{
		{"whole_fill_logged_before_the_crash", 10, feeWon},
		{"first_slice_logged_before_the_crash", 4, 48},
		{"nothing_logged_before_the_crash", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bClosedMarket
			c := newWP8bClockedRunner(t, v, f)
			rep := w2DispatchBuy(t, c, "w2-loss-1")
			if tc.loggedQty > 0 {
				c.runner.ledgerStatePath = filepath.Join(f.wal, "unwritable.json")
				v.fillOrder(rep.BrokerOrderID, tc.loggedQty, tc.loggedQty*60_000, 60_000)
				if err := c.runner.syncWorkingOrders(context.Background(), w2Tue); err == nil {
					t.Fatal("setup: the snapshot save must fail")
				}
			}
			v.fillOrder(rep.BrokerOrderID, 10, 600_000, 60_000)
			if _, err := c.guard.SyncWorkingOrders(context.Background(), w2Tue); err != nil {
				t.Fatal(err)
			}
			if err := c.wal.Close(); err != nil {
				t.Fatal(err)
			}
			if got := w2LoggedDailyLossWon(t, f, w2Tue); got != tc.wantLoggedWon {
				t.Fatalf("setup: %d won logged before the crash, want %d", got, tc.wantLoggedWon)
			}
			v.setAccount(50_000_000-600_000-feeWon, map[string]int64{"005930": 10})
			for i := range 2 {
				if rc, out := f.runAt(t, wp8bKST(w2Tue, 10, 5+i, 0), f.args(v)); rc != 0 {
					t.Fatalf("restart %d rc=%d\n%s", i, rc, out)
				}
				if got := w2LoggedDailyLossWon(t, f, w2Tue); got != feeWon {
					t.Fatalf("restart %d: daily loss %d won, want the fill's %d won once", i, got, feeWon)
				}
			}
			if err := os.Remove(f.ledger); err != nil {
				t.Fatal(err)
			}
			if rc, out := f.runAt(t, wp8bKST(w2Tue, 10, 8, 0), f.args(v, "--bootstrap-from-broker")); rc != 0 {
				t.Fatalf("re-bootstrap rc=%d\n%s", rc, out)
			}
			next := newWP8bClockedRunner(t, v, f)
			rep = w2DispatchBuy(t, next, "w2-loss-2")
			v.fillOrder(rep.BrokerOrderID, 10, 600_000, 60_000)
			if err := next.runner.syncWorkingOrders(context.Background(), w2Tue); err != nil {
				t.Fatal(err)
			}
			if err := next.wal.Close(); err != nil {
				t.Fatal(err)
			}
			if got := w2LoggedDailyLossWon(t, f, w2Tue); got != 2*feeWon {
				t.Fatalf("a new fill after a re-bootstrap must add its own loss: %d won, want %d", got, 2*feeWon)
			}
		})
	}
}
