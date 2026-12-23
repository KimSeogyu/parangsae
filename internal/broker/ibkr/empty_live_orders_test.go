package ibkr

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const foreignOpenOrderReply = `{"orders":[{"orderId":99,"ticker":"IBM","side":"BUY","status":"Submitted","totalSize":5.0,"filledQuantity":0.0,"order_ref":"foreign"}],"snapshot":true}`

type liveOrdersScript struct {
	replies []string
	askedAt []time.Time
}

func (s *liveOrdersScript) serve(r *http.Request) (int, string) {
	switch {
	case r.URL.Path == liveOrdersPath:
		reply := s.replies[min(len(s.askedAt), len(s.replies)-1)]
		s.askedAt = append(s.askedAt, time.Now())
		return http.StatusOK, reply
	case strings.HasSuffix(r.URL.Path, "/summary"):
		return http.StatusOK, `{"totalcashvalue":{"currency":"USD","amount":10000}}`
	case strings.Contains(r.URL.Path, "/positions/"):
		return http.StatusOK, `[]`
	case r.Method == http.MethodPost:
		return 0, ""
	default:
		return http.StatusNotFound, `{}`
	}
}

func TestReconcileFindsForeignOrderHiddenByFirstEmptyReply(t *testing.T) {
	for name, first := range map[string]string{
		"snapshot false":   `{"orders":[],"snapshot":false}`,
		"snapshot true":    `{"orders":[],"snapshot":true}`,
		"snapshot missing": `{"orders":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				script := &liveOrdersScript{replies: []string{first, foreignOpenOrderReply}}
				g := newPaperExecutor(t, newScriptedClient(t, nil, script.serve))
				local, err := ledger.NewWithCurrency(fixed.NewCash(10_000*fixed.Scale), ledger.CurrencyUSD, ledger.AccountingFIFO)
				if err != nil {
					t.Fatal(err)
				}
				if err := g.Reconcile(context.Background(), local, 0); err == nil || !strings.Contains(err.Error(), "99") {
					t.Fatalf("reconcile must report foreign order 99, got %v", err)
				}
			})
		})
	}
}

func TestEmptyLiveOrdersAreAskedTwiceWithinTheRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := &liveOrdersScript{replies: []string{`{"orders":[],"snapshot":true}`}}
		c := newScriptedClient(t, nil, script.serve)
		if _, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-1"}); !errors.Is(err, execution.ErrOrderNotFound) {
			t.Fatalf("two empty replies must mean ErrOrderNotFound, got %v", err)
		}
		if len(script.askedAt) != 2 || script.askedAt[1].Sub(script.askedAt[0]) < 5*time.Second {
			t.Fatalf("expected two requests at least 5s apart, got %v", script.askedAt)
		}
	})
}

func TestListedOrdersAreUsedWithoutASecondRequest(t *testing.T) {
	script := &liveOrdersScript{replies: []string{foreignOpenOrderReply}}
	c := newScriptedClient(t, nil, script.serve)
	rep, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "foreign"})
	if err != nil || rep.BrokerOrderID != "99" || len(script.askedAt) != 1 {
		t.Fatalf("expected order 99 from one request, got rep=%+v requests=%d err=%v", rep, len(script.askedAt), err)
	}
}

func TestUnreadyLiveOrdersNeverReleaseALostSubmitForRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := &liveOrdersScript{replies: []string{`{"orders":[],"snapshot":false}`}}
		g := newPaperExecutor(t, newScriptedClient(t, map[string]int64{"IBM": 8314}, script.serve))
		if rep, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1")); err == nil || rep.State != execution.StateUnknown {
			t.Fatalf("a lost submit reply must be Unknown, got rep=%+v err=%v", rep, err)
		}
		time.Sleep(31 * time.Second)
		rep, err := g.ResolveUnknown(context.Background(), "cid-1", timeline.Date{}, true)
		if !errors.Is(err, execution.ErrStatusUnavailable) || rep.State != execution.StateUnknown {
			t.Fatalf("expected Unknown with ErrStatusUnavailable, got rep=%+v err=%v", rep, err)
		}
	})
}

func TestDeadlineBeforeSecondLiveOrdersRequestIsUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := &liveOrdersScript{replies: []string{`{"orders":[],"snapshot":true}`}}
		c := newScriptedClient(t, nil, script.serve)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := c.QueryOrder(ctx, execution.QueryOrderRequest{ClientOrderID: "cid-1"})
		if !errors.Is(err, execution.ErrStatusUnavailable) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, execution.ErrOrderNotFound) {
			t.Fatalf("expected ErrStatusUnavailable from the deadline, got %v", err)
		}
	})
}
