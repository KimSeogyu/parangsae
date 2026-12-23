package ibkr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

type stockListing struct {
	reply  string
	orders []ibkrOrderTicket
}

func (l *stockListing) serve(r *http.Request) (int, string) {
	if r.Method == http.MethodGet {
		return http.StatusOK, l.reply
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return http.StatusBadRequest, `{}`
	}
	var payload ibkrOrdersSubmitPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return http.StatusBadRequest, `{}`
	}
	l.orders = append(l.orders, payload.Orders...)
	return http.StatusOK, submittedReply
}

func TestSubmitOrderTargetsTheOnlyUSListing(t *testing.T) {
	for name, reply := range map[string]string{
		"foreign listings first":      `{"IBM":[{"name":"INTL BUSINESS MACHINES CORP","assetClass":"STK","contracts":[{"conid":1411277,"exchange":"IBIS","isUS":false},{"conid":38709473,"exchange":"MEXI","isUS":false},{"conid":8314,"exchange":"NYSE","isUS":true}]}]}`,
		"foreign company first":       `{"IBM":[{"name":"OTHER CO","contracts":[{"conid":1411277,"exchange":"IBIS","isUS":false}]},{"name":"INTL BUSINESS MACHINES CORP","contracts":[{"conid":8314,"exchange":"NYSE","isUS":true}]}]}`,
		"same US contract seen twice": `{"IBM":[{"contracts":[{"conid":8314,"exchange":"NYSE","isUS":true}]},{"contracts":[{"conid":8314,"exchange":"NYSE","isUS":true}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			listing := &stockListing{reply: reply}
			c := newScriptedClient(t, nil, listing.serve)
			if _, err := c.SubmitOrder(context.Background(), buyFiveIBM(t, "cid-1")); err != nil {
				t.Fatal(err)
			}
			if len(listing.orders) != 1 || listing.orders[0].ConID != 8314 {
				t.Fatalf("expected one order for US conid 8314, got %+v", listing.orders)
			}
		})
	}
}

func TestSubmitOrderRefusesSymbolWithoutExactlyOneUSListing(t *testing.T) {
	for name, reply := range map[string]string{
		"no US listing":       `{"IBM":[{"contracts":[{"conid":1411277,"exchange":"IBIS","isUS":false}]}]}`,
		"US flag missing":     `{"IBM":[{"contracts":[{"conid":1411277,"exchange":"IBIS"}]}]}`,
		"two US companies":    `{"IBM":[{"name":"A","contracts":[{"conid":8314,"exchange":"NYSE","isUS":true}]},{"name":"B","contracts":[{"conid":9999,"exchange":"NASDAQ","isUS":true}]}]}`,
		"two US listings":     `{"IBM":[{"contracts":[{"conid":8314,"exchange":"NYSE","isUS":true},{"conid":9999,"exchange":"PINK","isUS":true}]}]}`,
		"symbol not in reply": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			listing := &stockListing{reply: reply}
			c := newScriptedClient(t, nil, listing.serve)
			_, err := c.SubmitOrder(context.Background(), buyFiveIBM(t, "cid-1"))
			if !errors.Is(err, execution.ErrOrderNotSent) || !errors.Is(err, execution.ErrInvalidOrder) {
				t.Fatalf("expected ErrOrderNotSent and ErrInvalidOrder, got %v", err)
			}
			if len(listing.orders) != 0 {
				t.Fatalf("no order may be posted, got %+v", listing.orders)
			}
			listing.reply = `{"IBM":[{"contracts":[{"conid":8314,"exchange":"NYSE","isUS":true}]}]}`
			if _, err := c.SubmitOrder(context.Background(), buyFiveIBM(t, "cid-2")); err != nil || listing.orders[0].ConID != 8314 {
				t.Fatalf("a refused lookup must not be cached: orders=%+v err=%v", listing.orders, err)
			}
		})
	}
}

func TestPinningAdviceIsGivenOnlyWhereAContractCanBePinned(t *testing.T) {
	listing := &stockListing{reply: `{"IBM":[{"contracts":[{"conid":8314,"exchange":"NYSE","isUS":true},{"conid":9999,"exchange":"PINK","isUS":true}]}]}`}
	c := newScriptedClient(t, nil, listing.serve)
	_, orderErr := c.SubmitOrder(context.Background(), buyFiveIBM(t, "cid-1"))
	_, quoteErr := (&QuoteClient{inner: c}).FetchContractID(context.Background(), "IBM")
	for name, err := range map[string]error{"order": orderErr, "quote": quoteErr} {
		if !errors.Is(err, execution.ErrInvalidOrder) || !strings.Contains(err.Error(), "8314") || !strings.Contains(err.Error(), "9999") {
			t.Fatalf("%s refusal must name both conids, got %v", name, err)
		}
		if got, want := strings.Contains(err.Error(), "Config.ConIDs"), name == "order"; got != want {
			t.Fatalf("%s refusal mentions Config.ConIDs=%v, want %v: %v", name, got, want, err)
		}
	}
}

func TestPinnedContractIDSkipsListingLookup(t *testing.T) {
	listing := &stockListing{reply: `{}`}
	c := newScriptedClient(t, map[string]int64{"IBM": 9999}, listing.serve)
	if _, err := c.SubmitOrder(context.Background(), buyFiveIBM(t, "cid-1")); err != nil {
		t.Fatal(err)
	}
	if len(listing.orders) != 1 || listing.orders[0].ConID != 9999 {
		t.Fatalf("expected one order for pinned conid 9999, got %+v", listing.orders)
	}
}
