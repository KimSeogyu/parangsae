package kis

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func (v *w2Venue) cancelPostCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.cancelPosts
}

func TestW2CancelThatNeverLeftIsRetriedInsteadOfHalting(t *testing.T) {
	cases := []struct {
		name         string
		tokenReplies []string
		cancelCtx    bool
	}{
		{"token_http_500", []string{"http_500"}, false},
		{"token_issuance_limit", []string{"EGW00133"}, false},
		{"token_app_key_refused", []string{"EGW00103"}, false},
		{"context_already_cancelled", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := newW2Venue(t)
			c := v.client(t)
			walPath := filepath.Join(t.TempDir(), "orders.wal.jsonl")
			g, wal := w2AckedOrder(t, c, walPath)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelCtx {
				cancel()
			}
			v.expireToken(c, tc.tokenReplies...)

			rep, err := g.CancelOrder(ctx, w2OrderID)
			e, _ := g.Order(w2OrderID)
			if !errors.Is(err, execution.ErrOrderNotSent) || v.cancelPostCount() != 0 {
				t.Fatalf("expected a cancel that never left: err=%v posts=%d", err, v.cancelPostCount())
			}
			if g.IsHalted() || rep.State != execution.StatePendingCancel || e.State != execution.StatePendingCancel {
				t.Fatalf("an unsent cancel must stay PendingCancel without halt: report=%s state=%s halted=%v wal=%v", rep.State, e.State, g.IsHalted(), wp8aKinds(wal))
			}
			if _, err := g.SyncWorkingOrders(context.Background(), wp8aToday()); err != nil {
				t.Fatalf("the order must stay pollable: %v", err)
			}

			if err := wal.Close(); err != nil {
				t.Fatal(err)
			}
			restarted, restartedWAL := w2OpenGuard(t, c, walPath)
			if e, _ := restarted.Order(w2OrderID); restarted.IsHalted() || e.State != execution.StatePendingCancel {
				t.Fatalf("a restart must keep the unsent cancel retryable: state=%s halted=%v", e.State, restarted.IsHalted())
			}
			rep, err = restarted.CancelOrder(context.Background(), w2OrderID)
			if err != nil || rep.State != execution.StateCanceled || v.cancelPostCount() != 1 {
				t.Fatalf("the retry must reach the broker once: state=%s posts=%d err=%v", rep.State, v.cancelPostCount(), err)
			}

			if err := restartedWAL.Close(); err != nil {
				t.Fatal(err)
			}
			final, _ := w2OpenGuard(t, c, walPath)
			if e, _ := final.Order(w2OrderID); final.IsHalted() || e.State != execution.StateCanceled {
				t.Fatalf("a WAL with a repeated cancel request must replay to Canceled: state=%s halted=%v", e.State, final.IsHalted())
			}
		})
	}
}

func TestW2CancelWithLostReplyStaysUnknownAndHalts(t *testing.T) {
	v := newW2Venue(t)
	c := v.client(t)
	g, wal := w2AckedOrder(t, c, filepath.Join(t.TempDir(), "orders.wal.jsonl"))
	v.mu.Lock()
	v.cancelLost = true
	v.mu.Unlock()
	rep, err := g.CancelOrder(context.Background(), w2OrderID)
	if err == nil || errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("a cancel whose reply was lost must not be reported as unsent: %v", err)
	}
	if v.cancelPostCount() != 1 || rep.State != execution.StateUnknown || !g.IsHalted() {
		t.Fatalf("a cancel that may have reached the broker must stay Unknown+HALT: posts=%d state=%s halted=%v wal=%v", v.cancelPostCount(), rep.State, g.IsHalted(), wp8aKinds(wal))
	}
}
