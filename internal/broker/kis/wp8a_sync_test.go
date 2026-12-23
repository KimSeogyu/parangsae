package kis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8aCcldBroker struct {
	srv    *httptest.Server
	mu     sync.Mutex
	posts  int
	byOdno map[string]string
}

func newWP8aCcldBroker(t *testing.T) *wp8aCcldBroker {
	t.Helper()
	b := &wp8aCcldBroker{byOdno: make(map[string]string)}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"wp8a-sync-token","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			_, _ = io.ReadAll(r.Body)
			b.mu.Lock()
			b.posts++
			n := b.posts
			b.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "msg1": "OK", "output": map[string]string{"KRX_FWDG_ORD_ORGNO": "91252", "ODNO": fmt.Sprintf("%010d", n)}})
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			odno := r.URL.Query().Get("ODNO")
			b.mu.Lock()
			mode := b.byOdno[odno]
			b.mu.Unlock()
			wp8aServeCcld(w, r, mode, odno)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func wp8aServeCcld(w http.ResponseWriter, r *http.Request, mode, odno string) {
	switch mode {
	case "malformed_200":
		_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"odno":`))
	case "rt_cd_1_90070000":
		_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"90070000","msg1":"account and user information differ"}`))
	case "pagination_stall":
		w.Header().Set("tr_cont", "M")
		_, _ = w.Write([]byte(`{"rt_cd":"0","ctx_area_fk100":"","ctx_area_nk100":"","output1":[]}`))
	case "http_500":
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00500","msg1":"internal"}`))
	case "rate_limited_200":
		_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"too many requests"}`))
	case "connection_reset":
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			_ = conn.Close()
		}
	case "slow":
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	case "filled":
		_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_gno_brno":"91252","odno":"` + odno + `","pdno":"000660","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","tot_ccld_amt":"350000","rmn_qty":"0","cncl_yn":"N","avg_prvs":"35000"}]}`))
	default:
		_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
	}
}

func (b *wp8aCcldBroker) set(odno, mode string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.byOdno[odno] = mode
}

func wp8aCcldGuard(t *testing.T, b *wp8aCcldBroker) (*execution.GuardedExecutor, *execution.WAL) {
	t.Helper()
	dir := t.TempDir()
	c, err := NewClient(Config{Mode: execution.ModePaper, BaseURL: b.srv.URL, AppKey: "wp8a-app-key", AppSecret: "wp8a-app-secret", AccountNo: "12345678", ProdCode: "01", TokenCachePath: filepath.Join(dir, "tok.json")})
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenWAL(filepath.Join(dir, "orders.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := execution.NewGuardedExecutor(c, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	return g, wal
}

func wp8aToday() timeline.Date {
	return timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
}

func TestWP8aRealClientStatusFailureClassificationThroughSync(t *testing.T) {
	cases := []struct {
		mode      string
		ctxLimit  time.Duration
		transient bool
		wantErr   error
	}{
		{"malformed_200", 0, false, execution.ErrPayloadInvalid},
		{"rt_cd_1_90070000", 0, false, ErrAPIRejected},
		{"pagination_stall", 0, false, nil},
		{"http_500", 0, true, ErrAPIRejected},
		{"rate_limited_200", 0, true, ErrAPIRejected},
		{"connection_reset", 0, true, nil},
		{"slow", 200 * time.Millisecond, true, context.DeadlineExceeded},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			b := newWP8aCcldBroker(t)
			g, wal := wp8aCcldGuard(t, b)
			defer func() { _ = wal.Close() }()
			rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-cls-1", instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
			if err != nil || rep.State != execution.StateAcked {
				t.Fatalf("dispatch: %+v err=%v", rep, err)
			}
			b.set(rep.BrokerOrderID, tc.mode)
			ctx := context.Background()
			if tc.ctxLimit > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.ctxLimit)
				defer cancel()
			}
			_, syncErr := g.SyncWorkingOrders(ctx, wp8aToday())
			if syncErr == nil {
				t.Fatalf("expected a sync error")
			}
			if tc.wantErr != nil && !errors.Is(syncErr, tc.wantErr) {
				t.Fatalf("expected %v in the chain, got %v", tc.wantErr, syncErr)
			}
			e, _ := g.Order("wp8a-cls-1")
			if tc.transient {
				if !errors.Is(syncErr, execution.ErrStatusUnavailable) || g.IsHalted() || e.State != execution.StateAcked {
					t.Fatalf("transient failure must keep Acked without halt: err=%v halted=%v state=%s", syncErr, g.IsHalted(), e.State)
				}
				if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-cls-2", instrument.MarketKRXKOSPI, "000660", execution.TIFDay)); !errors.Is(err, execution.ErrStatusUnconfirmed) {
					t.Fatalf("entry dispatch must be gated after a transient status failure, got %v", err)
				}
				return
			}
			if errors.Is(syncErr, execution.ErrStatusUnavailable) || !g.IsHalted() || e.State != execution.StateUnknown {
				t.Fatalf("non-transient failure must fail closed as Unknown+HALT: err=%v halted=%v state=%s", syncErr, g.IsHalted(), e.State)
			}
		})
	}
}

func TestWP8aRealClientTransientFailureDoesNotHideAnotherOrderFill(t *testing.T) {
	b := newWP8aCcldBroker(t)
	g, wal := wp8aCcldGuard(t, b)
	defer func() { _ = wal.Close() }()
	ra, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-hol-a", instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
	if err != nil || ra.State != execution.StateAcked {
		t.Fatalf("dispatch a: %+v err=%v", ra, err)
	}
	rb, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-hol-b", instrument.MarketKRXKOSPI, "000660", execution.TIFDay))
	if err != nil || rb.State != execution.StateAcked {
		t.Fatalf("dispatch b: %+v err=%v", rb, err)
	}
	b.set(ra.BrokerOrderID, "http_500")
	b.set(rb.BrokerOrderID, "filled")
	deltas, err := g.SyncWorkingOrders(context.Background(), wp8aToday())
	if !errors.Is(err, execution.ErrStatusUnavailable) {
		t.Fatalf("expected the transient error of order a, got %v", err)
	}
	eb, _ := g.Order("wp8a-hol-b")
	if len(deltas) != 1 || deltas[0].ClientOrderID != "wp8a-hol-b" || eb.State != execution.StateFilled || eb.FilledQty.WholeInt() != 10 {
		t.Fatalf("order b fill must be synced in the same pass: deltas=%+v b=%s filled=%d", deltas, eb.State, eb.FilledQty.WholeInt())
	}
	if g.IsHalted() {
		t.Fatalf("a transient failure on order a must not halt")
	}
}
