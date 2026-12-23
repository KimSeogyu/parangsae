package kis

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

const echoedCredentials = "echo-app-key echo-app-secret echo-bearer-token 87654321"

func breakBodyWithEchoedCredentials(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Error(err)
		return
	}
	_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n%s\r\n\r\n", echoedCredentials)
	_ = buf.Flush()
	_ = conn.Close()
}

func requireRedactedBodyError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("a broken response body must be an error")
	}
	for _, secret := range strings.Fields(echoedCredentials) {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%q leaked in %v", secret, err)
		}
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Errorf("the redacted cause is missing from %v", err)
	}
}

func brokenBodyClient(t *testing.T, tokenBroken bool) (*Client, *atomic.Int32) {
	t.Helper()
	var broken atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenIssuePath && !tokenBroken {
			_, _ = w.Write([]byte(`{"access_token":"echo-bearer-token","expires_in":86400}`))
			return
		}
		broken.Add(1)
		breakBodyWithEchoedCredentials(t, w)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{
		Mode: execution.ModePaper, BaseURL: srv.URL, AppKey: "echo-app-key", AppSecret: "echo-app-secret",
		AccountNo: "87654321", TokenCachePath: filepath.Join(t.TempDir(), "token.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, &broken
}

func TestBrokenReadBodyIsATransientErrorWithoutCredentials(t *testing.T) {
	c, broken := brokenBodyClient(t, false)
	_, err := c.FetchCurrentPrice(context.Background(), "005930")
	requireRedactedBodyError(t, err)
	if !isTransientFailure(err) || broken.Load() != 1 {
		t.Fatalf("transient=%v after %d requests: %v", isTransientFailure(err), broken.Load(), err)
	}
}

func TestBrokenTokenBodyIsATransientErrorWithoutCredentials(t *testing.T) {
	c, broken := brokenBodyClient(t, true)
	c.token = "echo-bearer-token"
	_, err := c.FetchCurrentPrice(context.Background(), "005930")
	requireRedactedBodyError(t, err)
	if !isTransientFailure(err) || broken.Load() != 1 {
		t.Fatalf("transient=%v after %d requests: %v", isTransientFailure(err), broken.Load(), err)
	}
}

func TestBrokenOrderReplyLeavesTheOrderUnknownWithoutCredentials(t *testing.T) {
	c, broken := brokenBodyClient(t, false)
	qty, err := fixed.QtyFromInt(1)
	if err != nil {
		t.Fatal(err)
	}
	price, err := fixed.PriceFromInt(50_000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "broken-reply", Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ExpectedPrice: price,
	})
	requireRedactedBodyError(t, err)
	if errors.Is(err, execution.ErrOrderNotSent) || errors.Is(err, execution.ErrOrderRejected) || broken.Load() != 1 {
		t.Fatalf("a sent order without a readable reply must stay unknown, got %v after %d requests", err, broken.Load())
	}
}
