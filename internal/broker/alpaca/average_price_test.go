package alpaca

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func submitFilledReply(t *testing.T, filledQty, avgPrice string) (execution.OrderReport, error) {
	t.Helper()
	srv := newStubAlpacaServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":"b1","client_order_id":"c1","status":"filled","qty":"10","filled_qty":%s,"filled_avg_price":%s}`, filledQty, avgPrice)
	})
	g, local := newUSDExecutor(t, srv, execution.ModePaper)
	return g.Dispatch(context.Background(), local, limitBuy(t, "c1", "intent-1"))
}

func TestFillWithLongAveragePriceIsTruncatedToEightDecimals(t *testing.T) {
	for raw, want := range map[string]string{
		`"200.333333333"`:  "200.33333333",
		`200.999999999`:    "200.99999999",
		`"200.250000000"`:  "200.25",
		`"200.0000000000"`: "200",
		`"199.5"`:          "199.5",
	} {
		rep, err := submitFilledReply(t, `"10"`, raw)
		if err != nil || rep.State != execution.StateFilled {
			t.Fatalf("avg %s: got rep=%+v err=%v", raw, rep, err)
		}
		if got := fixed.FormatDecimal(rep.AvgFillPrice.Ticks()); got != want {
			t.Fatalf("avg %s = %s, want %s", raw, got, want)
		}
		if got := rep.CumFillNotional.Ticks(); got != rep.AvgFillPrice.Ticks()*10 {
			t.Fatalf("avg %s: notional %d does not follow the average price", raw, got)
		}
	}
}

func TestMalformedAveragePriceIsRefused(t *testing.T) {
	for _, raw := range []string{`"200.333333333e2"`, `"200.33333333x"`, `"200.33333333.1"`, `"abc"`} {
		if rep, err := submitFilledReply(t, `"10"`, raw); !errors.Is(err, execution.ErrPayloadInvalid) || rep.State != execution.StateUnknown {
			t.Fatalf("avg %s: got rep=%+v err=%v", raw, rep, err)
		}
	}
}

func TestFilledQuantityBeyondEightDecimalsIsNotSilentlyTruncated(t *testing.T) {
	if rep, err := submitFilledReply(t, `"9.123456789"`, `"200"`); !errors.Is(err, execution.ErrPayloadInvalid) || rep.State != execution.StateUnknown {
		t.Fatalf("got rep=%+v err=%v", rep, err)
	}
}
