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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8aBroker struct {
	srv         *httptest.Server
	mu          sync.Mutex
	tokenStatus int
	tokenCalls  int
	orderPosts  int
	orderBlock  bool
	ccldStatus  int
	balanceBody string
}

func newWP8aBroker(t *testing.T) *wp8aBroker {
	t.Helper()
	b := &wp8aBroker{tokenStatus: http.StatusOK, ccldStatus: http.StatusOK}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch r.URL.Path {
		case "/oauth2/tokenP":
			b.tokenCalls++
			if b.tokenStatus != http.StatusOK {
				w.WriteHeader(b.tokenStatus)
				_, _ = w.Write([]byte(`{"error_code":"EGW00133","error_description":"token gateway unavailable"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"wp8a-token","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			_, _ = io.ReadAll(r.Body)
			b.orderPosts++
			n := b.orderPosts
			if b.orderBlock {
				b.mu.Unlock()
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				b.mu.Lock()
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "msg1": "OK", "output": map[string]string{"KRX_FWDG_ORD_ORGNO": "91252", "ODNO": fmt.Sprintf("%010d", n)}})
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if b.ccldStatus != http.StatusOK {
				w.WriteHeader(b.ccldStatus)
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00500","msg1":"internal"}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			body := b.balanceBody
			if body == "" {
				body = `{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000000"}]}`
			}
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *wp8aBroker) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tokenCalls, b.orderPosts
}

func wp8aGuard(t *testing.T, b *wp8aBroker) (*execution.GuardedExecutor, *execution.WAL, string) {
	t.Helper()
	dir := t.TempDir()
	c, err := NewClient(Config{Mode: execution.ModePaper, BaseURL: b.srv.URL, AppKey: "wp8a-app-key", AppSecret: "wp8a-app-secret", AccountNo: "12345678", ProdCode: "01", TokenCachePath: filepath.Join(dir, "tok.json")})
	if err != nil {
		t.Fatal(err)
	}
	walPath := filepath.Join(dir, "orders.wal.jsonl")
	wal, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	g, err := execution.NewGuardedExecutor(c, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	return g, wal, walPath
}

func wp8aOrder(g *execution.GuardedExecutor, cid string, mkt instrument.Market, sym string, tif execution.TimeInForce) execution.OrderRequest {
	px, _ := fixed.PriceFromInt(35_000)
	q, _ := fixed.QtyFromInt(10)
	now := timeline.UtcMicros(time.Now().UTC().UnixMicro())
	return execution.OrderRequest{
		ClientOrderID: cid,
		IntentID:      "intent-" + cid,
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        sym,
		Market:        mkt,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           tif,
		Qty:           q,
		ExpectedPrice: px,
		DecisionTime:  timeline.NewDecisionTime(now),
		Date:          timeline.DateFromKSTMicros(now),
	}
}

func wp8aKinds(wal *execution.WAL) []string {
	var out []string
	for _, r := range wal.Records() {
		out = append(out, r.Kind+"/"+r.State.String())
	}
	return out
}

func wp8aLedger() *ledger.Ledger {
	cash, _ := fixed.CashFromInt(10_000_000)
	return ledger.New(cash, ledger.AccountingFIFO)
}

func TestWP8aBalanceRejectionNamesModeTrIDAndCredentialNames(t *testing.T) {
	b := newWP8aBroker(t)
	b.balanceBody = `{"rt_cd":"1","msg_cd":"90070000","msg1":"모의투자 처리계좌의 ID와 사용자정보가 상이하여 처리 불가능 합니다."}`
	store, secretsPath := wp8aStore(t, []string{
		"KIS_PAPER_APP_KEY=wp8a-paper-key-value",
		"KIS_PAPER_APP_SECRET=wp8a-paper-secret-value",
		"KIS_PAPER_ACCOUNT_NO=50123456-01",
	}, nil)
	cfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	cfg.BaseURL = b.srv.URL
	cfg.TokenCachePath = filepath.Join(t.TempDir(), "tok.json")
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.FetchAccountState(context.Background())
	if !errors.Is(err, ErrAPIRejected) {
		t.Fatalf("expected ErrAPIRejected, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"90070000", "mode=paper", "balance", "tr_id=VTTC8434R", "KIS_PAPER_APP_KEY", "KIS_PAPER_APP_SECRET", "KIS_PAPER_ACCOUNT_NO", "KIS_PAPER@file{"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("balance rejection must contain %q: %s", want, msg)
		}
	}
	wp8aRequireNoValues(t, err, "wp8a-paper-key-value", "wp8a-paper-secret-value", "50123456", "wp8a-token", secretsPath, filepath.Dir(secretsPath))
}
