package kis

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

const w2OrderID = "w2-order"

type w2Venue struct {
	srv          *httptest.Server
	mu           sync.Mutex
	tokenCalls   int
	tokenReplies []string
	echoStatus   int
	cancelLost   bool
	cancelPosts  int
	canceled     bool
}

func newW2Venue(t *testing.T) *w2Venue {
	t.Helper()
	v := &w2Venue{}
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(v.srv.Close)
	return v
}

func w2DropConnection(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	if conn, _, err := hj.Hijack(); err == nil {
		_ = conn.Close()
	}
}

func (v *w2Venue) serveToken(w http.ResponseWriter) {
	v.tokenCalls++
	reply := "ok"
	if len(v.tokenReplies) > 0 {
		reply = v.tokenReplies[0]
		v.tokenReplies = v.tokenReplies[1:]
	}
	switch reply {
	case "lost":
		w2DropConnection(w)
	case "http_500":
		w.WriteHeader(http.StatusInternalServerError)
	case "EGW00133", "EGW00103":
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `{"error_code":%q,"error_description":"token refused"}`, reply)
	default:
		_, _ = fmt.Fprintf(w, `{"access_token":"w2-token-%d","expires_in":3600}`, v.tokenCalls)
	}
}

func (v *w2Venue) serve(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, _ = io.ReadAll(r.Body)
	if r.URL.Path == "/oauth2/tokenP" {
		v.serveToken(w)
		return
	}
	if v.echoStatus != 0 {
		w.WriteHeader(v.echoStatus)
		_, _ = fmt.Fprintf(w, `{"rt_cd":"1","msg_cd":"EGW00123","msg1":"expired: %s"}`, r.Header.Get("authorization"))
		return
	}
	switch r.URL.Path {
	case "/uapi/domestic-stock/v1/trading/order-cash":
		_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"0000000001"}}`))
	case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
		v.cancelPosts++
		if v.cancelLost {
			w2DropConnection(w)
			return
		}
		v.canceled = true
		_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"0000000002"}}`))
	case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
		remaining, canceled := "10", "N"
		if v.canceled {
			remaining, canceled = "0", "Y"
		}
		_, _ = fmt.Fprintf(w, `{"rt_cd":"0","output1":[{"ord_gno_brno":"91252","odno":"0000000001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":%q,"cncl_yn":%q}]}`, remaining, canceled)
	default:
		http.NotFound(w, r)
	}
}

func (v *w2Venue) client(t *testing.T) *Client {
	t.Helper()
	c, err := NewClient(Config{Mode: execution.ModePaper, BaseURL: v.srv.URL, AppKey: "w2-app-key", AppSecret: "w2-app-secret", AccountNo: "12345678", ProdCode: "01", TokenCachePath: filepath.Join(t.TempDir(), "tok.json")})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (v *w2Venue) expireToken(c *Client, nextReplies ...string) {
	c.invalidateToken("")
	v.mu.Lock()
	defer v.mu.Unlock()
	v.tokenReplies = nextReplies
}

func w2OpenGuard(t *testing.T, c *Client, walPath string) (*execution.GuardedExecutor, *execution.WAL) {
	t.Helper()
	wal, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })
	g, err := execution.NewGuardedExecutor(c, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		t.Fatalf("the WAL must replay: %v", err)
	}
	return g, wal
}

func w2AckedOrder(t *testing.T, c *Client, walPath string) (*execution.GuardedExecutor, *execution.WAL) {
	t.Helper()
	g, wal := w2OpenGuard(t, c, walPath)
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, w2OrderID, instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("dispatch: %+v err=%v", rep, err)
	}
	return g, wal
}
