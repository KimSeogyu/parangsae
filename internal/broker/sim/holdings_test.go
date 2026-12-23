package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func flatRow(day int, price, adjClose int64) rowSpec {
	return rowSpec{day: day, open: price, high: price, low: price, closing: price, adjClose: adjClose, prevClose: price, volume: 1_000_000}
}

func (v *venue) replaceRows(symbol string, rows ...rowSpec) {
	v.t.Helper()
	v.quotes.rows[symbol] = nil
	for _, r := range rows {
		v.row(symbol, r)
	}
}

func (v *venue) wantAccountError(want error) {
	v.t.Helper()
	if _, err := v.broker.FetchAccountState(context.Background()); !errors.Is(err, want) {
		v.t.Fatalf("want %v, got %v", want, err)
	}
}

func TestAPositionSoldAtTheCloseIsNotJudgedByALaterExDate(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("exit", etf, ledger.SideSell, 100)
	v.replaceRows(etf, flatRow(21, 10_000, 9_700), flatRow(22, 10_000, 9_700), flatRow(23, 9_700, 9_700), flatRow(24, 9_700, 9_700))
	v.now = kst(23, 18, 5, 0)
	v.reopen()
	v.wantOrder("exit", execution.StateFilled, 100, "10000")
	v.account()
	v.now = kst(28, 10, 0, 0)
	v.reopen()
	v.account()
}

func TestAnUnsettledSaleDoesNotExposeTheHoldingToALaterExDate(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("exit", etf, ledger.SideSell, 100)
	v.replaceRows(etf, flatRow(21, 10_000, 9_700), flatRow(22, 10_000, 9_700), flatRow(23, 9_700, 9_700))
	v.now = kst(23, 18, 5, 0)
	v.reopen()
	v.account()
	v.wantOrder("exit", execution.StateFilled, 100, "10000")
	v.account()
}

func TestAnUnfilledSaleKeepsTheHoldingUnderWatch(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("exit", etf, ledger.SideSell, 100)
	locked := flatRow(22, 7_000, 6_790)
	locked.prevClose = 10_000
	v.replaceRows(etf, flatRow(21, 10_000, 9_700), locked, flatRow(23, 6_790, 6_790))
	v.now = kst(23, 18, 5, 0)
	v.reopen()
	v.account()
	v.wantOrder("exit", execution.StateExpired, 0, "0")
	v.setPayout(etf, 23, 210)
	v.wantBooked(paid(etf, 23, 210, 100))
}

func TestASoldPositionIsFollowedUntilItsSaleSessionHasARow(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 10, 0, 0)
	v.quote(etf, 9_700, 1_000_000)
	v.mustSubmit("exit", etf, ledger.SideSell, 100)
	v.replaceRows(etf, flatRow(21, 10_000, 9_700))
	v.now = kst(23, 8, 31, 0)
	v.wantBooked()
	v.setPayout(etf, 22, 300)
	v.replaceRows(etf, flatRow(21, 10_000, 9_700), flatRow(22, 9_700, 9_700), flatRow(23, 9_700, 9_700))
	v.now = kst(23, 18, 5, 0)
	v.wantBooked(paid(etf, 22, 300, 100))
}

func TestAPositionBoughtBackIsNotJudgedForTheNightsItWasNotHeld(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 10, 0, 0)
	v.mustSubmit("exit", etf, ledger.SideSell, 100)
	v.now = kst(23, 10, 0, 0)
	v.quote(etf, 9_700, 1_000_000)
	v.mustSubmit("back", etf, ledger.SideBuy, 100)
	v.replaceRows(etf, flatRow(21, 10_000, 9_700), flatRow(22, 10_000, 9_700), flatRow(23, 9_700, 9_700))
	v.now = kst(23, 18, 5, 0)
	v.account()
	v.replaceRows(etf, flatRow(21, 10_000, 9_400), flatRow(22, 10_000, 9_400), flatRow(23, 9_700, 9_400), flatRow(24, 9_400, 9_400))
	v.setPayout(etf, 24, 300)
	v.now = kst(24, 18, 5, 0)
	v.wantBooked(paid(etf, 24, 300, 100))
}

func TestAStockHoldingWarnsThatACashDividendWouldBeMissing(t *testing.T) {
	const stock = "063160"
	v := newVenue(t, 10_000_000)
	var logs bytes.Buffer
	v.broker.cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	v.holdBoughtOn21(10)
	v.row(etf, flatRow(22, 10_000, 10_000))
	v.quote(stock, 22_900, 1_000_000)
	v.now = kst(21, 15, 25, 0)
	if _, err := v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "stock", Symbol: stock, Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: shares(t, 100), Date: dec(21),
	}); err != nil {
		t.Fatal(err)
	}
	cumDividend := flatRow(21, 22_900, 21_833)
	exDividend := flatRow(22, 21_700, 20_689)
	cumDividend.market, exDividend.market = instrument.MarketKRXKOSPI, instrument.MarketKRXKOSPI
	v.replaceRows(stock, cumDividend, exDividend)
	v.now = kst(21, 18, 5, 0)
	v.wantOrder("stock", execution.StateFilled, 100, "22900")
	v.now = kst(22, 18, 5, 0)
	v.account()
	warnings := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "cash dividend") && strings.Contains(line, "\"level\":\"WARN\"") {
			warnings++
			if !strings.Contains(line, stock) || strings.Contains(line, etf) {
				t.Fatalf("the warning must name the stock only: %s", line)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("want one warning for the session, got %d\n%s", warnings, logs.String())
	}
}

func TestARegularSessionOrderOnAHaltedSymbolDoesNotFill(t *testing.T) {
	status := "58"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/tokenP" {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "t", "expires_in": 3600})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output": map[string]string{
			"rprs_mrkt_kor_name": "KOSPI", "iscd_stat_cls_code": status, "stck_prpr": "10000", "stck_mxpr": "13000", "stck_llam": "7000", "acml_vol": "500000",
		}})
	}))
	defer srv.Close()
	quotes, err := kis.NewQuoteClient(kis.QuoteConfig{BaseURL: srv.URL, AppKey: "k", AppSecret: "s"})
	if err != nil {
		t.Fatal(err)
	}
	v := newVenue(t, 10_000_000)
	v.broker.cfg.Quotes = quotes
	v.now = kst(22, 10, 0, 0)
	v.mustSubmit("halted", etf, ledger.SideBuy, 100)
	v.wantOrder("halted", execution.StateAcked, 0, "0")
	status = ""
	if _, err := v.submit("unknown", etf, ledger.SideBuy, 100); !errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("a quote that does not say whether the symbol trades must not fill an order, got %v", err)
	}
	status = "55"
	v.mustSubmit("trading", etf, ledger.SideBuy, 100)
	v.wantOrder("trading", execution.StateFilled, 100, "10010")
	v.now = kst(22, 15, 30, 0)
	v.wantOrder("halted", execution.StateExpired, 0, "0")
}

func TestOrphanOrdersAreSettledAndTrackedOnesAreLeftToTheirOwner(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 1_000_000)
	v.now = kst(22, 10, 0, 0)
	v.quotes.spot[etf] = kis.SessionQuote{Symbol: etf, Price: won(t, 13_000), UpperLimit: won(t, 13_000), LowerLimit: won(t, 7_000), Volume: shares(t, 1_000_000), StatusCode: "55"}
	v.mustSubmit("regular", etf, ledger.SideBuy, 10)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("tracked", etf, ledger.SideBuy, 10)
	v.mustSubmit("orphan", etf, ledger.SideBuy, 10)
	v.replaceRows(etf, flatRow(22, 10_000, 10_000))
	known := func(id string) bool { return id == "tracked" }
	settle := func() error { return v.broker.SettleOrphanOrders(context.Background(), known) }
	if err := settle(); err == nil || !strings.Contains(err.Error(), "2026-12-22T15:30:00+09:00") {
		t.Fatalf("an order of the running session must be named with the time it ends, got %v", err)
	}
	v.now = kst(22, 16, 0, 0)
	if err := settle(); err == nil || !strings.Contains(err.Error(), "2026-12-22T18:00:00+09:00") {
		t.Fatalf("a closing order must wait for its final row, got %v", err)
	}
	v.now = kst(22, 18, 0, 0)
	if err := settle(); err != nil {
		t.Fatal(err)
	}
	open := v.account().OpenOrders
	if len(open) != 1 || open[0].BrokerOrderID != "SIM0000000002" {
		t.Fatalf("only the tracked order may stay open until its owner asks for it, got %+v", open)
	}
	v.wantOrder("regular", execution.StateExpired, 0, "0")
	v.wantOrder("orphan", execution.StateFilled, 10, "10000")
	v.wantOrder("tracked", execution.StateFilled, 10, "10000")
}
