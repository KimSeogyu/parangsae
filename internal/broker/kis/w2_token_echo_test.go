package kis

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

func w2RequireScrubbedEcho(t *testing.T, where, msg string) {
	t.Helper()
	if strings.Contains(msg, "w2-token-") {
		t.Errorf("%s leaked the bearer token: %s", where, msg)
	}
	if !strings.Contains(msg, "Bearer [REDACTED]") {
		t.Errorf("%s must carry the broker message with the token redacted: %s", where, msg)
	}
}

func TestW2RepeatedExpiredTokenReplyNeverLeaksTheEchoedToken(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			v := newW2Venue(t)
			v.echoStatus = status
			c := v.client(t)
			ctx := context.Background()
			calls := map[string]func() error{
				"price":       func() error { _, err := c.FetchCurrentPrice(ctx, "005930"); return err },
				"symbol_meta": func() error { _, err := c.FetchSymbolMeta(ctx, "005930"); return err },
				"balance":     func() error { _, err := c.FetchAccountState(ctx); return err },
				"chart": func() error {
					_, err := c.FetchDailyDualOHLCV(ctx, DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: wp8aToday().AddDays(-7), ToDate: wp8aToday()})
					return err
				},
				"daily_ccld": func() error {
					_, err := c.QueryOrder(ctx, execution.QueryOrderRequest{ClientOrderID: w2OrderID, BrokerOrgNo: "91252", BrokerOrderID: "0000000001", Date: wp8aToday()})
					return err
				},
			}
			for name, call := range calls {
				err := call()
				if err == nil {
					t.Errorf("%s: expected an expired-token error", name)
					continue
				}
				w2RequireScrubbedEcho(t, name, err.Error())
			}
		})
	}
}

func TestW2EchoedTokenNeverReachesTheWAL(t *testing.T) {
	v := newW2Venue(t)
	c := v.client(t)
	g, wal := w2AckedOrder(t, c, filepath.Join(t.TempDir(), "orders.wal.jsonl"))
	v.mu.Lock()
	v.echoStatus = http.StatusUnauthorized
	v.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := g.SyncWorkingOrders(ctx, wp8aToday())
	if err == nil {
		t.Fatal("expected an expired-token error")
	}
	w2RequireScrubbedEcho(t, "sync error", err.Error())
	recs := wal.Records()
	timeouts := 0
	for _, rec := range recs {
		if rec.Kind == "TIMEOUT" {
			timeouts++
			w2RequireScrubbedEcho(t, "WAL TIMEOUT reason", rec.Reason)
		}
	}
	if timeouts != 1 {
		t.Fatalf("expected one TIMEOUT record, got %v", wp8aKinds(wal))
	}
}
