package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp8bTenderItem(t *testing.T, v *wp8bVenue, filed timeline.Date, seq int) opendart.ListItem {
	t.Helper()
	rc := fmt.Sprintf("%s%06d", filed.Compact(), seq)
	end := instrument.AddKRXTradingDays(filed, 10)
	xml := fmt.Sprintf("<DOCUMENT><P>현금 공개매수가격 66,000원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 %s ~ %s</P></DOCUMENT>", filed.ISO(), end.ISO())
	v.mu.Lock()
	v.zips[rc] = makeMockZipXML(t, xml)
	v.mu.Unlock()
	return opendart.ListItem{CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: rc, RceptDt: filed.Compact()}
}

type wp8bClockedRunner struct {
	runner *liveRunner
	guard  *execution.GuardedExecutor
	wal    *execution.WAL
	nowUs  timeline.UtcMicros
}

func newWP8bClockedRunner(t *testing.T, v *wp8bVenue, f wp8bLiveFiles) *wp8bClockedRunner {
	t.Helper()
	kc := wp8bKISClient(t, v, f)
	led, st, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenWAL(f.wal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })
	g, err := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	c := &wp8bClockedRunner{guard: g, wal: wal}
	g.SetClock(func() timeline.UtcMicros { return c.nowUs })
	c.runner = &liveRunner{
		guard:           g,
		wal:             wal,
		dart:            opendart.New("wp8b-dart", v.srv.URL),
		quotes:          kc,
		parser:          tender.Parser{},
		strategyName:    "kr_tender_exchange_v1",
		detailTypes:     []string{"D004"},
		cacheDir:        f.cache,
		ledgerStatePath: f.ledger,
		led:             led,
		state:           st,
		logger:          wp8bDiscardLogger(),
		windows:         f.currentWindows,
	}
	return c
}

func (c *wp8bClockedRunner) poll(now time.Time) error {
	c.nowUs = timeline.UtcMicros(now.UnixMicro())
	return c.runner.pollOnce(context.Background(), now)
}

func (c *wp8bClockedRunner) operatorReset(t *testing.T, day timeline.Date) {
	t.Helper()
	if err := c.guard.Reconcile(context.Background(), c.runner.led, 0); err != nil {
		t.Fatalf("operator reconcile before reset: %v", err)
	}
	if err := c.guard.OperatorReset(day); err != nil {
		t.Fatalf("operator reset: %v", err)
	}
}

func wp8bEntryCIDs(t *testing.T, wal *execution.WAL) []string {
	t.Helper()
	seen := map[string]bool{}
	var out []string
	for _, rec := range wal.Records() {
		if rec.Kind == "PRE_SUBMIT" && strings.HasPrefix(rec.ClientOrderID, "entry:") && !seen[rec.ClientOrderID] {
			seen[rec.ClientOrderID] = true
			out = append(out, rec.ClientOrderID)
		}
	}
	return out
}

func TestWP8bL1AmbiguousSubmitRecoversWithResetHaltAfterRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mode wp8bOrderMode
	}{
		{name: "numeric_reject_40580000", mode: wp8bOrderNumericReject},
		{name: "http_500", mode: wp8bOrderHTTP500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			v.setOrderMode(tc.mode)
			first := time.Now().Add(-10 * time.Minute)
			filed := timeline.DateFromKSTMicros(timeline.UtcMicros(first.UnixMicro()))
			v.setDart([]opendart.ListItem{wp8bTenderItem(t, v, filed, 7)}, "")

			c := newWP8bClockedRunner(t, v, f)
			_ = c.poll(first)
			if v.orderPostCount() != 1 || !c.guard.IsHalted() {
				t.Fatalf("setup: expected one ambiguous entry POST that halts, got posts=%d halted=%v", v.orderPostCount(), c.guard.IsHalted())
			}
			cids := wp8bEntryCIDs(t, c.wal)
			if len(cids) != 1 {
				t.Fatalf("setup: expected one entry order, got %v", cids)
			}
			if e, _ := c.guard.Order(cids[0]); e.State != execution.StateUnknown {
				t.Fatalf("setup: entry state %s, want Unknown", e.State)
			}
			if err := c.wal.Close(); err != nil {
				t.Fatal(err)
			}

			v.setDart(nil, "")
			f.windows = wp8bClosedMarket
			rc, out := f.run(t, f.args(v, "--reset-halt"))
			if rc != 0 {
				t.Fatalf("restart with --reset-halt exit %d, want 0: the Unknown order must be resolved against the broker before Reconcile\n%s", rc, out)
			}
			if got := v.orderPostCount(); got != 1 {
				t.Fatalf("restart must not re-send the order, posts=%d", got)
			}
			kinds := wp8bWALKinds(t, f.wal)
			if !wp8bHasWAL(kinds, "QUERY/PendingNew/sent=false/cid="+cids[0]) {
				t.Fatalf("authoritative not-found within the attempt budget must reset the order to unsent PendingNew, WAL=%v", kinds)
			}
			if !wp8bHasWAL(kinds, "OPERATOR_RESET") {
				t.Fatalf("expected OPERATOR_RESET in WAL, got %v", kinds)
			}
			if rc, out := f.run(t, f.args(v)); rc != 0 {
				t.Fatalf("subsequent restart without --reset-halt exit %d, want 0\n%s", rc, out)
			}

			v.setOrderMode(wp8bOrderAck)
			f.windows = wp8bLegacyTestsAssumeOpenMarket
			if rc, out := f.run(t, f.args(v)); rc != 0 {
				t.Fatalf("restart inside the order window exit %d, want 0\n%s", rc, out)
			}
			if got := v.orderPostCount(); got != 2 {
				t.Fatalf("the still-active filing must be retried exactly once within its attempt budget once the window opens, posts=%d", got)
			}
			v.mu.Lock()
			firstQty, retryQty := v.orderPosts[0]["ORD_QTY"], v.orderPosts[1]["ORD_QTY"]
			v.mu.Unlock()
			if firstQty != retryQty {
				t.Fatalf("retry after restart must reuse the approved intent quantity %s, sent %s", firstQty, retryQty)
			}
		})
	}
}

func TestWP8bL1UnknownEntryRetriesWithinAttemptBudgetThenRejects(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	v.setOrderMode(wp8bOrderNumericReject)
	day := timeline.MakeDate(2026, time.December, 22)
	v.setDart([]opendart.ListItem{wp8bTenderItem(t, v, day, 11)}, "")
	c := newWP8bClockedRunner(t, v, f)
	t0 := wp8bKST(day, 10, 0, 0)

	_ = c.poll(t0)
	if v.orderPostCount() != 1 || !c.guard.IsHalted() {
		t.Fatalf("first attempt: posts=%d halted=%v, want 1 ambiguous POST and halt", v.orderPostCount(), c.guard.IsHalted())
	}
	_ = c.poll(t0.Add(3 * time.Minute))
	cids := wp8bEntryCIDs(t, c.wal)
	if len(cids) != 1 {
		t.Fatalf("expected a single entry order after resolution, got %v", cids)
	}
	if e, _ := c.guard.Order(cids[0]); e.State != execution.StatePendingNew || e.Sent || e.Attempt != 1 {
		t.Fatalf("authoritative not-found with budget left: state=%s sent=%v attempt=%d, want unsent PendingNew attempt 1", e.State, e.Sent, e.Attempt)
	}
	c.operatorReset(t, day)

	v.mu.Lock()
	v.spotWon["005930"] = 55_000
	v.mu.Unlock()
	_ = c.poll(t0.Add(4 * time.Minute))
	if got := v.orderPostCount(); got != 2 {
		t.Fatalf("retry within attempt budget: posts=%d, want 2", got)
	}
	v.mu.Lock()
	firstQty, retryQty := v.orderPosts[0]["ORD_QTY"], v.orderPosts[1]["ORD_QTY"]
	v.mu.Unlock()
	if firstQty != retryQty {
		t.Fatalf("retry must reuse the approved intent quantity %s, sent %s", firstQty, retryQty)
	}

	_ = c.poll(t0.Add(8 * time.Minute))
	if e, _ := c.guard.Order(cids[0]); e.State != execution.StatePendingNew && e.State != execution.StateCanceled {
		t.Fatalf("first attempt after retry: state %s", e.State)
	}
	cids = wp8bEntryCIDs(t, c.wal)
	if len(cids) != 2 {
		t.Fatalf("expected two entry attempts, got %v", cids)
	}
	if e, _ := c.guard.Order(cids[1]); e.State != execution.StateRejected {
		t.Fatalf("exhausted attempt budget: state %s, want Rejected", e.State)
	}
	c.operatorReset(t, day)
	_ = c.poll(t0.Add(9 * time.Minute))
	if got := v.orderPostCount(); got != 2 {
		t.Fatalf("rejected intent must not be re-sent, posts=%d", got)
	}
	if c.guard.IsHalted() {
		t.Fatal("runner must stay un-halted once the Unknown order is resolved and the operator reset it")
	}
}

func TestWP8bL1CrashAfterPreSubmitResolvesWithoutCorruptingWAL(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	sent := timeline.UtcMicros(time.Now().Add(-10 * time.Minute).UnixMicro())
	wal, err := execution.OpenWAL(f.wal)
	if err != nil {
		t.Fatal(err)
	}
	qty, _ := fixed.QtyFromInt(10)
	if err := wal.Append(execution.WALRecord{
		Kind:               "PRE_SUBMIT",
		TimestampUs:        sent,
		ClientOrderID:      "crash-entry-1",
		IntentID:           "crash-entry",
		Symbol:             "005930",
		Market:             instrument.MarketKRXKOSPI,
		Side:               ledger.SideBuy,
		OrderType:          execution.OrderMarket,
		TIF:                execution.TIFDay,
		State:              execution.StatePendingNew,
		Sent:               true,
		OrderQtyTicks:      qty.Ticks(),
		PriceTicks:         60_000 * fixed.Scale,
		ExpectedPriceTicks: 60_000 * fixed.Scale,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	recovered := false
	for attempt := 1; attempt <= 2 && !recovered; attempt++ {
		rc, out := f.run(t, f.args(v, "--reset-halt"))
		w, err := execution.OpenWAL(f.wal)
		if err != nil {
			t.Fatalf("restart %d: reopen WAL: %v", attempt, err)
		}
		cash, _ := fixed.CashFromInt(50_000_000)
		_, gErr := execution.NewGuardedExecutor(&wp8bStaticPort{cash: cash}, execution.LiveSafetyFlags{Mode: execution.ModePaper}, w)
		_ = w.Close()
		if gErr != nil {
			t.Fatalf("restart %d left a WAL that no longer replays: %v\n%s", attempt, gErr, out)
		}
		recovered = rc == 0
	}
	if !recovered {
		t.Fatalf("crash between PRE_SUBMIT and the broker reply must be recoverable within two restarts, WAL=%v", wp8bWALKinds(t, f.wal))
	}
	if v.orderPostCount() != 0 {
		t.Fatalf("recovery must not send orders, posts=%d", v.orderPostCount())
	}
	if !wp8bHasWAL(wp8bWALKinds(t, f.wal), "QUERY/PendingNew/sent=false/cid=crash-entry-1") {
		t.Fatalf("expected the crashed order to resolve to unsent PendingNew, WAL=%v", wp8bWALKinds(t, f.wal))
	}
}

func TestWP8bL1BootstrapRefusedWhileWALOrderStillUnknown(t *testing.T) {
	t.Parallel()
	v := newWP8bVenue(t, 50_000_000)
	f := newWP8bLiveFiles(t)
	v.setOrderMode(wp8bOrderHTTP500)
	kc := wp8bKISClient(t, v, f)
	wal, err := execution.OpenWAL(f.wal)
	if err != nil {
		t.Fatal(err)
	}
	g, err := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	cash, _ := fixed.CashFromInt(50_000_000)
	qty, _ := fixed.QtyFromInt(10)
	px, _ := fixed.PriceFromInt(60_000)
	nowUs := timeline.UtcMicros(time.Now().UTC().UnixMicro())
	rep, _ := g.Dispatch(context.Background(), ledger.New(cash, ledger.AccountingFIFO), execution.OrderRequest{
		ClientOrderID: "boot-unknown-1",
		IntentID:      "boot-unknown",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty,
		ExpectedPrice: px,
		DecisionTime:  timeline.NewDecisionTime(nowUs),
		Date:          timeline.DateFromKSTMicros(nowUs),
	})
	if rep.State != execution.StateUnknown {
		t.Fatalf("setup: expected Unknown after HTTP 500, got %s", rep.State)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	rc, out := f.run(t, f.args(v, "--bootstrap-from-broker"))
	if rc != 1 || !strings.Contains(out, "still Unknown") {
		t.Fatalf("bootstrap over a WAL order the broker cannot yet resolve must be refused, exit %d\n%s", rc, out)
	}
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatalf("refused bootstrap must not write a ledger snapshot, stat err=%v", err)
	}
}
