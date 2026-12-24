package ibkr

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

const (
	liveOrdersPath    = "/v1/api/iserver/account/orders"
	orderStatusPrefix = "/v1/api/iserver/account/order/status/"
	accountsPath      = "/v1/api/iserver/accounts"
	paperLoginReply   = `{"accounts":["U1234567"],"selectedAccount":"U1234567","isPaper":true}`
	submittedReply    = `[{"order_id":"1799796559","order_status":"Submitted"}]`
)

type scriptedGateway func(r *http.Request) (int, string)

func (g scriptedGateway) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := g(r)
	if status == 0 {
		return nil, errors.New("connection reset by peer")
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

func newScriptedClient(t *testing.T, conIDs map[string]int64, gateway scriptedGateway) *Client {
	t.Helper()
	return newClientWithLogin(t, conIDs, func(r *http.Request) (int, string) {
		if r.URL.Path == accountsPath {
			return http.StatusOK, paperLoginReply
		}
		return gateway(r)
	})
}

func newClientWithLogin(t *testing.T, conIDs map[string]int64, gateway scriptedGateway) *Client {
	t.Helper()
	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   "http://gateway.test",
		AccountID: "U1234567",
		Token:     "tok",
		ConIDs:    conIDs,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = gateway
	return c
}

func newPaperExecutor(t *testing.T, port execution.ExecutionPort) *execution.GuardedExecutor {
	t.Helper()
	g, err := execution.NewGuardedExecutor(port, execution.LiveSafetyFlags{Mode: execution.ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func buyFiveIBM(t *testing.T, cid string) execution.OrderRequest {
	t.Helper()
	return execution.OrderRequest{
		ClientOrderID: cid,
		Symbol:        "IBM",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFGTC,
		Qty:           shares(t, 5),
		LimitPrice:    dollars(t, 200),
	}
}

func shares(t *testing.T, n int64) fixed.Qty {
	t.Helper()
	q, err := fixed.QtyFromInt(n)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func dollars(t *testing.T, n int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(n)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
