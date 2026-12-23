package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bL3NoOrdersOutsideKRXRegularSessionAndQueueForNextSession(t *testing.T) {
	t.Parallel()
	thu := timeline.MakeDate(2026, time.December, 24)
	xmas := timeline.MakeDate(2026, time.December, 25)
	sat := timeline.MakeDate(2026, time.December, 26)
	mon := timeline.MakeDate(2026, time.December, 28)
	if !instrument.IsKRXTradingDay(thu) || instrument.IsKRXTradingDay(xmas) || instrument.IsKRXTradingDay(sat) || !instrument.IsKRXTradingDay(mon) {
		t.Fatal("calendar fixture: expected 12-24 and 12-28 trading days, 12-25 and 12-26 closed")
	}

	t.Run("held_exit_waits_for_next_session_without_epoch_bumps", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 50_000_000)
		f.windows = wp8bProductionSessionWindows
		cash, _ := fixed.CashFromInt(50_000_000)
		led := ledger.New(cash, ledger.AccountingFIFO)
		px, _ := fixed.PriceFromInt(60_000)
		qty, _ := fixed.QtyFromInt(10)
		zero, _ := fixed.NewNotional(0)
		bought := timeline.MakeDate(2026, time.December, 18)
		if err := led.ApplyFill(ledger.FillEvent{Date: bought, SettleDate: bought, Symbol: "005930", Side: ledger.SideBuy, Qty: qty, Price: px, Fee: zero, Tax: zero}); err != nil {
			t.Fatal(err)
		}
		st := newLiveRuntimeState()
		st.currentKSTDay = thu.Compact()
		st.targetExit["005930"] = thu
		st.symbolMarket["005930"] = instrument.MarketKRXKOSPI
		if err := saveLiveSnapshot(f.ledger, led, st); err != nil {
			t.Fatal(err)
		}
		v.setAccount(50_000_000-600_000, map[string]int64{"005930": 10})
		c := newWP8bClockedRunner(t, v, f)

		closed := []struct {
			label string
			at    time.Time
		}{
			{"thu 08:59:30 pre-open", wp8bKST(thu, 8, 59, 30)},
			{"thu 15:20:00 closing auction", wp8bKST(thu, 15, 20, 0)},
			{"thu 15:25:00 closing auction", wp8bKST(thu, 15, 25, 0)},
			{"thu 20:00:00", wp8bKST(thu, 20, 0, 0)},
			{"thu 20:00:30", wp8bKST(thu, 20, 0, 30)},
			{"thu 20:01:00", wp8bKST(thu, 20, 1, 0)},
			{"xmas 10:00:00 holiday", wp8bKST(xmas, 10, 0, 0)},
			{"xmas 10:00:30 holiday", wp8bKST(xmas, 10, 0, 30)},
			{"xmas 10:01:00 holiday", wp8bKST(xmas, 10, 1, 0)},
			{"sat 02:00:00", wp8bKST(sat, 2, 0, 0)},
			{"sat 02:00:30", wp8bKST(sat, 2, 0, 30)},
			{"sat 02:01:00", wp8bKST(sat, 2, 1, 0)},
		}
		for _, p := range closed {
			if err := c.poll(p.at); err != nil {
				t.Fatalf("%s: off-session poll must succeed, got %v", p.label, err)
			}
			if got := v.orderPostCount(); got != 0 {
				t.Fatalf("%s: %d order POST(s) outside the KRX regular session", p.label, got)
			}
			if ep := c.runner.state.exitEpoch["005930"]; ep != 0 {
				t.Fatalf("%s: exit epoch bumped to %d without a dispatch", p.label, ep)
			}
			if c.guard.IsHalted() {
				t.Fatalf("%s: off-session poll halted the executor", p.label)
			}
		}
		if err := c.poll(wp8bKST(mon, 9, 0, 30)); err != nil {
			t.Fatalf("next session poll: %v", err)
		}
		if got := v.orderPostCount(); got != 1 {
			t.Fatalf("next trading day 09:00:30: %d order POST(s), want exactly the queued exit", got)
		}
		v.mu.Lock()
		sold := v.orderPosts[0]["ORD_QTY"]
		v.mu.Unlock()
		if sold != "10" {
			t.Fatalf("queued exit must sell the held 10 shares, sent %s", sold)
		}
	})

	t.Run("after_hours_tender_entry_waits_for_next_session", func(t *testing.T) {
		fri := timeline.MakeDate(2026, time.December, 18)
		nextMon := timeline.MakeDate(2026, time.December, 21)
		v, f := wp8bSetupLive(t, 50_000_000)
		f.windows = wp8bProductionSessionWindows
		item := wp8bTenderItem(t, v, fri, 21)
		v.setDart([]opendart.ListItem{item}, fri.Compact())

		c := newWP8bClockedRunner(t, v, f)
		for _, at := range []time.Time{wp8bKST(fri, 18, 30, 0), wp8bKST(fri, 18, 30, 30), wp8bKST(fri, 18, 31, 0)} {
			if err := c.poll(at); err != nil {
				t.Fatalf("friday evening poll: %v", err)
			}
		}
		if got := v.orderPostCount(); got != 0 {
			t.Fatalf("friday 18:30 tender filing: %d order POST(s) outside the session", got)
		}
		if err := c.wal.Close(); err != nil {
			t.Fatal(err)
		}

		c2 := newWP8bClockedRunner(t, v, f)
		if err := c2.poll(wp8bKST(nextMon, 9, 0, 30)); err != nil {
			t.Fatalf("monday open poll: %v", err)
		}
		if got := v.orderPostCount(); got != 1 {
			t.Fatalf("monday 09:00:30: %d order POST(s), want the queued tender entry", got)
		}
		var entries int
		for _, rec := range c2.wal.Records() {
			if rec.Kind == "PRE_SUBMIT" && rec.Side == ledger.SideBuy && rec.Symbol == "005930" {
				entries++
			}
		}
		if entries != 1 {
			t.Fatalf("expected one buy PRE_SUBMIT for the queued filing, got %d", entries)
		}
		cids := wp8bEntryCIDs(t, c2.wal)
		if len(cids) != 1 {
			t.Fatalf("expected one queued entry order, got %v", cids)
		}
		if e, ok := c2.guard.Order(cids[0]); !ok || e.State != execution.StateAcked {
			t.Fatalf("queued entry should be acked by the venue, got %+v", e)
		}
	})
}

func TestWP8bL3WithdrawalCancelAllowedInClosingCallButNotAfterClose(t *testing.T) {
	t.Parallel()
	day := timeline.MakeDate(2026, time.December, 22)
	for _, tc := range []struct {
		label      string
		at         time.Time
		wantCancel int
	}{
		{"closing call 15:25", wp8bKST(day, 15, 25, 0), 1},
		{"after close 18:30", wp8bKST(day, 18, 30, 0), 0},
	} {
		t.Run(tc.label, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			offer := wp8bTenderItem(t, v, day, 41)
			v.setDart([]opendart.ListItem{offer}, "")
			c := newWP8bClockedRunner(t, v, f)
			if err := c.poll(wp8bKST(day, 10, 0, 0)); err != nil {
				t.Fatalf("entry poll: %v", err)
			}
			if v.orderPostCount() != 1 {
				t.Fatalf("setup: expected one working entry order, posts=%d", v.orderPostCount())
			}
			withdrawal := opendart.ListItem{CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수철회신고서", RceptNo: day.Compact() + "000042", RceptDt: day.Compact()}
			v.mu.Lock()
			v.zips[withdrawal.RceptNo] = makeMockZipXML(t, "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 "+offer.RceptNo+"</P></DOCUMENT>")
			v.mu.Unlock()
			v.setDart([]opendart.ListItem{offer, withdrawal}, "")
			_ = c.poll(tc.at)
			v.mu.Lock()
			cancels := v.cancelPost
			v.mu.Unlock()
			if cancels != tc.wantCancel {
				t.Fatalf("%s: %d withdrawal cancel POST(s), want %d", tc.label, cancels, tc.wantCancel)
			}
			if got := v.orderPostCount(); got != 1 {
				t.Fatalf("%s: withdrawal must not send new orders, posts=%d", tc.label, got)
			}
		})
	}
}
