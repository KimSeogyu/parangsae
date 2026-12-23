package kis

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func TestW2TokenIssuanceLimitCountsAsBoundedStatusMiss(t *testing.T) {
	cases := []struct {
		name         string
		tokenReplies []string
		wantHalted   []bool
	}{
		{"limit_then_ok", []string{"EGW00133"}, []bool{false, false}},
		{"lost_reply_then_limit_then_ok", []string{"lost", "EGW00133"}, []bool{false, false, false}},
		{"third_miss_still_halts", []string{"lost", "EGW00133", "EGW00133"}, []bool{false, false, true}},
		{"other_token_refusal_halts_at_once", []string{"EGW00103"}, []bool{true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := newW2Venue(t)
			c := v.client(t)
			g, wal := w2AckedOrder(t, c, filepath.Join(t.TempDir(), "orders.wal.jsonl"))
			v.expireToken(c, tc.tokenReplies...)
			for i, wantHalted := range tc.wantHalted {
				_, err := g.SyncWorkingOrders(context.Background(), wp8aToday())
				wantState := execution.StateAcked
				if wantHalted {
					wantState = execution.StateUnknown
				}
				e, _ := g.Order(w2OrderID)
				if g.IsHalted() != wantHalted || e.State != wantState {
					t.Fatalf("sync %d: halted=%v state=%s want halted=%v state=%s err=%v wal=%v", i+1, g.IsHalted(), e.State, wantHalted, wantState, err, wp8aKinds(wal))
				}
				if tokenRefused := i < len(tc.tokenReplies); tokenRefused != (err != nil) {
					t.Fatalf("sync %d: token refused=%v but err=%v", i+1, tokenRefused, err)
				}
				if err != nil && !wantHalted && !errors.Is(err, execution.ErrStatusUnavailable) {
					t.Fatalf("sync %d: a bounded miss must be ErrStatusUnavailable, got %v", i+1, err)
				}
			}
		})
	}
}
