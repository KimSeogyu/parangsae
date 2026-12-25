package hyperliquid_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/hyperliquid"
)

func TestHIP3DexByInstrumentDisambiguatesOverlappingCoins(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Type string `json:"type"`
			Dex  string `json:"dex"`
		}
		_ = json.Unmarshal(body, &req)
		switch req.Type {
		case "perpDexs":
			_, _ = w.Write([]byte(`[null,{"name":"xyz"},{"name":"flx"}]`))
		case "metaAndAssetCtxs":
			switch req.Dex {
			case "xyz":
				_, _ = w.Write([]byte(`[{"universe":[{"name":"xyz:TSLA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true},{"name":"xyz:NVDA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true}],"marginTables":[]},[{"markPx":"300","oraclePx":"300","funding":"0"},{"markPx":"140","oraclePx":"140","funding":"0"}]]`))
			case "flx":
				_, _ = w.Write([]byte(`[{"universe":[{"name":"flx:TSLA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true},{"name":"flx:NVDA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true}],"marginTables":[]},[{"markPx":"301","oraclePx":"301","funding":"0"},{"markPx":"141","oraclePx":"141","funding":"0"}]]`))
			default:
				_, _ = w.Write([]byte(`[{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}],"marginTables":[]},[{"markPx":"50000","oraclePx":"50000","funding":"0"}]]`))
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	reg := testHLRegistry(t, srv.URL, wsURL)
	tsla := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "TSLA"}
	nvda := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "NVDA"}
	cfg := hyperliquid.Config{
		Realm:           spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "acct1"},
		MarketType:      spec.MarketPerp,
		Registry:        reg,
		RESTBaseURL:     srv.URL,
		WSBaseURL:       wsURL,
		Creds:           hyperliquid.Credentials{AgentPrivateKey: testPrivHex, AccountAddress: testAccountAddr},
		Universe:        []spec.InstrumentID{tsla, nvda},
		DexByInstrument: map[spec.InstrumentID]string{tsla: "xyz", nvda: "flx"},
	}
	client, err := hyperliquid.NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.FetchVenueMeta(context.Background(), nil); err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}

	assertOrderAsset := func(id spec.InstrumentID, wantAsset uint32) {
		t.Helper()
		tx, err := client.PrepareAndSignOrder(execution.SubmitOrderReq{
			ClientOrderID: "pin-" + id.NativeSymbol, InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderLimit,
			TIF: spec.TIFGTC, Qty: mustDec("1"), LimitPrice: mustDec("200"), Nonce: 100, ExpiresAfterMs: 200,
		})
		if err != nil {
			t.Fatalf("PrepareAndSignOrder(%s): %v", id, err)
		}
		var env struct {
			Action struct {
				Orders []struct {
					A uint32 `json:"a"`
				} `json:"orders"`
			} `json:"action"`
		}
		if err := json.Unmarshal(tx.RawPayload, &env); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if len(env.Action.Orders) != 1 || env.Action.Orders[0].A != wantAsset {
			t.Fatalf("%s signed wrong assetID=%v want %d (DexByInstrument=%s)", id, env.Action.Orders, wantAsset, cfg.DexByInstrument[id])
		}
	}

	assertOrderAsset(tsla, 110000)
	assertOrderAsset(nvda, 120001)
}
