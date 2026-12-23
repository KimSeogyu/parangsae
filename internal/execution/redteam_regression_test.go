package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRT_V01_DailyLossKillSwitchCannotBeBypassedByOtherDate(t *testing.T) {
	strat := "kr_tender_exchange_v1"
	rec, err := VerifyProvenReceiptBytes(validReceiptJSON(strat), strat)
	if err != nil {
		t.Fatal(err)
	}
	maxOrd, _ := fixed.NotionalFromInt(5_000_000)
	maxLoss, _ := fixed.NotionalFromInt(500_000)
	initCash, _ := fixed.CashFromInt(10_000_000)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dtActive := timeline.MakeDate(2026, time.December, 22)
	dtPast := timeline.MakeDate(2020, time.January, 1)
	dtFuture := timeline.MakeDate(2026, time.December, 23)

	walPath := filepath.Join(t.TempDir(), "v01.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	port := &scriptedPort{
		mode: ModeLive,
		account: AccountState{
			Cash:             initCash,
			SettledT2Cash:    initCash,
			HasSettledT2Cash: true,
		},
	}
	flags := LiveSafetyFlags{
		Mode:            ModeLive,
		ConfirmLive:     true,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    strat,
		Receipt:         &rec,
	}
	guard, err := NewGuardedExecutor(port, flags, wal)
	if err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	clockUs := dtActive.KSTMarketOpenMicros() + 1_000_000
	guard.SetClock(func() timeline.UtcMicros { return clockUs })

	local := ledger.New(initCash, ledger.AccountingFIFO)
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	loss600k, _ := fixed.CashFromInt(600_000)
	if err := guard.AddDailyLoss(dtActive, loss600k); err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	if !guard.IsHalted() {
		_ = wal.Close()
		t.Fatal("expected daily loss cap breach to latch halt")
	}
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}

	if err := guard.OperatorReset(dtPast); !errors.Is(err, ErrDailyLossKillSwitch) || !guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected past-date OperatorReset(2020-01-01) blocked by ErrDailyLossKillSwitch, got err=%v halted=%v", err, guard.IsHalted())
	}
	if err := guard.OperatorReset(dtActive); !errors.Is(err, ErrDailyLossKillSwitch) || !guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected same-day OperatorReset blocked by ErrDailyLossKillSwitch, got err=%v halted=%v", err, guard.IsHalted())
	}
	if err := guard.OperatorReset(dtFuture); !errors.Is(err, ErrOperatorResetBlocked) || !guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected future-date OperatorReset(2026-12-23) while clock is 2026-12-22 to fail, got err=%v halted=%v", err, guard.IsHalted())
	}
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "v01-blocked-live",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dtActive,
	}); !errors.Is(err, ErrHalted) {
		_ = wal.Close()
		t.Fatalf("expected live Dispatch after blocked OperatorReset to return ErrHalted, got %v", err)
	}

	if err := wal.Append(WALRecord{
		Kind:        "OPERATOR_RESET",
		TimestampUs: clockUs,
		Date:        dtPast.ISO(),
		HaltEpoch:   guard.CurrentHaltEpoch(),
	}); err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	if err := wal.Append(WALRecord{
		Kind:        "OPERATOR_RESET",
		TimestampUs: clockUs,
		Date:        dtFuture.ISO(),
		HaltEpoch:   guard.CurrentHaltEpoch(),
	}); err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	_ = wal.Close()

	wal2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal2.Close() }()
	guard2, err := NewGuardedExecutor(port, flags, wal2)
	if err != nil {
		t.Fatal(err)
	}
	if !guard2.IsHalted() {
		t.Fatal("expected WAL replay with forged past/future OPERATOR_RESET to keep halt latched")
	}

	clockUs = dtFuture.KSTMarketOpenMicros() + 1_000_000
	guard2.SetClock(func() timeline.UtcMicros { return clockUs })
	if err := guard2.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatal(err)
	}
	if err := guard2.OperatorReset(dtFuture); err != nil || guard2.IsHalted() {
		t.Fatalf("expected legitimate next-day OperatorReset after clock advances to succeed, got err=%v halted=%v", err, guard2.IsHalted())
	}
}

func TestRT_V02_EvQueryNotFoundNeverWipesAckedOrBoundOrder(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.December, 22)
	nowUs := dt.KSTMarketOpenMicros() + 1_000_000

	submits := 0
	port := &scriptedPort{
		mode: ModePaper,
		submitFn: func(_ context.Context, req OrderRequest) (OrderReport, error) {
			submits++
			return OrderReport{
				ClientOrderID: req.ClientOrderID,
				BrokerOrgNo:   "91252",
				BrokerOrderID: fmt.Sprintf("B-%d", 1000+submits),
				State:         StateAcked,
			}, nil
		},
		cancelFn: func(_ context.Context, _ CancelRequest) (OrderReport, error) {
			return OrderReport{}, context.DeadlineExceeded
		},
		queryFn: func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
			return OrderReport{}, ErrOrderNotFound
		},
	}

	wal, err := OpenWAL(filepath.Join(t.TempDir(), "v02.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()

	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return nowUs })

	rep1, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "cid-1",
		IntentID:      "intent-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if err != nil || rep1.State != StateAcked || rep1.BrokerOrderID != "B-1001" {
		t.Fatalf("unexpected initial dispatch: rep=%+v err=%v", rep1, err)
	}

	_, _ = guard.CancelOrder(context.Background(), "cid-1")
	nowUs += 60 * 1_000_000

	resRep, resErr := guard.ResolveUnknown(context.Background(), "cid-1", dt, true)
	if !errors.Is(resErr, ErrPayloadInvalid) {
		t.Fatalf("expected EvQueryNotFound on already-Acked order to return ErrPayloadInvalid, got rep=%+v err=%v", resRep, resErr)
	}
	after, ok := guard.Order("cid-1")
	if !ok || after.State != StateUnknown || !after.Acked || after.BrokerOrderID != "B-1001" {
		t.Fatalf("expected cid-1 to retain StateUnknown, Acked=true, BrokerOrderID=B-1001, got %+v", after)
	}
	if !guard.IsHalted() {
		t.Fatal("expected executor to remain halted")
	}

	boundEntry := OrderEntry{
		ClientOrderID: "bound-only",
		OrderQty:      qty10,
		State:         StateUnknown,
		Sent:          true,
		Acked:         false,
		BrokerOrderID: "B-BOUND-1",
	}
	beforeBound := boundEntry
	if _, err := StepOrder(&boundEntry, EvQueryNotFound, StepOrderOptions{NotFoundAuthoritative: true, MaxAttempts: 2}); !errors.Is(err, ErrPayloadInvalid) || boundEntry != beforeBound {
		t.Fatalf("expected EvQueryNotFound with non-empty BrokerOrderID to fail without mutation, got err=%v entry=%+v", err, boundEntry)
	}
}

func TestRT_V04_RejectsWhitespacePaddedClientOrderIDAndIntentID(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.December, 22)

	submits := 0
	port := &scriptedPort{
		mode: ModePaper,
		submitFn: func(_ context.Context, req OrderRequest) (OrderReport, error) {
			submits++
			return OrderReport{
				ClientOrderID: req.ClientOrderID,
				BrokerOrgNo:   "91252",
				BrokerOrderID: fmt.Sprintf("B-%d", submits),
				State:         StateAcked,
			}, nil
		},
	}
	wal, err := OpenWAL(filepath.Join(t.TempDir(), "v04.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}

	baseReq := OrderRequest{
		ClientOrderID: "order-1",
		IntentID:      "intent-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	}
	if _, err := guard.Dispatch(context.Background(), nil, baseReq); err != nil {
		t.Fatalf("initial dispatch failed: %v", err)
	}

	paddedCID := baseReq
	paddedCID.ClientOrderID = "order-1 "
	if _, err := guard.Dispatch(context.Background(), nil, paddedCID); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected trailing-space ClientOrderID rejected with ErrInvalidOrder, got %v", err)
	}

	paddedIntent := baseReq
	paddedIntent.ClientOrderID = "order-2"
	paddedIntent.IntentID = " intent-1 "
	if _, err := guard.Dispatch(context.Background(), nil, paddedIntent); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected padded IntentID rejected with ErrInvalidOrder, got %v", err)
	}

	paddedSym := baseReq
	paddedSym.ClientOrderID = "order-3"
	paddedSym.IntentID = "intent-3"
	paddedSym.Symbol = " 005930 "
	if _, err := guard.Dispatch(context.Background(), nil, paddedSym); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected padded Symbol rejected with ErrInvalidOrder, got %v", err)
	}

	if submits != 1 {
		t.Fatalf("expected exactly 1 broker submit, got %d", submits)
	}
}

func TestRT_V06_SyncWorkingOrdersNeverForceExpiresLivePartiallyFilledOrder(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	qty5, _ := fixed.QtyFromInt(5)
	dt1 := timeline.MakeDate(2026, time.December, 21)
	dt2 := timeline.MakeDate(2026, time.December, 22)

	port := &scriptedPort{
		mode: ModePaper,
		queryFn: func(_ context.Context, cid, _, _ string, _ timeline.Date) (OrderReport, error) {
			return OrderReport{
				ClientOrderID: cid,
				BrokerOrgNo:   "01234",
				BrokerOrderID: "ORD-v06",
				State:         StatePartiallyFilled,
				FilledQty:     qty5,
				AvgFillPrice:  px50k,
			}, nil
		},
	}
	wal, err := OpenWAL(filepath.Join(t.TempDir(), "v06.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return dt1.KSTMarketOpenMicros() + 1_000_000 })

	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "v06-part",
		IntentID:      "v06-intent",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt1,
	}); err != nil {
		t.Fatal(err)
	}

	deltas, err := guard.SyncWorkingOrders(context.Background(), dt2)
	if err != nil {
		t.Fatalf("SyncWorkingOrders failed: %v", err)
	}
	if len(deltas) != 1 || deltas[0].State != StatePartiallyFilled || deltas[0].DeltaQty != qty5 {
		t.Fatalf("expected 1 StatePartiallyFilled delta of 5 shares, got %+v", deltas)
	}
	ord, ok := guard.Order("v06-part")
	if !ok || ord.State != StatePartiallyFilled || ord.FilledQty != qty5 {
		t.Fatalf("expected order to remain StatePartiallyFilled (5/10), got %+v", ord)
	}

	port.queryFn = func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{}, ErrOrderNotFound
	}
	if _, err := guard.SyncWorkingOrders(context.Background(), dt2); !errors.Is(err, ErrOrderNotFound) || !guard.IsHalted() {
		t.Fatalf("expected ErrOrderNotFound on partially-filled order to halt rather than force-expire, got err=%v halted=%v", err, guard.IsHalted())
	}
}

func TestRT_V07_PoisonedWALRejectedStrict(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name  string
		lines []string
	}{
		{
			name: "empty_date_operator_reset",
			lines: []string{
				`{"kind":"HALT","halt_epoch":1,"reason":"test"}`,
				`{"kind":"OPERATOR_RESET","date":"","halt_epoch":1}`,
			},
		},
		{
			name: "invalid_daily_loss_date",
			lines: []string{
				`{"kind":"DAILY_LOSS","date":"not-a-date","loss_ticks":100000000}`,
			},
		},
		{
			name: "overfill_record",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000}`,
				`{"kind":"POST_FILL","client_order_id":"c1","state":"Filled","sent":true,"order_qty_ticks":1000000000,"fill_qty_ticks":99900000000}`,
			},
		},
		{
			name: "overfill_against_prior_order_qty",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000}`,
				`{"kind":"POST_FILL","client_order_id":"c1","state":"Filled","sent":true,"fill_qty_ticks":2000000000}`,
			},
		},
		{
			name: "pending_new_wipes_sent_and_fills",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000}`,
				`{"kind":"POST_FILL","client_order_id":"c1","state":"PartiallyFilled","sent":true,"order_qty_ticks":1000000000,"fill_qty_ticks":500000000}`,
				`{"kind":"REPORT","client_order_id":"c1","state":"PendingNew","sent":false,"order_qty_ticks":1000000000}`,
			},
		},
		{
			name: "negative_stop_price",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000,"stop_price_ticks":-1}`,
			},
		},
		{
			name: "negative_expected_price",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000,"expected_price_ticks":-1}`,
			},
		},
		{
			name: "negative_expected_cost",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000,"expected_cost_ticks":-1}`,
			},
		},
		{
			name: "negative_attempt",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000,"attempt":-1}`,
			},
		},
		{
			name: "terminal_state_regression",
			lines: []string{
				`{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000}`,
				`{"kind":"REPORT","client_order_id":"c1","state":"Filled","sent":true,"order_qty_ticks":1000000000,"fill_qty_ticks":1000000000}`,
				`{"kind":"REPORT","client_order_id":"c1","state":"Acked","sent":true,"order_qty_ticks":1000000000}`,
			},
		},
	}

	port := &scriptedPort{mode: ModePaper}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".wal.jsonl")
			body := strings.Join(tc.lines, "\n") + "\n"
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			w, err := OpenWAL(p)
			if err != nil {
				if !errors.Is(err, ErrCorruptWAL) {
					t.Fatalf("expected ErrCorruptWAL on OpenWAL, got %v", err)
				}
				return
			}
			defer func() { _ = w.Close() }()
			if _, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, w); !errors.Is(err, ErrCorruptWAL) {
				t.Fatalf("expected ErrCorruptWAL on replayWALStartup, got %v", err)
			}
		})
	}
}

func TestRT_V09_WALAppendFailureAfterBrokerFillHaltsAndReturnsFillReport(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.December, 22)

	wal, err := OpenWAL(filepath.Join(t.TempDir(), "v09.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	port := &scriptedPort{
		mode: ModePaper,
		submitFn: func(_ context.Context, req OrderRequest) (OrderReport, error) {
			_ = wal.Close()
			return OrderReport{
				ClientOrderID: req.ClientOrderID,
				BrokerOrgNo:   "91252",
				BrokerOrderID: "B-9999",
				State:         StateFilled,
				FilledQty:     qty10,
				AvgFillPrice:  px50k,
			}, nil
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}

	rep, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "v09-cid-1",
		IntentID:      "v09-intent-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if !errors.Is(err, ErrWALClosed) {
		t.Fatalf("expected ErrWALClosed on REPORT append failure, got %v", err)
	}
	if !guard.IsHalted() || !guard.IsAlerted() {
		t.Fatalf("expected WAL append failure after broker fill to latch halt+alert, got halted=%v alerted=%v", guard.IsHalted(), guard.IsAlerted())
	}
	if rep.State != StateFilled || rep.FilledQty != qty10 || rep.BrokerOrderID != "B-9999" {
		t.Fatalf("expected Dispatch to return actual fill report alongside WAL error, got %+v", rep)
	}
}

func TestRT_V17_ReceiptRejectsZeroPreregUnknownFieldsRevokedAndCounterexample(t *testing.T) {
	strat := "kr_tender_exchange_v1"
	validHash := strings.Repeat("b", 64)

	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "all_zero_prereg_sha256",
			raw: fmt.Sprintf(`{
				"status": "PROVEN_VALID",
				"strategy_name": %q,
				"hypothesis_id": "H-1",
				"prereg_sha256": %q,
				"cumulative_trials_m": 1,
				"propositions": [
					{"index": 1, "passed": true},
					{"index": 2, "passed": true},
					{"index": 3, "passed": true},
					{"index": 4, "passed": true}
				],
				"net_excess_ticks": 100,
				"holdout": {"evaluated": true, "net_excess_ticks": 100}
			}`, strat, strings.Repeat("0", 64)),
		},
		{
			name: "unknown_revoked_true",
			raw: fmt.Sprintf(`{
				"status": "PROVEN_VALID",
				"strategy_name": %q,
				"hypothesis_id": "H-1",
				"prereg_sha256": %q,
				"cumulative_trials_m": 1,
				"revoked": true,
				"propositions": [
					{"index": 1, "passed": true},
					{"index": 2, "passed": true},
					{"index": 3, "passed": true},
					{"index": 4, "passed": true}
				],
				"net_excess_ticks": 100,
				"holdout": {"evaluated": true, "net_excess_ticks": 100}
			}`, strat, validHash),
		},
		{
			name: "conflicting_proposition_verdict",
			raw: fmt.Sprintf(`{
				"status": "PROVEN_VALID",
				"strategy_name": %q,
				"hypothesis_id": "H-1",
				"prereg_sha256": %q,
				"cumulative_trials_m": 1,
				"propositions": [
					{"index": 1, "passed": true, "verdict": "REFUTED"},
					{"index": 2, "passed": true},
					{"index": 3, "passed": true},
					{"index": 4, "passed": true}
				],
				"net_excess_ticks": 100,
				"holdout": {"evaluated": true, "net_excess_ticks": 100}
			}`, strat, validHash),
		},
		{
			name: "proposition_nonempty_counterexample",
			raw: fmt.Sprintf(`{
				"status": "PROVEN_VALID",
				"strategy_name": %q,
				"hypothesis_id": "H-1",
				"prereg_sha256": %q,
				"cumulative_trials_m": 1,
				"propositions": [
					{"index": 1, "passed": true, "counterexample": "lookahead diff"},
					{"index": 2, "passed": true},
					{"index": 3, "passed": true},
					{"index": 4, "passed": true}
				],
				"net_excess_ticks": 100,
				"holdout": {"evaluated": true, "net_excess_ticks": 100}
			}`, strat, validHash),
		},
		{
			name: "unknown_top_level_forged_signature",
			raw: fmt.Sprintf(`{
				"status": "PROVEN_VALID",
				"strategy_name": %q,
				"hypothesis_id": "H-1",
				"prereg_sha256": %q,
				"cumulative_trials_m": 1,
				"forged_signature": "none",
				"propositions": [
					{"index": 1, "passed": true},
					{"index": 2, "passed": true},
					{"index": 3, "passed": true},
					{"index": 4, "passed": true}
				],
				"net_excess_ticks": 100,
				"holdout": {"evaluated": true, "net_excess_ticks": 100}
			}`, strat, validHash),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := VerifyProvenReceiptBytes([]byte(tc.raw), strat); !errors.Is(err, ErrInvalidReceipt) {
				t.Fatalf("%s: expected ErrInvalidReceipt, got %v", tc.name, err)
			}
		})
	}
}

func TestRT_V20_DispatchRejectsInvalidTIFAndEmptyBrokerOrderIDOnAck(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.December, 22)

	port := &scriptedPort{
		mode: ModePaper,
		submitFn: func(_ context.Context, req OrderRequest) (OrderReport, error) {
			return OrderReport{
				ClientOrderID: req.ClientOrderID,
				BrokerOrderID: "",
				State:         StateAcked,
			}, nil
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "v20-bad-tif",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TimeInForce(255),
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	}); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected invalid TIF=255 rejected with ErrInvalidOrder, got %v", err)
	}

	rep, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "v20-empty-bid",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if !errors.Is(err, ErrPayloadInvalid) || rep.State == StateAcked || !guard.IsHalted() {
		t.Fatalf("expected empty BrokerOrderID on StateAcked to return ErrPayloadInvalid + HALT, got rep=%+v err=%v halted=%v", rep, err, guard.IsHalted())
	}
}

func TestR2_06_WALReplayRejectsIllegalStateRegressionsAndZeroFillFilled(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
	}{
		{
			name: "partial_fill_regresses_to_rejected",
			lines: []string{
				`{"ts_us":1,"kind":"PRE_SUBMIT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"PendingNew","sent":true}`,
				`{"ts_us":2,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"fill_qty_ticks":500000000,"broker_order_id":"B1","state":"PartiallyFilled","sent":true,"acked":true}`,
				`{"ts_us":3,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"Rejected","sent":false}`,
			},
		},
		{
			name: "partial_fill_regresses_to_acked",
			lines: []string{
				`{"ts_us":1,"kind":"PRE_SUBMIT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"PendingNew","sent":true}`,
				`{"ts_us":2,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"fill_qty_ticks":500000000,"broker_order_id":"B1","state":"PartiallyFilled","sent":true,"acked":true}`,
				`{"ts_us":3,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"broker_order_id":"B1","state":"Acked","sent":true,"acked":true}`,
			},
		},
		{
			name: "acked_regresses_to_sent_pending_new",
			lines: []string{
				`{"ts_us":1,"kind":"PRE_SUBMIT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"PendingNew","sent":true}`,
				`{"ts_us":2,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"broker_order_id":"B1","state":"Acked","sent":true,"acked":true}`,
				`{"ts_us":3,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"PendingNew","sent":true}`,
			},
		},
		{
			name: "state_filled_with_zero_fill_qty",
			lines: []string{
				`{"ts_us":1,"kind":"PRE_SUBMIT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"PendingNew","sent":true}`,
				`{"ts_us":2,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"fill_qty_ticks":0,"broker_order_id":"B1","state":"Filled","sent":true,"acked":true}`,
			},
		},
		{
			name: "state_partially_filled_with_full_qty",
			lines: []string{
				`{"ts_us":1,"kind":"PRE_SUBMIT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"state":"PendingNew","sent":true}`,
				`{"ts_us":2,"kind":"REPORT","client_order_id":"c1","intent_id":"i1","symbol":"005930","side":1,"order_type":1,"order_qty_ticks":1000000000,"fill_qty_ticks":1000000000,"broker_order_id":"B1","state":"PartiallyFilled","sent":true,"acked":true}`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			walPath := filepath.Join(t.TempDir(), "r2_06.wal")
			if err := os.WriteFile(walPath, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			wal, err := OpenWAL(walPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = wal.Close() }()
			if _, err := NewGuardedExecutor(&scriptedPort{mode: ModePaper}, LiveSafetyFlags{Mode: ModePaper}, wal); !errors.Is(err, ErrCorruptWAL) {
				t.Fatalf("expected ErrCorruptWAL for %s, got %v", tc.name, err)
			}
		})
	}
}
