package ibkr

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

type loginGateway struct {
	loginStatus int
	loginReply  string
	logins      int
	writes      int
}

func (g *loginGateway) serve(r *http.Request) (int, string) {
	switch {
	case r.URL.Path == accountsPath:
		g.logins++
		return g.loginStatus, g.loginReply
	case r.Method == http.MethodPost:
		g.writes++
		return http.StatusOK, submittedReply
	case r.Method == http.MethodDelete:
		g.writes++
		return http.StatusOK, `{"msg":"Request was submitted"}`
	default:
		return http.StatusOK, `{"order_id":1799796559,"symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"0.0","order_status":"Cancelled"}`
	}
}

func TestPaperOrdersNeedAConfirmedPaperLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		reply  string
	}{
		"live login":              {http.StatusOK, `{"accounts":["U1234567"],"selectedAccount":"U1234567","isPaper":false}`},
		"no paper field":          {http.StatusOK, `{"accounts":["U1234567"],"selectedAccount":"U1234567"}`},
		"null paper field":        {http.StatusOK, `{"accounts":["U1234567"],"selectedAccount":"U1234567","isPaper":null}`},
		"paper field is text":     {http.StatusOK, `{"accounts":["U1234567"],"selectedAccount":"U1234567","isPaper":"true"}`},
		"another account":         {http.StatusOK, `{"accounts":["U7654321"],"selectedAccount":"U7654321","isPaper":true}`},
		"no selected account":     {http.StatusOK, `{"accounts":["U1234567"],"isPaper":true}`},
		"reply is not an object":  {http.StatusOK, `[]`},
		"gateway not logged in":   {http.StatusUnauthorized, `{"error":"not authenticated"}`},
		"gateway unavailable":     {http.StatusServiceUnavailable, `{}`},
		"connection to gateway":   {0, ""},
		"endpoint does not exist": {http.StatusNotFound, `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			gateway := &loginGateway{loginStatus: tc.status, loginReply: tc.reply}
			c := newClientWithLogin(t, map[string]int64{"IBM": 8314}, gateway.serve)
			g := newPaperExecutor(t, c)
			rep, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1"))
			if !errors.Is(err, execution.ErrOrderNotSent) || !errors.Is(err, ErrPaperAccountUnconfirmed) || rep.State != execution.StateCanceled || g.IsHalted() {
				t.Fatalf("the order must be refused as not sent, got rep=%+v halted=%v err=%v", rep, g.IsHalted(), err)
			}
			if strings.Contains(err.Error(), "U1234567") || strings.Contains(err.Error(), "U7654321") {
				t.Fatalf("the refusal names an account: %v", err)
			}
			if _, err := c.CancelOrder(context.Background(), execution.CancelRequest{ClientOrderID: "cid-1", BrokerOrderID: "1799796559"}); !errors.Is(err, ErrPaperAccountUnconfirmed) {
				t.Fatalf("a cancel must be refused too, got %v", err)
			}
			if gateway.writes != 0 {
				t.Fatalf("%d writes reached the gateway", gateway.writes)
			}

			gateway.loginStatus, gateway.loginReply = http.StatusOK, paperLoginReply
			if rep, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-2")); err != nil || rep.State != execution.StateAcked || gateway.writes != 1 {
				t.Fatalf("a later paper login must be accepted, got rep=%+v writes=%d err=%v", rep, gateway.writes, err)
			}
		})
	}
}

func TestPaperLoginIsConfirmedOnce(t *testing.T) {
	gateway := &loginGateway{loginStatus: http.StatusOK, loginReply: paperLoginReply}
	g := newPaperExecutor(t, newClientWithLogin(t, map[string]int64{"IBM": 8314}, gateway.serve))
	for _, cid := range []string{"cid-1", "cid-2"} {
		if _, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, cid)); err != nil {
			t.Fatal(err)
		}
	}
	if gateway.logins != 1 || gateway.writes != 2 {
		t.Fatalf("expected one login check for two orders, got %d checks and %d orders", gateway.logins, gateway.writes)
	}
}

func TestLiveOrdersDoNotAskForAPaperLogin(t *testing.T) {
	gateway := &loginGateway{loginStatus: http.StatusOK, loginReply: `{"isPaper":false}`}
	c, err := NewClient(Config{
		Mode:      execution.ModeLive,
		BaseURL:   "https://gateway.test",
		AccountID: "U1234567",
		Token:     "tok",
		ConIDs:    map[string]int64{"IBM": 8314},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = scriptedGateway(gateway.serve)
	if rep, err := c.SubmitOrder(context.Background(), buyFiveIBM(t, "cid-1")); err != nil || rep.State != execution.StateAcked || gateway.logins != 0 {
		t.Fatalf("got rep=%+v login checks=%d err=%v", rep, gateway.logins, err)
	}
}
