package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

type transitionsFile struct {
	Checks struct {
		States    int `json:"states"`
		Events    int `json:"events"`
		CellCount int `json:"cell_count"`
	} `json:"checks"`
	Cells []struct {
		State        string   `json:"state"`
		Event        string   `json:"event"`
		ModelAllowed []string `json:"model_allowed"`
	} `json:"cells"`
}

func allNineStates() []OrderState {
	return []OrderState{
		StatePendingNew,
		StateAcked,
		StatePartiallyFilled,
		StateFilled,
		StatePendingCancel,
		StateCanceled,
		StateRejected,
		StateExpired,
		StateUnknown,
	}
}

func allThirteenEvents() []LifecycleEvent {
	return []LifecycleEvent{
		EvAck,
		EvFill,
		EvCancelRequested,
		EvCancelDenied,
		EvCancelConfirmed,
		EvReject,
		EvExpire,
		EvTimeout,
		EvQueryFilled,
		EvQueryCanceled,
		EvQueryExpired,
		EvQueryNotFound,
		EvRaceFill,
	}
}

func exerciseStepOrderOutcomes(t *testing.T, cur OrderState, ev LifecycleEvent) []string {
	t.Helper()
	q0, _ := fixed.QtyFromInt(0)
	q1, _ := fixed.QtyFromInt(1)
	q2, _ := fixed.QtyFromInt(2)
	q3, _ := fixed.QtyFromInt(3)

	type probe struct {
		entry       OrderEntry
		fillTarget  fixed.Qty
		auth        bool
		maxAttempts int
	}

	baseQty := q2
	baseFilled := q0
	switch cur {
	case StatePartiallyFilled:
		baseQty = q3
		baseFilled = q1
	case StateFilled:
		baseFilled = q2
	}

	var probes []probe
	switch {
	case (cur == StatePendingNew || cur == StateAcked || cur == StatePendingCancel) && ev == EvFill:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true, Acked: cur == StateAcked}, fillTarget: q1, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true, Acked: cur == StateAcked}, fillTarget: q2, maxAttempts: 2},
		}
	case cur == StatePartiallyFilled && ev == EvFill:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q3, FilledQty: q1, Sent: true, Acked: true}, fillTarget: q2, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q3, FilledQty: q1, Sent: true, Acked: true}, fillTarget: q3, maxAttempts: 2},
		}
	case cur == StatePendingNew && ev == EvCancelRequested:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, Sent: false}, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, Sent: true}, maxAttempts: 2},
		}
	case cur == StatePendingCancel && ev == EvCancelDenied:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true, Acked: true}, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q1, Sent: true, Acked: false}, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true, Acked: false}, maxAttempts: 2},
		}
	case cur == StateUnknown && ev == EvQueryNotFound:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Attempt: 0, Sent: true}, auth: true, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Attempt: 1, Sent: true}, auth: true, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Attempt: 0, Sent: true}, auth: false, maxAttempts: 2},
		}
	case cur == StateUnknown && ev == EvQueryFilled:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true}, fillTarget: q2, maxAttempts: 2},
		}
	case cur == StateUnknown && (ev == EvQueryCanceled || ev == EvQueryExpired):
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true}, fillTarget: q0, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true}, fillTarget: q1, maxAttempts: 2},
		}
	case cur == StateCanceled && ev == EvRaceFill:
		probes = []probe{
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true}, fillTarget: q1, maxAttempts: 2},
			{entry: OrderEntry{State: cur, OrderQty: q2, FilledQty: q0, Sent: true}, fillTarget: q2, maxAttempts: 2},
		}
	default:
		probes = []probe{
			{
				entry: OrderEntry{
					State:     cur,
					OrderQty:  baseQty,
					FilledQty: baseFilled,
					Sent:      true,
					Acked:     cur == StateAcked || cur == StatePartiallyFilled,
				},
				fillTarget:  q1,
				maxAttempts: 2,
			},
		}
	}

	seen := make(map[string]bool)
	for _, p := range probes {
		cp := p.entry
		next, err := StepOrder(&cp, ev, StepOrderOptions{FillTargetQty: p.fillTarget, NotFoundAuthoritative: p.auth, MaxAttempts: p.maxAttempts})
		if err != nil {
			t.Fatalf("expected legal StepOrder(%s, %s) to succeed, got err=%v", cur, ev, err)
		}
		if cp.State != next {
			t.Fatalf("StepOrder(%s, %s) returned %s != entry.State %s", cur, ev, next, cp.State)
		}
		seen[next.String()] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestOrderLifecycle117CellTransitionsJSONParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "specs", "tla", "execution", "transitions.json"))
	if err != nil {
		t.Fatalf("read transitions.json: %v", err)
	}
	var tf transitionsFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		t.Fatalf("unmarshal transitions.json: %v", err)
	}
	if tf.Checks.States != 9 || tf.Checks.Events != 13 || tf.Checks.CellCount != 117 || len(tf.Cells) != 117 {
		t.Fatalf("unexpected transitions.json dimensions: %+v len=%d", tf.Checks, len(tf.Cells))
	}

	for _, st := range allNineStates() {
		b, err := json.Marshal(st)
		if err != nil {
			t.Fatalf("marshal %s: %v", st, err)
		}
		var roundTrip OrderState
		if err := json.Unmarshal(b, &roundTrip); err != nil || roundTrip != st {
			t.Fatalf("round-trip %s -> %s -> %s (err=%v)", st, string(b), roundTrip, err)
		}
		wantWorking := st == StatePendingNew || st == StateAcked || st == StatePartiallyFilled || st == StatePendingCancel
		wantTerminal := st == StateFilled || st == StateCanceled || st == StateRejected || st == StateExpired
		if st.IsWorking() != wantWorking || st.IsTerminal() != wantTerminal {
			t.Fatalf("state %s working=%v (want %v) terminal=%v (want %v)", st, st.IsWorking(), wantWorking, st.IsTerminal(), wantTerminal)
		}
	}
	var zeroState OrderState
	if err := json.Unmarshal([]byte(`"BogusState"`), &zeroState); err == nil {
		t.Fatal("expected UnmarshalJSON to reject unknown state")
	}

	seenCells := make(map[string]bool, 117)
	q2, _ := fixed.QtyFromInt(2)
	qOver, _ := fixed.QtyFromInt(3)

	for _, cell := range tf.Cells {
		st, err := ParseOrderState(cell.State)
		if err != nil {
			t.Fatalf("ParseOrderState(%q): %v", cell.State, err)
		}
		ev, err := ParseLifecycleEvent(cell.Event)
		if err != nil {
			t.Fatalf("ParseLifecycleEvent(%q): %v", cell.Event, err)
		}
		key := st.String() + ":" + ev.String()
		if seenCells[key] {
			t.Fatalf("duplicate cell %s in transitions.json", key)
		}
		seenCells[key] = true

		gotStates := AllowedTransitions(st, ev)
		gotStrings := make([]string, len(gotStates))
		for i, gs := range gotStates {
			gotStrings[i] = gs.String()
		}
		wantStrings := append([]string(nil), cell.ModelAllowed...)
		sort.Strings(wantStrings)
		gotSorted := append([]string(nil), gotStrings...)
		sort.Strings(gotSorted)

		if !slices.Equal(gotStrings, wantStrings) || !slices.Equal(gotSorted, wantStrings) {
			t.Fatalf("AllowedTransitions(%s, %s) = %v, want %v", st, ev, gotStrings, wantStrings)
		}

		if len(wantStrings) == 0 {
			before := OrderEntry{
				ClientOrderID: "cid-illegal",
				State:         st,
				OrderQty:      q2,
				Sent:          true,
				Acked:         st == StateAcked,
			}
			cp := before
			gotNext, stepErr := StepOrder(&cp, ev, StepOrderOptions{FillTargetQty: q2, NotFoundAuthoritative: true, MaxAttempts: 2})
			if !errors.Is(stepErr, ErrInvalidTransition) || gotNext != st || cp != before {
				t.Fatalf("illegal cell (%s, %s): got (%s, %v) entry=%+v want (%s, ErrInvalidTransition)", st, ev, gotNext, stepErr, cp, st)
			}
			continue
		}

		reached := exerciseStepOrderOutcomes(t, st, ev)
		if !slices.Equal(reached, wantStrings) {
			t.Fatalf("StepOrder outcomes for (%s, %s) = %v, want %v", st, ev, reached, wantStrings)
		}

		if ev == EvFill || ev == EvRaceFill || ev == EvQueryFilled || ev == EvQueryCanceled || ev == EvQueryExpired || ev == EvQueryNotFound {
			overEntry := OrderEntry{State: st, OrderQty: q2, Sent: true}
			beforeOver := overEntry
			if _, overErr := StepOrder(&overEntry, ev, StepOrderOptions{FillTargetQty: qOver, NotFoundAuthoritative: true, MaxAttempts: 2}); !errors.Is(overErr, ErrPayloadInvalid) || overEntry != beforeOver {
				t.Fatalf("expected overfill on (%s, %s) to return ErrPayloadInvalid without mutation, got err=%v entry=%+v", st, ev, overErr, overEntry)
			}
		}
	}

	for _, st := range allNineStates() {
		for _, ev := range allThirteenEvents() {
			key := st.String() + ":" + ev.String()
			if !seenCells[key] {
				t.Fatalf("missing cell %s from 9x13 matrix verification", key)
			}
		}
	}
}

func validReceiptJSON(strategyName string) []byte {
	prereg := strings.Repeat("a1b2c3d4", 8)
	return []byte(fmt.Sprintf(`{
  "status": "PROVEN_VALID",
  "strategy_name": %q,
  "hypothesis_id": "H-KR-TENDER-001",
  "prereg_sha256": %q,
  "cumulative_trials_m": 3,
  "propositions": [
    {"index": 1, "name": "Causality", "passed": true},
    {"index": 2, "name": "Conservation", "passed": true},
    {"index": 3, "name": "Fragility", "passed": true},
    {"index": 4, "name": "Holdout", "passed": true}
  ],
	"net_excess_ticks": 1250000000000,
  "holdout": {
    "evaluated": true,
    "net_excess_ticks": 1250000000000
  },
  "appendix": {
    "win_rate": 0.75,
    "annual_sharpe": 2.41,
    "max_drawdown": 0.04,
    "dsr": 0.9912,
    "pnl_hhi": 0.18
  },
  "provenance": {
    "code_version": %q,
    "data_sha256": %q,
    "stream_sha256": %q,
    "holdout_stream_sha256": %q,
    "config": {
      "strategy_params": "&{minDiscountBps:100}",
      "cost_market": "KRX_KOSPI",
      "buy_fee_bps": 2,
      "sell_fee_bps": 2,
      "slippage_bps": 10,
      "nxt_slippage_extra_bps": 0,
      "has_sell_tax_override": false,
      "sell_tax_override_bps": 0,
      "initial_cash_ticks": 10000000000000000,
      "idle_cash_rate_bps": 300,
      "max_participation_bps": 1000,
      "fill_delay_bars": 1,
      "allow_short": false,
      "short_collateral_bps": 0,
      "default_borrow_fee_bps": 0,
      "short_maturity_days": 0,
      "lot_accounting": 0,
      "holdout_start": "2025-01-01"
    },
    "trial_log": {"seq": 3, "record_sha256": %q, "canonical": true}
  }
}`, strategyName, prereg, CourtCodeVersion, strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64), strings.Repeat("4", 64)))
}

func TestVerifyProvenReceiptBytesAndLiveSafetyFlags(t *testing.T) {
	strat := "kr_tender_exchange_v1"
	rec, err := VerifyProvenReceiptBytes(validReceiptJSON(strat), strat)
	if err != nil {
		t.Fatalf("VerifyProvenReceiptBytes valid failed: %v", err)
	}
	if !rec.IsVerified() || len(rec.SHA256) != 64 || rec.StrategyName != strat {
		t.Fatalf("unexpected VerifiedReceipt: %+v", rec)
	}

	dir := t.TempDir()
	recPath := filepath.Join(dir, "receipt.json")
	if err := os.WriteFile(recPath, validReceiptJSON(strat), 0o600); err != nil {
		t.Fatal(err)
	}
	fileRec, err := VerifyProvenReceiptFile(recPath, strat)
	if err != nil || !fileRec.IsVerified() || fileRec.SHA256 != rec.SHA256 {
		t.Fatalf("VerifyProvenReceiptFile failed: rec=%+v err=%v", fileRec, err)
	}

	if _, err := VerifyProvenReceiptFile("/dev/null", strat); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected /dev/null to fail with ErrInvalidReceipt, got %v", err)
	}
	if _, err := VerifyProvenReceiptBytes(make([]byte, MaxReceiptBytes+1), strat); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected >1MiB receipt to fail with ErrInvalidReceipt, got %v", err)
	}
	if _, err := VerifyProvenReceiptBytes(validReceiptJSON(strat), "kr_rights_exrights_v1"); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected strategy mismatch to fail with ErrInvalidReceipt, got %v", err)
	}
	if _, err := VerifyProvenReceiptBytes(validReceiptJSON(strat), ""); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected empty expectedStrategyName to fail, got %v", err)
	}

	tamperCases := []struct {
		name string
		old  string
		rep  string
	}{
		{"refuted", `"PROVEN_VALID"`, `"REFUTED"`},
		{"p1_failed", `{"index": 1, "name": "Causality", "passed": true}`, `{"index": 1, "name": "Causality", "passed": false}`},
		{"p2_failed", `{"index": 2, "name": "Conservation", "passed": true}`, `{"index": 2, "name": "Conservation", "passed": false}`},
		{"p3_failed", `{"index": 3, "name": "Fragility", "passed": true}`, `{"index": 3, "name": "Fragility", "passed": false}`},
		{"p4_failed", `{"index": 4, "name": "Holdout", "passed": true}`, `{"index": 4, "name": "Holdout", "passed": false}`},
		{"bad_prereg_hex", strings.Repeat("a1b2c3d4", 8), strings.ToUpper(strings.Repeat("a1b2c3d4", 8))},
		{"short_prereg", strings.Repeat("a1b2c3d4", 8), "abc123"},
		{"empty_hyp", `"H-KR-TENDER-001"`, `"  "`},
		{"zero_trials", `"cumulative_trials_m": 3`, `"cumulative_trials_m": 0`},
		{"non_positive_excess", `"net_excess_ticks": 1250000000000,`, `"net_excess_ticks": 0,`},
	}
	baseJSON := string(validReceiptJSON(strat))
	for _, tc := range tamperCases {
		mut := strings.Replace(baseJSON, tc.old, tc.rep, 1)
		if _, err := VerifyProvenReceiptBytes([]byte(mut), strat); !errors.Is(err, ErrInvalidReceipt) {
			t.Fatalf("case %s: expected ErrInvalidReceipt, got %v", tc.name, err)
		}
	}

	maxOrd, _ := fixed.NotionalFromInt(5_000_000)
	maxLoss, _ := fixed.NotionalFromInt(500_000)
	liveFlags := LiveSafetyFlags{
		Mode:            ModeLive,
		ConfirmLive:     true,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    strat,
		Receipt:         &rec,
	}
	if err := liveFlags.Validate(); err != nil {
		t.Fatalf("expected verified ModeLive flags to pass Validate, got %v", err)
	}

	forgedLiteral := VerifiedReceipt{
		SHA256:            strings.Repeat("f", 64),
		Status:            "PROVEN_VALID",
		StrategyName:      strat,
		HypothesisID:      "H-1",
		PreregSHA256:      strings.Repeat("a", 64),
		CumulativeTrialsM: 1,
		Propositions: []ReceiptProposition{
			{Index: 1, Passed: true},
			{Index: 2, Passed: true},
			{Index: 3, Passed: true},
			{Index: 4, Passed: true},
		},
		NetExcessTicks: 100,
		Holdout:        &ReceiptHoldout{Evaluated: true, NetExcessTicks: 100},
	}
	forgedFlags := liveFlags
	forgedFlags.Receipt = &forgedLiteral
	if err := forgedFlags.Validate(); !errors.Is(err, ErrUnsafeLiveFlags) || !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected forged unsealed VerifiedReceipt literal to fail Validate, got %v", err)
	}

	noConfirm := liveFlags
	noConfirm.ConfirmLive = false
	if err := noConfirm.Validate(); !errors.Is(err, ErrUnsafeLiveFlags) {
		t.Fatalf("expected missing ConfirmLive to fail, got %v", err)
	}
	zeroCap := liveFlags
	zeroCap.MaxOrderKRW = fixed.Notional{}
	if err := zeroCap.Validate(); !errors.Is(err, ErrUnsafeLiveFlags) {
		t.Fatalf("expected zero MaxOrderKRW to fail, got %v", err)
	}
	zeroLoss := liveFlags
	zeroLoss.MaxDailyLossKRW = fixed.Notional{}
	if err := zeroLoss.Validate(); !errors.Is(err, ErrUnsafeLiveFlags) {
		t.Fatalf("expected zero MaxDailyLossKRW to fail, got %v", err)
	}
	emptyStrat := liveFlags
	emptyStrat.StrategyName = ""
	if err := emptyStrat.Validate(); !errors.Is(err, ErrUnsafeLiveFlags) {
		t.Fatalf("expected empty StrategyName to fail, got %v", err)
	}
	mismatchFlags := liveFlags
	mismatchFlags.StrategyName = "other_strat"
	if err := mismatchFlags.Validate(); !errors.Is(err, ErrUnsafeLiveFlags) {
		t.Fatalf("expected Receipt.StrategyName != StrategyName to fail, got %v", err)
	}
}

type scriptedPort struct {
	mu          sync.Mutex
	mode        Mode
	account     AccountState
	submitFn    func(ctx context.Context, req OrderRequest) (OrderReport, error)
	cancelFn    func(ctx context.Context, req CancelRequest) (OrderReport, error)
	queryFn     func(ctx context.Context, cid, orgNo, ordID string, date timeline.Date) (OrderReport, error)
	submitCalls int
	cancelCalls int
	queryCalls  int
}

func (p *scriptedPort) Mode() Mode { return p.mode }

func (p *scriptedPort) SubmitOrder(ctx context.Context, req OrderRequest) (OrderReport, error) {
	p.mu.Lock()
	p.submitCalls++
	fn := p.submitFn
	p.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return OrderReport{
		ClientOrderID: req.ClientOrderID,
		BrokerOrgNo:   "01234",
		BrokerOrderID: "ORD-" + req.ClientOrderID,
		State:         StateAcked,
	}, nil
}

func (p *scriptedPort) CancelOrder(ctx context.Context, req CancelRequest) (OrderReport, error) {
	p.mu.Lock()
	p.cancelCalls++
	fn := p.cancelFn
	p.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return OrderReport{
		ClientOrderID: req.ClientOrderID,
		BrokerOrgNo:   req.BrokerOrgNo,
		BrokerOrderID: req.BrokerOrderID,
		State:         StateCanceled,
	}, nil
}

func (p *scriptedPort) QueryOrder(ctx context.Context, req QueryOrderRequest) (OrderReport, error) {
	cid, orgNo, ordID, date := req.ClientOrderID, req.BrokerOrgNo, req.BrokerOrderID, req.Date
	p.mu.Lock()
	p.queryCalls++
	fn := p.queryFn
	p.mu.Unlock()
	if fn != nil {
		return fn(ctx, cid, orgNo, ordID, date)
	}
	return OrderReport{}, ErrOrderNotFound
}

func (p *scriptedPort) FetchAccountState(_ context.Context) (AccountState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.account, nil
}

func TestPersistentLockedWALTornTailAndCorruptInterior(t *testing.T) {
	dir := t.TempDir()
	walPath := filepath.Join(dir, "orders.wal.jsonl")
	w1, err := OpenWAL(walPath)
	if err != nil {
		t.Fatalf("OpenWAL failed: %v", err)
	}
	if _, err := OpenWAL(walPath); !errors.Is(err, ErrWALLocked) {
		_ = w1.Close()
		t.Fatalf("expected second OpenWAL on locked file to return ErrWALLocked, got %v", err)
	}
	if err := w1.Append(WALRecord{Kind: "PRE_SUBMIT", State: StatePendingNew}); !errors.Is(err, ErrEmptyClientOrderID) {
		_ = w1.Close()
		t.Fatalf("expected empty ClientOrderID to return ErrEmptyClientOrderID, got %v", err)
	}
	bigReason := strings.Repeat("R", 128*1024)
	if err := w1.Append(WALRecord{
		Kind:          "REPORT",
		ClientOrderID: "cid-complete-1",
		Symbol:        "005930",
		State:         StateFilled,
		OrderQtyTicks: 10 * fixed.Scale,
		FillQtyTicks:  10 * fixed.Scale,
		Reason:        bigReason,
	}); err != nil {
		_ = w1.Close()
		t.Fatalf("Append >128KiB record failed: %v", err)
	}
	if err := w1.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if err := w1.Append(WALRecord{Kind: "HALT"}); !errors.Is(err, ErrWALClosed) {
		t.Fatalf("expected Append after Close to return ErrWALClosed, got %v", err)
	}

	validBytes, err := os.ReadFile(walPath)
	if err != nil {
		t.Fatal(err)
	}

	f, err := os.OpenFile(walPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"kind":"PRE_SUBMIT","client_order_id":"torn-no-nl"`); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	w2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatalf("OpenWAL with non-newline torn tail failed: %v", err)
	}
	if !w2.HadTornTail() || len(w2.Records()) != 1 || w2.Has("torn-no-nl") {
		_ = w2.Close()
		t.Fatalf("expected torn tail truncation preserving 1 record, got hadTorn=%v len=%d", w2.HadTornTail(), len(w2.Records()))
	}
	afterTrunc, _ := os.ReadFile(walPath)
	if len(afterTrunc) != len(validBytes) {
		_ = w2.Close()
		t.Fatalf("truncated size=%d want %d", len(afterTrunc), len(validBytes))
	}

	paperFlags := LiveSafetyFlags{Mode: ModePaper}
	port := &scriptedPort{mode: ModePaper}
	guard, err := NewGuardedExecutor(port, paperFlags, w2)
	if err != nil {
		_ = w2.Close()
		t.Fatal(err)
	}
	if !guard.IsHalted() || !guard.IsAlerted() {
		_ = w2.Close()
		t.Fatalf("expected HadTornTail WAL to fail-close into halted+alerted, got halted=%v alert=%v", guard.IsHalted(), guard.IsAlerted())
	}
	_ = w2.Close()

	corruptTailNLPath := filepath.Join(dir, "corrupt_tail_nl.wal.jsonl")
	if err := os.WriteFile(corruptTailNLPath, append(append([]byte(nil), validBytes...), []byte("{corrupt_final_line\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	w3, err := OpenWAL(corruptTailNLPath)
	if err != nil {
		t.Fatalf("OpenWAL with corrupt final line failed: %v", err)
	}
	if !w3.HadTornTail() || len(w3.Records()) != 1 {
		_ = w3.Close()
		t.Fatalf("expected corrupt final line truncation, got hadTorn=%v len=%d", w3.HadTornTail(), len(w3.Records()))
	}
	_ = w3.Close()

	corruptInteriorPath := filepath.Join(dir, "corrupt_interior.wal.jsonl")
	interiorData := string(validBytes) + "{corrupt_interior}\n" + string(validBytes)
	if err := os.WriteFile(corruptInteriorPath, []byte(interiorData), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWAL(corruptInteriorPath); !errors.Is(err, ErrCorruptWAL) {
		t.Fatalf("expected interior corrupt JSON line to fail with ErrCorruptWAL, got %v", err)
	}

	emptyCIDDiskPath := filepath.Join(dir, "empty_cid.wal.jsonl")
	if err := os.WriteFile(emptyCIDDiskPath, []byte(`{"kind":"PRE_SUBMIT","state":"PendingNew"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWAL(emptyCIDDiskPath); !errors.Is(err, ErrEmptyClientOrderID) {
		t.Fatalf("expected disk order record without client_order_id to fail with ErrEmptyClientOrderID, got %v", err)
	}
}

func TestSubmitTimeoutUnknownHaltsRejectCrashAndResolveRetry(t *testing.T) {
	strat := "kr_tender_exchange_v1"
	rec, err := VerifyProvenReceiptBytes(validReceiptJSON(strat), strat)
	if err != nil {
		t.Fatal(err)
	}
	maxOrd, _ := fixed.NotionalFromInt(5_000_000)
	maxLoss, _ := fixed.NotionalFromInt(500_000)
	liveFlags := LiveSafetyFlags{
		Mode:            ModeLive,
		ConfirmLive:     true,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    strat,
		Receipt:         &rec,
	}
	initCash, _ := fixed.CashFromInt(20_000_000)
	local := ledger.New(initCash, ledger.AccountingFIFO)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.December, 21)

	port := &scriptedPort{
		mode: ModeLive,
		account: AccountState{
			Cash:             initCash,
			SettledT2Cash:    initCash,
			HasSettledT2Cash: true,
			Positions:        map[string]fixed.Qty{},
		},
	}
	walPath := filepath.Join(t.TempDir(), "live.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := NewGuardedExecutor(port, liveFlags, wal)
	if err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	fakeClockUs := dt.KSTMarketOpenMicros() + 1_000_000
	guard.SetClock(func() timeline.UtcMicros { return fakeClockUs })

	baseReq := OrderRequest{
		ClientOrderID: "cid-rej-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	}
	if _, err := guard.Dispatch(context.Background(), local, baseReq); !errors.Is(err, ErrNotReconciled) {
		_ = wal.Close()
		t.Fatalf("expected ModeLive Dispatch before Reconcile to return ErrNotReconciled, got %v", err)
	}
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatalf("Reconcile failed: %v", err)
	}

	port.submitFn = func(_ context.Context, req OrderRequest) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			State:         StateRejected,
			RejectReason:  "insufficient margin",
		}, fmt.Errorf("%w: insufficient margin", ErrOrderRejected)
	}
	rejRep, err := guard.Dispatch(context.Background(), local, baseReq)
	if !errors.Is(err, ErrOrderRejected) || rejRep.State != StateRejected {
		_ = wal.Close()
		t.Fatalf("expected ErrOrderRejected -> StateRejected, got rep=%+v err=%v", rejRep, err)
	}
	if guard.IsHalted() {
		_ = wal.Close()
		t.Fatal("definitive venue rejection must not halt executor")
	}
	if _, err := guard.Dispatch(context.Background(), local, baseReq); !errors.Is(err, ErrDuplicateOrder) {
		_ = wal.Close()
		t.Fatalf("expected duplicate ClientOrderID to fail, got %v", err)
	}

	port.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
		return OrderReport{}, context.DeadlineExceeded
	}
	toReq := baseReq
	toReq.ClientOrderID = "cid-timeout-0"
	toReq.IntentID = "intent-alpha"
	toRep, err := guard.Dispatch(context.Background(), local, toReq)
	if !errors.Is(err, context.DeadlineExceeded) || toRep.State != StateUnknown {
		_ = wal.Close()
		t.Fatalf("expected timeout -> StateUnknown, got rep=%+v err=%v", toRep, err)
	}
	if !guard.IsHalted() || !guard.IsAlerted() || guard.CurrentHaltEpoch() == 0 {
		_ = wal.Close()
		t.Fatalf("expected timeout to latch halted+alerted and bump epoch, got halted=%v alert=%v epoch=%d", guard.IsHalted(), guard.IsAlerted(), guard.CurrentHaltEpoch())
	}

	nextReq := baseReq
	nextReq.ClientOrderID = "cid-after-halt"
	nextReq.ApprovalEpoch = guard.CurrentHaltEpoch()
	if _, err := guard.Dispatch(context.Background(), local, nextReq); !errors.Is(err, ErrHalted) {
		_ = wal.Close()
		t.Fatalf("expected new order while halted to fail with ErrHalted, got %v", err)
	}
	local.Positions["005930"] = &ledger.Position{Symbol: "005930", Qty: qty10}
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-blocked-unknown",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		ReduceOnly:    true,
		ApprovalEpoch: guard.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		_ = wal.Close()
		t.Fatalf("expected ReduceOnly while Unknown order exists to return ErrReduceOnlyViolation, got %v", err)
	}
	delete(local.Positions, "005930")
	if err := guard.OperatorReset(dt); !errors.Is(err, ErrOperatorResetBlocked) {
		_ = wal.Close()
		t.Fatalf("expected OperatorReset to fail while Unknown order exists, got %v", err)
	}

	port.queryFn = func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{}, ErrOrderNotFound
	}
	qEarly, err := guard.ResolveUnknown(context.Background(), "cid-timeout-0", dt, false)
	if err != nil || qEarly.State != StateUnknown || !guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected non-authoritative NotFound to stay Unknown+halted, got rep=%+v err=%v", qEarly, err)
	}

	fakeClockUs += 31 * 1_000_000
	qAuth1, err := guard.ResolveUnknown(context.Background(), "cid-timeout-0", dt, true)
	if err != nil || qAuth1.State != StatePendingNew || !guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected authoritative NotFound attempt 0 -> PendingNew (unsent) while staying halted, got rep=%+v err=%v", qAuth1, err)
	}
	ord0, ok := guard.Order("cid-timeout-0")
	if !ok || ord0.Sent || ord0.Attempt != 1 {
		_ = wal.Close()
		t.Fatalf("expected unsent retry state with Attempt=1, got %+v", ord0)
	}

	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatalf("Reconcile after unsent QueryNotFound failed: %v", err)
	}
	if !guard.IsHalted() {
		_ = wal.Close()
		t.Fatal("Reconcile match MUST NEVER clear halted latch (HaltOnlyClearedByOperatorReset)")
	}
	if err := guard.OperatorReset(dt); err != nil {
		_ = wal.Close()
		t.Fatalf("OperatorReset failed: %v", err)
	}
	if guard.IsHalted() || guard.IsAlerted() {
		_ = wal.Close()
		t.Fatal("expected OperatorReset to clear halted and alert")
	}

	staleRetry := toReq
	staleRetry.ClientOrderID = "cid-timeout-1"
	staleRetry.ApprovalEpoch = 0
	if _, err := guard.Dispatch(context.Background(), local, staleRetry); !errors.Is(err, ErrStaleApprovalEpoch) {
		_ = wal.Close()
		t.Fatalf("expected stale pre-halt approval epoch to be rejected (F8), got %v", err)
	}

	freshRetry := staleRetry
	freshRetry.ApprovalEpoch = guard.CurrentHaltEpoch()
	toRep2, err := guard.Dispatch(context.Background(), local, freshRetry)
	if !errors.Is(err, context.DeadlineExceeded) || toRep2.State != StateUnknown {
		_ = wal.Close()
		t.Fatalf("expected second timeout -> StateUnknown, got rep=%+v err=%v", toRep2, err)
	}
	fakeClockUs += 31 * 1_000_000
	qAuth2, err := guard.ResolveUnknown(context.Background(), "cid-timeout-1", dt, true)
	if err != nil || qAuth2.State != StateRejected {
		_ = wal.Close()
		t.Fatalf("expected authoritative NotFound on exhausted attempt 1 -> StateRejected (F7), got rep=%+v err=%v", qAuth2, err)
	}
	_ = wal.Close()

	crashWALPath := filepath.Join(t.TempDir(), "crash_presubmit.wal.jsonl")
	cw1, err := OpenWAL(crashWALPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := cw1.Append(WALRecord{
		Kind:          "PRE_SUBMIT",
		ClientOrderID: "cid-crashed-inflight",
		Symbol:        "005930",
		Side:          ledger.SideBuy,
		OrderType:     OrderMarket,
		State:         StatePendingNew,
		Sent:          true,
		OrderQtyTicks: qty10.Ticks(),
		PriceTicks:    px50k.Ticks(),
	}); err != nil {
		_ = cw1.Close()
		t.Fatal(err)
	}
	_ = cw1.Close()

	cw2, err := OpenWAL(crashWALPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cw2.Close() }()
	crashedGuard, err := NewGuardedExecutor(&scriptedPort{mode: ModePaper}, LiveSafetyFlags{Mode: ModePaper}, cw2)
	if err != nil {
		t.Fatal(err)
	}
	crashedEntry, ok := crashedGuard.Order("cid-crashed-inflight")
	if !ok || crashedEntry.State != StateUnknown || !crashedGuard.IsHalted() || !crashedGuard.IsAlerted() {
		t.Fatalf("expected startup PRE_SUBMIT without REPORT to enter StateUnknown + halted + alerted, got entry=%+v halted=%v alert=%v", crashedEntry, crashedGuard.IsHalted(), crashedGuard.IsAlerted())
	}
}

func TestReconcileOpenOrdersT2CashReduceOnlyDailyLossAndCancelF5F9(t *testing.T) {
	maxOrd, _ := fixed.NotionalFromInt(2_000_000)
	maxLoss, _ := fixed.NotionalFromInt(500_000)
	flags := LiveSafetyFlags{
		Mode:            ModePaper,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
	}
	cash8m, _ := fixed.CashFromInt(8_000_000)
	pend2m, _ := fixed.CashFromInt(2_000_000)
	cash10m, _ := fixed.CashFromInt(10_000_000)
	qty20, _ := fixed.QtyFromInt(20)
	qty15, _ := fixed.QtyFromInt(15)
	qty10, _ := fixed.QtyFromInt(10)
	qty6, _ := fixed.QtyFromInt(6)
	px50k, _ := fixed.PriceFromInt(50_000)
	dt := timeline.MakeDate(2026, time.December, 21)
	dtNext := timeline.MakeDate(2026, time.December, 22)

	local := ledger.New(cash8m, ledger.AccountingFIFO)
	local.Pending = append(local.Pending, ledger.PendingSettlement{
		SettleDate: dtNext,
		Amount:     pend2m,
		Tag:        "005930",
	})
	local.Positions["005930"] = &ledger.Position{
		Symbol: "005930",
		Qty:    qty20,
	}

	port := &scriptedPort{
		mode: ModePaper,
		account: AccountState{
			Cash:             cash8m,
			SettledT2Cash:    cash10m,
			HasSettledT2Cash: true,
			Positions:        map[string]fixed.Qty{"005930": qty20},
		},
	}
	walPath := filepath.Join(t.TempDir(), "exec.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := NewGuardedExecutor(port, flags, wal)
	if err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	fakeClock2Us := dt.KSTMarketOpenMicros() + 1_000_000
	guard.SetClock(func() timeline.UtcMicros { return fakeClock2Us })

	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatalf("expected Cash + PendingCash == SettledT2Cash to reconcile cleanly, got %v", err)
	}

	port.account.OpenOrders = []OpenBrokerOrder{{
		BrokerOrgNo:   "01234",
		BrokerOrderID: "FOREIGN-999",
		Symbol:        "005930",
		Side:          ledger.SideBuy,
		OrderQty:      qty10,
		RemainingQty:  qty10,
	}}
	if err := guard.Reconcile(context.Background(), local, 0); !errors.Is(err, ErrReconcileMismatch) || !guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected foreign broker open order to fail Reconcile and latch halt, got err=%v halted=%v", err, guard.IsHalted())
	}
	if err := guard.OperatorReset(dt); !errors.Is(err, ErrOperatorResetBlocked) {
		_ = wal.Close()
		t.Fatalf("expected OperatorReset blocked while foreign open order / unreconciled, got %v", err)
	}

	roWhileForeign := OrderRequest{
		ClientOrderID: "ro-blocked-foreign",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
		Date:          dt,
		ReduceOnly:    true,
		ApprovalEpoch: guard.CurrentHaltEpoch(),
	}
	if _, err := guard.Dispatch(context.Background(), local, roWhileForeign); !errors.Is(err, ErrReduceOnlyViolation) {
		_ = wal.Close()
		t.Fatalf("expected ReduceOnly rejected when foreignOpen=true, got %v", err)
	}

	port.account.OpenOrders = nil
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatalf("clean Reconcile failed: %v", err)
	}
	if !guard.IsHalted() {
		_ = wal.Close()
		t.Fatal("Reconcile MUST NOT clear halted")
	}

	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "ro-nil-ledger",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
		ReduceOnly:    true,
		ApprovalEpoch: guard.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		_ = wal.Close()
		t.Fatalf("expected nil ledger ReduceOnly to fail, got %v", err)
	}
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-buy-forbidden",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
		ReduceOnly:    true,
		ApprovalEpoch: guard.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		_ = wal.Close()
		t.Fatalf("expected ReduceOnly buy to fail, got %v", err)
	}

	roSell15 := OrderRequest{
		ClientOrderID: "ro-sell-15",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty15,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
		ReduceOnly:    true,
		ApprovalEpoch: guard.CurrentHaltEpoch(),
	}
	repSell15, err := guard.Dispatch(context.Background(), local, roSell15)
	if err != nil || repSell15.State != StateAcked {
		_ = wal.Close()
		t.Fatalf("expected valid ReduceOnly sell of 15/20 shares to succeed while halted, got rep=%+v err=%v", repSell15, err)
	}

	roOversized := roSell15
	roOversized.ClientOrderID = "ro-sell-6-too-much"
	roOversized.Qty = qty6
	if _, err := guard.Dispatch(context.Background(), local, roOversized); !errors.Is(err, ErrReduceOnlyViolation) {
		_ = wal.Close()
		t.Fatalf("expected 15 working + 6 new > 20 settled shares to fail ErrReduceOnlyViolation, got %v", err)
	}

	if err := guard.Reconcile(context.Background(), local, 0); !errors.Is(err, ErrReconcileMismatch) {
		_ = wal.Close()
		t.Fatalf("expected working local order missing from remote.OpenOrders to fail Reconcile, got %v", err)
	}

	port.account.OpenOrders = []OpenBrokerOrder{{
		BrokerOrgNo:   "01234",
		BrokerOrderID: "ORD-ro-sell-15",
		Symbol:        "005930",
		Side:          ledger.SideSell,
		OrderQty:      qty15,
		FilledQty:     qty6,
		RemainingQty:  qty10,
	}}
	if err := guard.Reconcile(context.Background(), local, 0); !errors.Is(err, ErrReconcileMismatch) {
		_ = wal.Close()
		t.Fatalf("expected FilledQty mismatch on open order to fail Reconcile, got %v", err)
	}

	var zeroQty fixed.Qty
	port.account.OpenOrders = []OpenBrokerOrder{{
		BrokerOrgNo:   "01234",
		BrokerOrderID: "ORD-ro-sell-15",
		Symbol:        "005930",
		Side:          ledger.SideSell,
		OrderQty:      qty15,
		FilledQty:     zeroQty,
		RemainingQty:  qty15,
	}}
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		_ = wal.Close()
		t.Fatalf("expected matching working order to pass Reconcile, got %v", err)
	}
	if err := guard.OperatorReset(dt); err != nil {
		_ = wal.Close()
		t.Fatalf("OperatorReset failed: %v", err)
	}

	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "",
		Symbol:        "005930",
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
	}); !errors.Is(err, ErrEmptyClientOrderID) {
		_ = wal.Close()
		t.Fatalf("expected empty ClientOrderID to fail, got %v", err)
	}
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "mkt-zero-ref",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty6,
	}); !errors.Is(err, ErrMissingReferencePrice) {
		_ = wal.Close()
		t.Fatalf("expected OrderMarket without ExpectedPrice to fail with ErrMissingReferencePrice, got %v", err)
	}
	offGridPx, _ := fixed.PriceFromInt(50_010)
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "lmt-off-grid",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		Qty:           qty6,
		LimitPrice:    offGridPx,
		Date:          dt,
	}); !errors.Is(err, ErrInvalidOrder) {
		_ = wal.Close()
		t.Fatalf("expected off-grid KRX limit price 50,010 to fail with ErrInvalidOrder, got %v", err)
	}
	px100k, _ := fixed.PriceFromInt(100_000)
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "exact-cap",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty20,
		ExpectedPrice: px100k,
	}); err != nil {
		_ = wal.Close()
		t.Fatalf("expected exact 2,000,000 == cap order to succeed, got %v", err)
	}
	px150k, _ := fixed.PriceFromInt(150_000)
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "over-cap-exceed",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty20,
		ExpectedPrice: px150k,
	}); !errors.Is(err, ErrOrderNotionalCap) {
		_ = wal.Close()
		t.Fatalf("expected 3,000,000 > 2,000,000 cap to return ErrOrderNotionalCap, got %v", err)
	}

	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "intent-dup-1",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		IntentID:      "intent-working",
		Symbol:        "000660",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
	}); err != nil {
		_ = wal.Close()
		t.Fatalf("first intent order failed: %v", err)
	}
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "intent-dup-2",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		IntentID:      "intent-working",
		Symbol:        "000660",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
	}); !errors.Is(err, ErrIntentConflict) {
		_ = wal.Close()
		t.Fatalf("expected second live order for same IntentID to return ErrIntentConflict, got %v", err)
	}

	port.cancelFn = func(_ context.Context, _ CancelRequest) (OrderReport, error) {
		return OrderReport{}, fmt.Errorf("%w: already resting", ErrCancelDenied)
	}
	cRep, cErr := guard.CancelOrder(context.Background(), "intent-dup-1")
	if !errors.Is(cErr, ErrCancelDenied) || cRep.State != StateAcked || guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("expected CancelDenied after Ack to return to StateAcked without halt (F5), got rep=%+v err=%v halted=%v", cRep, cErr, guard.IsHalted())
	}
	port.cancelFn = nil
	cRep2, cErr2 := guard.CancelOrder(context.Background(), "intent-dup-1")
	if cErr2 != nil || cRep2.State != StateCanceled {
		_ = wal.Close()
		t.Fatalf("expected CancelConfirmed -> StateCanceled, got rep=%+v err=%v", cRep2, cErr2)
	}

	loss200k, _ := fixed.CashFromInt(200_000)
	loss350k, _ := fixed.CashFromInt(350_000)
	if err := guard.AddDailyLoss(dt, loss200k); err != nil || guard.IsHalted() {
		_ = wal.Close()
		t.Fatalf("AddDailyLoss 200k failed or halted early: err=%v halted=%v", err, guard.IsHalted())
	}
	_ = wal.Close()

	walReopen, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = walReopen.Close() }()
	guard2, err := NewGuardedExecutor(port, flags, walReopen)
	if err != nil {
		t.Fatal(err)
	}
	fakeClock3Us := dtNext.KSTMarketOpenMicros() + 1_000_000
	guard2.SetClock(func() timeline.UtcMicros { return fakeClock3Us })
	if guard2.DailyLoss(dt).Ticks() != loss200k.Ticks() {
		t.Fatalf("persisted daily loss=%d want %d", guard2.DailyLoss(dt).Ticks(), loss200k.Ticks())
	}
	if err := guard2.AddDailyLoss(dt, loss350k); err != nil {
		t.Fatal(err)
	}
	if !guard2.IsHalted() {
		t.Fatal("expected cumulative 200k + 350k >= 500k daily loss to latch halt")
	}
	if err := guard2.OperatorReset(dt); !errors.Is(err, ErrDailyLossKillSwitch) {
		t.Fatalf("expected same-day OperatorReset blocked by ErrDailyLossKillSwitch, got %v", err)
	}
	port.account.OpenOrders = []OpenBrokerOrder{
		{
			BrokerOrgNo:   "01234",
			BrokerOrderID: "ORD-ro-sell-15",
			Symbol:        "005930",
			Side:          ledger.SideSell,
			OrderQty:      qty15,
			RemainingQty:  qty15,
		},
		{
			BrokerOrgNo:   "01234",
			BrokerOrderID: "ORD-exact-cap",
			Symbol:        "005930",
			Side:          ledger.SideBuy,
			OrderQty:      qty20,
			RemainingQty:  qty20,
		},
	}
	if err := guard2.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("Reconcile before next-day OperatorReset failed: %v", err)
	}
	if err := guard2.OperatorReset(dtNext); err != nil || guard2.IsHalted() {
		t.Fatalf("expected next-day OperatorReset to clear halt, got err=%v halted=%v", err, guard2.IsHalted())
	}

	if _, err := guard2.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-flat-symbol",
		Symbol:        "035420",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
		ReduceOnly:    true,
		ApprovalEpoch: guard2.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		t.Fatalf("expected ReduceOnly on flat symbol to fail with ErrReduceOnlyViolation, got %v", err)
	}
	if _, err := guard2.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-blocked-by-working-buy",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
		ReduceOnly:    true,
		ApprovalEpoch: guard2.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		t.Fatalf("expected ReduceOnly when working buy order exists on symbol to fail with ErrReduceOnlyViolation, got %v", err)
	}

	for idx, qState := range []OrderState{StateFilled, StateCanceled, StateExpired} {
		cid := fmt.Sprintf("unknown-q-%d", idx)
		port.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
			return OrderReport{}, context.DeadlineExceeded
		}
		_, _ = guard2.Dispatch(context.Background(), local, OrderRequest{
			ClientOrderID: cid,
			Symbol:        "035420",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          OrderMarket,
			Qty:           qty6,
			ExpectedPrice: px50k,
			ApprovalEpoch: guard2.CurrentHaltEpoch(),
		})
		port.queryFn = func(_ context.Context, qcid, _, _ string, _ timeline.Date) (OrderReport, error) {
			fq := zeroQty
			if qState == StateFilled {
				fq = qty6
			}
			return OrderReport{
				ClientOrderID: qcid,
				BrokerOrgNo:   "01234",
				BrokerOrderID: "Q-" + qcid,
				State:         qState,
				FilledQty:     fq,
				AvgFillPrice:  px50k,
			}, nil
		}
		qRep, qErr := guard2.ResolveUnknown(context.Background(), cid, dtNext, true)
		if qErr != nil || qRep.State != qState || !guard2.IsHalted() {
			t.Fatalf("expected ResolveUnknown -> %s without clearing halt, got rep=%+v err=%v halted=%v", qState, qRep, qErr, guard2.IsHalted())
		}
		if err := guard2.Reconcile(context.Background(), local, 0); err != nil {
			t.Fatalf("Reconcile after %s failed: %v", qState, err)
		}
		if err := guard2.OperatorReset(dtNext); err != nil {
			t.Fatalf("OperatorReset after %s failed: %v", qState, err)
		}
	}

	port.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
		return OrderReport{}, context.DeadlineExceeded
	}
	_, _ = guard2.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "f9-unsent-0",
		Symbol:        "035420",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty6,
		ExpectedPrice: px50k,
		ApprovalEpoch: guard2.CurrentHaltEpoch(),
	})
	port.queryFn = func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{}, ErrOrderNotFound
	}
	fakeClock3Us += 31 * 1_000_000
	if _, err := guard2.ResolveUnknown(context.Background(), "f9-unsent-0", dtNext, true); err != nil {
		t.Fatal(err)
	}
	prevCancelCalls := port.cancelCalls
	f9Rep, f9Err := guard2.CancelOrder(context.Background(), "f9-unsent-0")
	if f9Err != nil || f9Rep.State != StateCanceled || port.cancelCalls != prevCancelCalls {
		t.Fatalf("expected F9 unsent PendingNew cancel locally with 0 broker RPCs, got rep=%+v err=%v rpcDelta=%d", f9Rep, f9Err, port.cancelCalls-prevCancelCalls)
	}
}

func TestStateReadersNeverBlockOnHungSubmitRPC(t *testing.T) {
	enteredSubmit := make(chan struct{})
	releaseSubmit := make(chan struct{})

	px10k, _ := fixed.PriceFromInt(10_000)
	qty5, _ := fixed.QtyFromInt(5)
	port := &scriptedPort{
		mode: ModePaper,
		submitFn: func(_ context.Context, req OrderRequest) (OrderReport, error) {
			close(enteredSubmit)
			<-releaseSubmit
			fee, _ := fixed.NotionalFromInt(50)
			return OrderReport{
				ClientOrderID: req.ClientOrderID,
				BrokerOrgNo:   "01",
				BrokerOrderID: "B-1",
				State:         StateFilled,
				FilledQty:     req.Qty,
				AvgFillPrice:  px10k,
				Fee:           fee,
			}, nil
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}

	dispatchDone := make(chan error, 1)
	go func() {
		_, dErr := guard.Dispatch(context.Background(), nil, OrderRequest{
			ClientOrderID: "hung-cid-1",
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          OrderMarket,
			Qty:           qty5,
			ExpectedPrice: px10k,
		})
		dispatchDone <- dErr
	}()

	<-enteredSubmit

	readersDone := make(chan struct{})
	go func() {
		_ = guard.IsHalted()
		_ = guard.IsAlerted()
		_ = guard.CurrentHaltEpoch()
		_ = guard.Residuals()
		if ord, ok := guard.Order("hung-cid-1"); !ok || ord.State != StatePendingNew || !ord.Sent {
			t.Errorf("expected in-flight order visible as PendingNew(Sent=true), got ok=%v ord=%+v", ok, ord)
		}
		close(readersDone)
	}()

	select {
	case <-readersDone:
	case <-time.After(500 * time.Millisecond):
		close(releaseSubmit)
		t.Fatal("read-only state methods blocked while SubmitOrder RPC was in flight")
	}

	close(releaseSubmit)
	if dErr := <-dispatchDone; dErr != nil {
		t.Fatalf("Dispatch failed: %v", dErr)
	}
	if len(guard.Residuals()) != 1 {
		t.Fatalf("expected 1 residual recorded on fill, got %d", len(guard.Residuals()))
	}
}

type unattributedScriptedPort struct {
	*scriptedPort
	unattributedFn func(ctx context.Context, q UnattributedOrderQuery) (OrderReport, error)
}

func (p *unattributedScriptedPort) QueryUnattributedOrder(ctx context.Context, q UnattributedOrderQuery) (OrderReport, error) {
	if p.unattributedFn != nil {
		return p.unattributedFn(ctx, q)
	}
	return OrderReport{}, ErrOrderNotFound
}

func TestAstra01SyncWorkingOrdersAsyncFillsCancelAndSessionExpiry(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	px51k, _ := fixed.PriceFromInt(51_000)
	qty10, _ := fixed.QtyFromInt(10)
	qty4, _ := fixed.QtyFromInt(4)
	dt1 := timeline.MakeDate(2026, time.May, 6)
	dt2 := timeline.MakeDate(2026, time.May, 7)
	nowUs := dt1.KSTMarketOpenMicros() + 10*1_000_000

	walPath := filepath.Join(t.TempDir(), "sync.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()

	port := &scriptedPort{mode: ModePaper}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return nowUs })

	for _, cid := range []string{"sync-fill-1", "sync-cncl-2", "sync-exp-3"} {
		_, err := guard.Dispatch(context.Background(), nil, OrderRequest{
			ClientOrderID: cid,
			IntentID:      "intent-" + cid,
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          OrderLimit,
			TIF:           TIFDay,
			Qty:           qty10,
			LimitPrice:    px50k,
			ExpectedPrice: px50k,
			Date:          dt1,
		})
		if err != nil {
			t.Fatalf("Dispatch %s: %v", cid, err)
		}
	}

	step := 0
	port.queryFn = func(_ context.Context, cid, _, _ string, qDate timeline.Date) (OrderReport, error) {
		if qDate != dt1 {
			t.Errorf("expected query date %s from SentAtMicros, got %s", dt1.ISO(), qDate.ISO())
		}
		switch cid {
		case "sync-fill-1":
			if step == 0 {
				return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: "ORD-" + cid, State: StatePartiallyFilled, FilledQty: qty4, AvgFillPrice: px50k}, nil
			}
			return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: "ORD-" + cid, State: StateFilled, FilledQty: qty10, AvgFillPrice: px51k}, nil
		case "sync-cncl-2":
			if step == 0 {
				return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: "ORD-" + cid, State: StateAcked}, nil
			}
			return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: "ORD-" + cid, State: StateCanceled, FilledQty: qty4, AvgFillPrice: px50k}, nil
		default:
			if step == 0 {
				return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: "ORD-" + cid, State: StateAcked}, nil
			}
			return OrderReport{}, ErrOrderNotFound
		}
	}

	d1, err := guard.SyncWorkingOrders(context.Background(), dt1)
	if err != nil {
		t.Fatalf("SyncWorkingOrders step 0: %v", err)
	}
	if len(d1) != 1 || d1[0].ClientOrderID != "sync-fill-1" || d1[0].DeltaQty != qty4 || d1[0].CumFilledQty != qty4 || d1[0].State != StatePartiallyFilled {
		t.Fatalf("unexpected step 0 deltas: %+v", d1)
	}

	step = 1
	d2, err := guard.SyncWorkingOrders(context.Background(), dt2)
	if err != nil {
		t.Fatalf("SyncWorkingOrders step 1: %v", err)
	}
	if len(d2) != 2 {
		t.Fatalf("expected 2 fill deltas on step 1, got %+v", d2)
	}
	if d2[0].ClientOrderID != "sync-cncl-2" || d2[0].DeltaQty != qty4 || d2[0].State != StateCanceled {
		t.Fatalf("unexpected sync-cncl-2 delta: %+v", d2[0])
	}
	qty6, _ := fixed.QtyFromInt(6)
	if d2[1].ClientOrderID != "sync-fill-1" || d2[1].DeltaQty != qty6 || d2[1].CumFilledQty != qty10 || d2[1].State != StateFilled {
		t.Fatalf("unexpected sync-fill-1 delta: %+v", d2[1])
	}
	expOrd, ok := guard.Order("sync-exp-3")
	if !ok || expOrd.State != StateExpired || guard.IsHalted() {
		t.Fatalf("expected prior-day TIFDay ErrOrderNotFound to expire without halt, got ord=%+v halted=%v", expOrd, guard.IsHalted())
	}
}

func TestAstra02CancelPartialFillWALAndRecordRaceFillM8(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	qty4, _ := fixed.QtyFromInt(4)
	qty6, _ := fixed.QtyFromInt(6)
	dt := timeline.MakeDate(2026, time.May, 6)

	walPath := filepath.Join(t.TempDir(), "cancel_m8.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()

	port := &scriptedPort{mode: ModePaper}
	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		if req.Date.IsZero() {
			t.Errorf("expected CancelRequest.Date populated, got zero")
		}
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			BrokerOrgNo:   req.BrokerOrgNo,
			BrokerOrderID: req.BrokerOrderID,
			State:         StateCanceled,
			FilledQty:     qty4,
			AvgFillPrice:  px50k,
		}, nil
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	_, err = guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "m8-att-0",
		IntentID:      "intent-m8",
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
	if err != nil {
		t.Fatal(err)
	}
	cRep, err := guard.CancelOrder(context.Background(), "m8-att-0")
	if err != nil || cRep.State != StateCanceled || cRep.FilledQty != qty4 {
		t.Fatalf("expected StateCanceled with FilledQty=4, got rep=%+v err=%v", cRep, err)
	}
	sawPostFill := false
	for _, r := range wal.Records() {
		if r.ClientOrderID == "m8-att-0" && r.Kind == "POST_FILL" && r.FillQtyTicks == qty4.Ticks() && r.PriceTicks == px50k.Ticks() {
			sawPostFill = true
		}
	}
	if !sawPostFill {
		t.Fatalf("expected POST_FILL WAL record before CANCEL_CONFIRMED, records=%+v", wal.Records())
	}

	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "m8-att-1-over",
		IntentID:      "intent-m8",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	}); !errors.Is(err, ErrIntentConflict) {
		t.Fatalf("expected 4+10 > 10 intent overfill rejected with ErrIntentConflict, got %v", err)
	}

	rfDelta, err := guard.RecordRaceFill("m8-att-0", qty6, px50k)
	if err != nil || rfDelta.DeltaQty.Ticks() != 2*fixed.Scale || rfDelta.CumFilledQty != qty6 || rfDelta.State != StateCanceled || guard.IsReconciled() {
		t.Fatalf("expected RecordRaceFill delta=2 cum=6 reconciled=false, got delta=%+v err=%v reconciled=%v", rfDelta, err, guard.IsReconciled())
	}
	qty5, _ := fixed.QtyFromInt(5)
	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "m8-att-1-after-race-over",
		IntentID:      "intent-m8",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty5,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	}); !errors.Is(err, ErrIntentConflict) {
		t.Fatalf("expected 6+5 > 10 after RecordRaceFill rejected with ErrIntentConflict, got %v", err)
	}

	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			BrokerOrgNo:   req.BrokerOrgNo,
			BrokerOrderID: req.BrokerOrderID,
			State:         StateFilled,
			FilledQty:     qty10,
			AvgFillPrice:  px50k,
		}, nil
	}
	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "m8-full-before-cancel",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	}); err != nil {
		t.Fatal(err)
	}
	fullCancelRep, err := guard.CancelOrder(context.Background(), "m8-full-before-cancel")
	if err != nil || fullCancelRep.State != StateFilled || fullCancelRep.FilledQty != qty10 {
		t.Fatalf("expected full fill before cancel -> StateFilled (10), got rep=%+v err=%v", fullCancelRep, err)
	}
}

func TestAstra11ReduceOnlyUnsentPendingNewAndMaxOrderCap(t *testing.T) {
	maxOrd, _ := fixed.NotionalFromInt(500_000)
	px50k, _ := fixed.PriceFromInt(50_000)
	px60k, _ := fixed.PriceFromInt(60_000)
	qty10, _ := fixed.QtyFromInt(10)
	cash1m, _ := fixed.CashFromInt(1_000_000)
	dt := timeline.MakeDate(2026, time.May, 6)
	nowUs := dt.KSTMarketOpenMicros() + 1_000_000

	local := ledger.New(cash1m, ledger.AccountingFIFO)
	local.Positions["005930"] = &ledger.Position{Symbol: "005930", Qty: qty10}

	port := &scriptedPort{
		mode: ModePaper,
		account: AccountState{
			Cash:             cash1m,
			SettledT2Cash:    cash1m,
			HasSettledT2Cash: true,
			Positions:        map[string]fixed.Qty{"005930": qty10},
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{
		Mode:        ModePaper,
		MaxOrderKRW: maxOrd,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return nowUs })

	port.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
		return OrderReport{}, context.DeadlineExceeded
	}
	_, _ = guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "unsent-buy-0",
		IntentID:      "buy-intent",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	nowUs += 31 * 1_000_000
	port.queryFn = func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{}, ErrOrderNotFound
	}
	qBuy, err := guard.ResolveUnknown(context.Background(), "unsent-buy-0", dt, true)
	if err != nil || qBuy.State != StatePendingNew {
		t.Fatalf("ResolveUnknown buy: rep=%+v err=%v", qBuy, err)
	}

	_, _ = guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-exit-0",
		IntentID:      "exit-intent",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px60k,
		Date:          dt,
		ReduceOnly:    true,
	})
	nowUs += 31 * 1_000_000
	qExit, err := guard.ResolveUnknown(context.Background(), "ro-exit-0", dt, true)
	if err != nil || qExit.State != StatePendingNew {
		t.Fatalf("expected ReduceOnly exit above MaxOrderKRW and with unsent buy to reach PendingNew retry, got rep=%+v err=%v", qExit, err)
	}

	port.submitFn = nil
	repFlatten, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-exit-1",
		IntentID:      "exit-intent",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px60k,
		Date:          dt,
		ReduceOnly:    true,
	})
	if err != nil || repFlatten.State != StateAcked {
		t.Fatalf("expected ReduceOnly flatten retry (notional 600k > 500k cap) to succeed, got rep=%+v err=%v", repFlatten, err)
	}
}

func TestAstra12ResolveUnknownUnattributedAndOperatorBind(t *testing.T) {
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.May, 6)

	base := &scriptedPort{mode: ModePaper}
	uPort := &unattributedScriptedPort{scriptedPort: base}
	guard, err := NewGuardedExecutor(uPort, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, err = guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "known-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if err != nil {
		t.Fatal(err)
	}

	base.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
		return OrderReport{}, context.DeadlineExceeded
	}
	_, _ = guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "unattr-1",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})

	uPort.unattributedFn = func(_ context.Context, q UnattributedOrderQuery) (OrderReport, error) {
		if !q.ExcludeBrokerOrderIDs["ORD-known-1"] {
			t.Errorf("expected ORD-known-1 in ExcludeBrokerOrderIDs, got %+v", q.ExcludeBrokerOrderIDs)
		}
		return OrderReport{}, fmt.Errorf("%w: 2 matches", ErrAmbiguousOrder)
	}
	if _, err := guard.ResolveUnknown(context.Background(), "unattr-1", dt, false); !errors.Is(err, ErrAmbiguousOrder) {
		t.Fatalf("expected ErrAmbiguousOrder, got %v", err)
	}
	if err := guard.BindUnknownBrokerOrder("unattr-1", "91252", "ORD-known-1"); err == nil {
		t.Fatal("expected binding already-bound BrokerOrderID to fail")
	}
	if err := guard.BindUnknownBrokerOrder("unattr-1", "91252", "ORD-manual-2"); err != nil {
		t.Fatalf("expected manual BindUnknownBrokerOrder to succeed, got %v", err)
	}
	base.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		if ordID != "ORD-manual-2" || orgNo != "91252" {
			t.Fatalf("expected bound (91252, ORD-manual-2), got (%s, %s)", orgNo, ordID)
		}
		return OrderReport{ClientOrderID: cid, BrokerOrgNo: orgNo, BrokerOrderID: ordID, State: StateFilled, FilledQty: qty10, AvgFillPrice: px50k}, nil
	}
	rep, err := guard.ResolveUnknown(context.Background(), "unattr-1", dt, false)
	if err != nil || rep.State != StateFilled || rep.BrokerOrderID != "ORD-manual-2" {
		t.Fatalf("expected resolved StateFilled via bound BrokerOrderID, got rep=%+v err=%v", rep, err)
	}
}

func TestAstra13ReconcileZeroAndNegativeSettledT2CashNoFallback(t *testing.T) {
	cash10m, _ := fixed.CashFromInt(10_000_000)
	cash0, _ := fixed.CashFromInt(0)
	cashNeg15k, _ := fixed.CashFromInt(-15_000)

	localZero := ledger.New(cash0, ledger.AccountingFIFO)
	port := &scriptedPort{
		mode: ModePaper,
		account: AccountState{
			Cash:             cash10m,
			SettledT2Cash:    cash0,
			HasSettledT2Cash: true,
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Reconcile(context.Background(), localZero, 0); err != nil {
		t.Fatalf("expected SettledT2Cash=0 (with D+0 Cash=10M) to match local.Cash=0 without fallback, got %v", err)
	}

	port.account.SettledT2Cash = cashNeg15k
	local10m := ledger.New(cash10m, ledger.AccountingFIFO)
	if err := guard.Reconcile(context.Background(), local10m, 0); !errors.Is(err, ErrReconcileMismatch) {
		t.Fatalf("expected SettledT2Cash=-15000 vs local=10M to fail mismatch, got %v", err)
	}
}

func TestAstra14OperatorResetRequiresFreshReconcileAndUniformPaperApprovalEpoch(t *testing.T) {
	dt := timeline.MakeDate(2026, time.May, 6)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	cash10m, _ := fixed.CashFromInt(10_000_000)

	walPath := filepath.Join(t.TempDir(), "torn_paper.wal.jsonl")
	if err := os.WriteFile(walPath, []byte(`{"kind":"HALT"`), 0o600); err != nil {
		t.Fatal(err)
	}
	tornWAL, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tornWAL.Close() }()

	local := ledger.New(cash10m, ledger.AccountingFIFO)
	port := &scriptedPort{
		mode: ModePaper,
		account: AccountState{
			Cash:             cash10m,
			SettledT2Cash:    cash10m,
			HasSettledT2Cash: true,
			Positions:        map[string]fixed.Qty{"005930": qty10},
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, tornWAL)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.OperatorReset(dt); !errors.Is(err, ErrNotReconciled) {
		t.Fatalf("expected startup-halted OperatorReset without Reconcile to fail with ErrNotReconciled, got %v", err)
	}

	port.account.Positions = nil
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatal(err)
	}
	if err := guard.OperatorReset(dt); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "paper-stale-ep0",
		ApprovalEpoch: 0,
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	}); !errors.Is(err, ErrStaleApprovalEpoch) {
		t.Fatalf("expected ModePaper ApprovalEpoch=0 at haltEpoch=%d to fail with ErrStaleApprovalEpoch, got %v", guard.CurrentHaltEpoch(), err)
	}

	port.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
		return OrderReport{}, context.DeadlineExceeded
	}
	_, _ = guard.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "paper-timeout-after-reset",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	port.queryFn = func(_ context.Context, cid, _, _ string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: "ORD-1", State: StateFilled, FilledQty: qty10, AvgFillPrice: px50k}, nil
	}
	if _, err := guard.ResolveUnknown(context.Background(), "paper-timeout-after-reset", dt, false); err != nil {
		t.Fatal(err)
	}
	port.account.Positions = map[string]fixed.Qty{"005930": qty10}
	if err := guard.OperatorReset(dt); !errors.Is(err, ErrNotReconciled) {
		t.Fatalf("expected post-ResolveUnknown OperatorReset without fresh Reconcile to fail with ErrNotReconciled, got %v", err)
	}
}

func TestAstra15ResolveUnknownEnforcesSentAtMicrosAuthorityBound(t *testing.T) {
	dt := timeline.MakeDate(2026, time.May, 6)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	nowUs := dt.KSTMarketOpenMicros() + 1_000_000

	port := &scriptedPort{
		mode: ModePaper,
		submitFn: func(_ context.Context, _ OrderRequest) (OrderReport, error) {
			return OrderReport{}, context.DeadlineExceeded
		},
		queryFn: func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
			return OrderReport{}, ErrOrderNotFound
		},
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return nowUs })

	_, _ = guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "bound-cid-0",
		IntentID:      "bound-intent",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})

	rep0, err := guard.ResolveUnknown(context.Background(), "bound-cid-0", dt, true)
	if err != nil || rep0.State != StateUnknown {
		t.Fatalf("expected 0us ResolveUnknown(..., true) to stay StateUnknown, got rep=%+v err=%v", rep0, err)
	}

	nowUs += timeline.UtcMicros(DefaultNotFoundAuthorityBound.Microseconds())
	repExact, err := guard.ResolveUnknown(context.Background(), "bound-cid-0", dt, true)
	if err != nil || repExact.State != StateUnknown {
		t.Fatalf("expected exact 30s boundary to stay StateUnknown, got rep=%+v err=%v", repExact, err)
	}

	nowUs++
	repAfter, err := guard.ResolveUnknown(context.Background(), "bound-cid-0", dt, true)
	if err != nil || repAfter.State != StatePendingNew {
		t.Fatalf("expected >30s ResolveUnknown(..., true) to transition to StatePendingNew, got rep=%+v err=%v", repAfter, err)
	}
}

func TestAstra29ReplayWALQueryNotFoundFieldResetAndStrictReceiptHoldoutDupKeys(t *testing.T) {
	strat := "kr_tender_exchange_v1"
	forgedDup := []byte(fmt.Sprintf(`{
		"status": "REFUTED",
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
		"holdout": {"evaluated": true, "net_excess_ticks": 100},
		"STATUS": "PROVEN_VALID"
	}`, strat, strings.Repeat("a", 64)))
	if _, err := VerifyProvenReceiptBytes(forgedDup, strat); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected case-folded duplicate key STATUS to fail with ErrInvalidReceipt, got %v", err)
	}

	failedHoldout := []byte(fmt.Sprintf(`{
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
		"holdout": {"evaluated": false, "net_excess_ticks": -500}
	}`, strat, strings.Repeat("a", 64)))
	if _, err := VerifyProvenReceiptBytes(failedHoldout, strat); !errors.Is(err, ErrInvalidReceipt) {
		t.Fatalf("expected unevaluated/negative holdout receipt to fail with ErrInvalidReceipt, got %v", err)
	}

	dt := timeline.MakeDate(2026, time.May, 6)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	nowUs := dt.KSTMarketOpenMicros() + 1_000_000
	walPath := filepath.Join(t.TempDir(), "replay_reset.wal.jsonl")
	w1, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	port := &scriptedPort{mode: ModePaper}
	g1, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, w1)
	if err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}
	g1.SetClock(func() timeline.UtcMicros { return nowUs })
	port.submitFn = func(_ context.Context, _ OrderRequest) (OrderReport, error) {
		return OrderReport{}, context.DeadlineExceeded
	}
	_, err = g1.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "reset-cid-0",
		IntentID:      "reset-intent",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty10,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		_ = w1.Close()
		t.Fatalf("expected submit timeout, got %v", err)
	}
	nowUs += 31 * 1_000_000
	port.queryFn = func(_ context.Context, _, _, _ string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{}, ErrOrderNotFound
	}
	if _, err := g1.ResolveUnknown(context.Background(), "reset-cid-0", dt, true); err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}
	before, _ := g1.Order("reset-cid-0")
	_ = w1.Close()

	w2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w2.Close() }()
	g2, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, w2)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := g2.Order("reset-cid-0")
	if before != after {
		t.Fatalf("replayWALStartup mismatch after QueryNotFound:\nbefore=%+v\nafter =%+v", before, after)
	}
}

func TestAstraR201MultiSliceMarginalDeltaAndWALReplay(t *testing.T) {
	dt := timeline.MakeDate(2026, time.May, 6)
	px10k, _ := fixed.PriceFromInt(10_000)
	px16k, _ := fixed.PriceFromInt(16_000)
	px20k, _ := fixed.PriceFromInt(20_000)
	qty4, _ := fixed.QtyFromInt(4)
	qty6, _ := fixed.QtyFromInt(6)
	qty10, _ := fixed.QtyFromInt(10)
	nowUs := dt.KSTMarketOpenMicros() + 5*1_000_000

	walPath := filepath.Join(t.TempDir(), "r201.wal.jsonl")
	w1, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	port := &scriptedPort{mode: ModePaper}
	g1, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, w1)
	if err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}
	g1.SetClock(func() timeline.UtcMicros { return nowUs })

	if _, err := g1.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "slice-ord-1",
		IntentID:      "slice-intent-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty10,
		ExpectedPrice: px10k,
		Date:          dt,
	}); err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}

	poll := 1
	port.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		if poll == 1 {
			return OrderReport{
				ClientOrderID: cid,
				BrokerOrgNo:   orgNo,
				BrokerOrderID: ordID,
				State:         StatePartiallyFilled,
				FilledQty:     qty4,
				AvgFillPrice:  px10k,
			}, nil
		}
		return OrderReport{
			ClientOrderID: cid,
			BrokerOrgNo:   orgNo,
			BrokerOrderID: ordID,
			State:         StateFilled,
			FilledQty:     qty10,
			AvgFillPrice:  px16k,
		}, nil
	}

	d1, err := g1.SyncWorkingOrders(context.Background(), dt)
	if err != nil {
		_ = w1.Close()
		t.Fatal(err)
	}
	if len(d1) != 1 || d1[0].DeltaQty != qty4 || d1[0].FillPrice != px10k || d1[0].DeltaNotional.Ticks() != 40_000*fixed.Scale {
		_ = w1.Close()
		t.Fatalf("poll 1 expected 4 @ 10,000 (40,000 KRW), got %+v", d1)
	}
	_ = w1.Close()

	w2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w2.Close() }()
	g2, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, w2)
	if err != nil {
		t.Fatal(err)
	}
	g2.SetClock(func() timeline.UtcMicros { return nowUs + 1_000_000 })

	replayed, ok := g2.Order("slice-ord-1")
	if !ok || replayed.FilledNotional.Ticks() != 40_000*fixed.Scale || replayed.AvgFillPrice != px10k {
		t.Fatalf("expected WAL replay to restore FilledNotional=40,000 AvgFillPrice=10,000, got %+v ok=%v", replayed, ok)
	}

	poll = 2
	d2, err := g2.SyncWorkingOrders(context.Background(), dt)
	if err != nil {
		t.Fatal(err)
	}
	if len(d2) != 1 || d2[0].DeltaQty != qty6 || d2[0].FillPrice != px20k || d2[0].DeltaNotional.Ticks() != 120_000*fixed.Scale {
		t.Fatalf("ASTRA-R2-01: poll 2 after WAL replay expected marginal 6 @ 20,000 (120,000 KRW), got %+v", d2)
	}
	after2, _ := g2.Order("slice-ord-1")
	if after2.FilledNotional.Ticks() != 160_000*fixed.Scale || after2.AvgFillPrice != px16k {
		t.Fatalf("expected cumulative FilledNotional=160,000 AvgFillPrice=16,000, got %+v", after2)
	}

	qty1, _ := fixed.QtyFromInt(1)
	qty2, _ := fixed.QtyFromInt(2)
	qty3, _ := fixed.QtyFromInt(3)
	px10003, _ := fixed.PriceFromInt(10_003)
	px10005, _ := fixed.PriceFromInt(10_005)
	notional10k, _ := fixed.NotionalFromInt(10_000)
	notional30010, _ := fixed.NotionalFromInt(30_010)
	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		return OrderReport{
			ClientOrderID:   req.ClientOrderID,
			BrokerOrgNo:     req.BrokerOrgNo,
			BrokerOrderID:   req.BrokerOrderID,
			State:           StateCanceled,
			FilledQty:       qty1,
			AvgFillPrice:    px10k,
			CumFillNotional: notional10k,
		}, nil
	}
	if _, err := g2.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "r201-cid-prime",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty3,
		LimitPrice:    px20k,
		ExpectedPrice: px20k,
		Date:          dt,
		ApprovalEpoch: g2.CurrentHaltEpoch(),
	}); err != nil {
		t.Fatal(err)
	}
	cRep, err := g2.CancelOrder(context.Background(), "r201-cid-prime")
	if err != nil || cRep.CumFillNotional != notional10k {
		t.Fatalf("CancelOrder partial fill failed: rep=%+v err=%v", cRep, err)
	}
	raceDelta, err := g2.RecordRaceFillWithNotional("r201-cid-prime", qty3, px10003, notional30010)
	if err != nil || raceDelta.DeltaQty != qty2 || raceDelta.FillPrice != px10005 || raceDelta.DeltaNotional.Ticks() != 20_010*fixed.Scale {
		t.Fatalf("expected prime CumFillNotional=30,010 race delta 2 @ 10,005 (20,010 KRW), got %+v err=%v", raceDelta, err)
	}

	if _, err := g2.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "r201-cid-bad-notional",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px20k,
		ExpectedPrice: px20k,
		Date:          dt,
		ApprovalEpoch: g2.CurrentHaltEpoch(),
	}); err != nil {
		t.Fatal(err)
	}
	badStep := 1
	port.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		if badStep == 1 {
			n40k, _ := fixed.NotionalFromInt(40_000)
			return OrderReport{
				ClientOrderID:   cid,
				BrokerOrgNo:     orgNo,
				BrokerOrderID:   ordID,
				State:           StatePartiallyFilled,
				FilledQty:       qty4,
				AvgFillPrice:    px10k,
				CumFillNotional: n40k,
			}, nil
		}
		n35k, _ := fixed.NotionalFromInt(35_000)
		return OrderReport{
			ClientOrderID:   cid,
			BrokerOrgNo:     orgNo,
			BrokerOrderID:   ordID,
			State:           StatePartiallyFilled,
			FilledQty:       qty6,
			AvgFillPrice:    px10k,
			CumFillNotional: n35k,
		}, nil
	}
	if _, err := g2.SyncWorkingOrders(context.Background(), dt); err != nil {
		t.Fatal(err)
	}
	badStep = 2
	if _, err := g2.SyncWorkingOrders(context.Background(), dt); !errors.Is(err, ErrPayloadInvalid) || !g2.IsHalted() {
		t.Fatalf("expected decreasing venue CumFillNotional to fail closed with ErrPayloadInvalid + HALT, got err=%v halted=%v", err, g2.IsHalted())
	}
}

func TestCancelOrderWorkingReportStaysPendingCancel(t *testing.T) {
	qty10, _ := fixed.QtyFromInt(10)
	qty3, _ := fixed.QtyFromInt(3)
	px10k, _ := fixed.PriceFromInt(10_000)
	dt := timeline.MakeDate(2026, time.May, 6)
	nowUs := dt.KSTMarketOpenMicros() + 1_000_000

	wal, err := OpenWAL(filepath.Join(t.TempDir(), "cancel-working.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()

	port := &scriptedPort{mode: ModePaper}
	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			BrokerOrgNo:   req.BrokerOrgNo,
			BrokerOrderID: req.BrokerOrderID,
			State:         StatePartiallyFilled,
			FilledQty:     qty3,
			AvgFillPrice:  px10k,
		}, nil
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return nowUs })

	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "wk-cid-1",
		IntentID:      "wk-intent-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px10k,
		ExpectedPrice: px10k,
		Date:          dt,
	}); err != nil {
		t.Fatal(err)
	}
	cRep, err := guard.CancelOrder(context.Background(), "wk-cid-1")
	if err != nil {
		t.Fatalf("unexpected error on working cancel response: %v", err)
	}
	if cRep.State != StatePendingCancel || cRep.FilledQty != qty3 {
		t.Fatalf("expected StatePendingCancel with FilledQty=3, got %+v", cRep)
	}
	for _, r := range wal.Records() {
		if r.ClientOrderID == "wk-cid-1" && r.Kind == "CANCEL_CONFIRMED" {
			t.Fatalf("must not persist CANCEL_CONFIRMED while order still working: %+v", r)
		}
	}
	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "wk-cid-dup",
		IntentID:      "wk-intent-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px10k,
		ExpectedPrice: px10k,
		Date:          dt,
	}); !errors.Is(err, ErrIntentConflict) {
		t.Fatalf("expected active symbol guard to remain engaged while StatePendingCancel, got %v", err)
	}

	port.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: cid,
			BrokerOrgNo:   orgNo,
			BrokerOrderID: ordID,
			State:         StateCanceled,
			FilledQty:     qty3,
			AvgFillPrice:  px10k,
		}, nil
	}
	synced, err := guard.SyncWorkingOrders(context.Background(), dt)
	if err != nil {
		t.Fatalf("SyncWorkingOrders failed: %v", err)
	}
	if len(synced) != 0 {
		t.Fatalf("expected 0 new fill deltas after prior partial fill, got %+v", synced)
	}
	sawConfirmed := false
	for _, r := range wal.Records() {
		if r.ClientOrderID == "wk-cid-1" && r.Kind == "CANCEL_CONFIRMED" && r.State == StateCanceled {
			sawConfirmed = true
		}
	}
	if !sawConfirmed {
		t.Fatalf("expected CANCEL_CONFIRMED WAL record after SyncWorkingOrders, records=%+v", wal.Records())
	}

	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			BrokerOrgNo:   req.BrokerOrgNo,
			BrokerOrderID: req.BrokerOrderID,
			State:         StateExpired,
		}, nil
	}
	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "wk-cid-exp",
		Symbol:        "000660",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px10k,
		ExpectedPrice: px10k,
		Date:          dt,
	}); err != nil {
		t.Fatal(err)
	}
	expRep, err := guard.CancelOrder(context.Background(), "wk-cid-exp")
	if err != nil || expRep.State != StateExpired {
		t.Fatalf("expected StateExpired, got rep=%+v err=%v", expRep, err)
	}

	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: req.ClientOrderID,
			BrokerOrgNo:   req.BrokerOrgNo,
			BrokerOrderID: req.BrokerOrderID,
			State:         StateUnknown,
		}, nil
	}
	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "wk-cid-unk",
		Symbol:        "035420",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px10k,
		ExpectedPrice: px10k,
		Date:          dt,
	}); err != nil {
		t.Fatal(err)
	}
	unkRep, err := guard.CancelOrder(context.Background(), "wk-cid-unk")
	if !errors.Is(err, ErrPayloadInvalid) || unkRep.State != StateUnknown || !guard.IsHalted() {
		t.Fatalf("expected StateUnknown + ErrPayloadInvalid + HALT, got rep=%+v err=%v halted=%v", unkRep, err, guard.IsHalted())
	}
}

func TestComputeFillDeltaRejectsZeroPriceZeroNotional(t *testing.T) {
	qty10, _ := fixed.QtyFromInt(10)
	qty3, _ := fixed.QtyFromInt(3)
	px10k, _ := fixed.PriceFromInt(10_000)
	dt := timeline.MakeDate(2026, time.May, 6)
	nowUs := dt.KSTMarketOpenMicros() + 1_000_000

	entry := &OrderEntry{
		ClientOrderID: "zf-1",
		OrderQty:      qty10,
		State:         StateAcked,
	}
	if _, err := computeFillDelta(entry, qty3, fixed.Price{}, fixed.Notional{}); !errors.Is(err, ErrPayloadInvalid) {
		t.Fatalf("expected ErrPayloadInvalid for zero-price/zero-notional first fill slice, got %v", err)
	}

	port := &scriptedPort{mode: ModePaper}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return nowUs })
	if _, err := guard.Dispatch(context.Background(), nil, OrderRequest{
		ClientOrderID: "zf-cid-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty10,
		LimitPrice:    px10k,
		ExpectedPrice: px10k,
		Date:          dt,
	}); err != nil {
		t.Fatal(err)
	}
	port.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{
			ClientOrderID: cid,
			BrokerOrgNo:   orgNo,
			BrokerOrderID: ordID,
			State:         StatePartiallyFilled,
			FilledQty:     qty3,
		}, nil
	}
	if _, err := guard.SyncWorkingOrders(context.Background(), dt); !errors.Is(err, ErrPayloadInvalid) || !guard.IsHalted() {
		t.Fatalf("expected zero-price/zero-notional fill slice to fail closed with ErrPayloadInvalid + HALT, got err=%v halted=%v", err, guard.IsHalted())
	}
}

func TestStopAndAuctionOrderValidationAndWALReplay(t *testing.T) {
	dir := t.TempDir()
	walPath := filepath.Join(dir, "stop.wal")
	dt := timeline.MakeDate(2026, time.May, 4)
	p50k, _ := fixed.PriceFromInt(50_000)
	p50100, _ := fixed.PriceFromInt(50_100)
	pBad, _ := fixed.PriceFromInt(50_050)
	q10, _ := fixed.QtyFromInt(10)
	initCash, _ := fixed.CashFromInt(10_000_000)
	led := ledger.New(initCash, ledger.AccountingFIFO)
	port := &scriptedPort{
		mode:    ModePaper,
		account: AccountState{Cash: initCash, SettledT2Cash: initCash, HasSettledT2Cash: true, Positions: map[string]fixed.Qty{}},
	}
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guard.Dispatch(context.Background(), led, OrderRequest{
		ClientOrderID: "bad-auc", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy,
		Type: OrderLimit, TIF: TIFMOC, Qty: q10, LimitPrice: p50k, ExpectedPrice: p50k, Date: dt,
	}); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected limit+MOC rejected, got %v", err)
	}
	if _, err := guard.Dispatch(context.Background(), led, OrderRequest{
		ClientOrderID: "bad-stop-tick", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy,
		Type: OrderStop, TIF: TIFDay, Qty: q10, StopPrice: pBad, ExpectedPrice: p50k, Date: dt,
	}); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected off-grid stop price rejected, got %v", err)
	}
	if _, err := guard.Dispatch(context.Background(), led, OrderRequest{
		ClientOrderID: "ok-stop-lim", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy,
		Type: OrderStopLimit, TIF: TIFDay, Qty: q10, StopPrice: p50k, LimitPrice: p50100, ExpectedPrice: p50k, Date: dt,
	}); err != nil {
		t.Fatalf("valid stop-limit dispatch failed: %v", err)
	}
	_ = wal.Close()

	wal2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal2.Close() }()
	guard2, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal2)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := guard2.Order("ok-stop-lim")
	if !ok || entry.Type != OrderStopLimit || entry.StopPrice != p50k || entry.LimitPrice != p50100 {
		t.Fatalf("WAL replay lost stop-limit fields: ok=%v entry=%+v", ok, entry)
	}
}
