package hyperliquid_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/hyperliquid"
)

const (
	testPrivHex     = "0xac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	testAgentAddr   = "0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266"
	testAccountAddr = "0x1111111111111111111111111111111111111111"
	testVaultAddr   = "0x2222222222222222222222222222222222222222"
)

func testHLRegistry(t *testing.T, restURL, wsURL string) *spec.Registry {
	t.Helper()
	srcDir := filepath.Join("..", "..", "..", "spec", "markets")
	tmpDir := t.TempDir()
	for _, name := range []string{"instruments.json", "listings.json"} {
		data, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(tmpDir, name), data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writePatchedVenues(t, filepath.Join(srcDir, "venues.json"), filepath.Join(tmpDir, "venues.json"), restURL, wsURL)
	reg, err := spec.LoadRegistry(tmpDir)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func writePatchedVenues(t *testing.T, srcPath, dstPath, restURL, wsURL string) {
	t.Helper()
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read venues: %v", err)
	}
	var doc struct {
		SchemaVersion int              `json:"schema_version"`
		Venues        []spec.VenueSpec `json:"venues"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal venues: %v", err)
	}
	ru, _ := url.Parse(restURL)
	wu, _ := url.Parse(wsURL)
	for i := range doc.Venues {
		if doc.Venues[i].VenueID != spec.VenueIDHyperliquid {
			continue
		}
		allow := []spec.EndpointSpec{
			{Scheme: ru.Scheme, Host: ru.Host, Path: "/"},
			{Scheme: wu.Scheme, Host: wu.Host, Path: "/ws"},
		}
		readPost := []spec.EndpointSpec{{Scheme: ru.Scheme, Host: ru.Host, Path: "/info"}}
		for _, env := range []spec.Env{spec.EnvPaper, spec.EnvLive} {
			doc.Venues[i].AllowedEndpointsByEnv[env] = allow
			doc.Venues[i].ReadOrAuthPostEndpointsByEnv[env] = readPost
		}
	}
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(dstPath, out, 0o600); err != nil {
		t.Fatalf("write venues: %v", err)
	}
}

func newTestClient(t *testing.T, handler http.HandlerFunc) (*hyperliquid.Client, *spec.Registry) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	reg := testHLRegistry(t, srv.URL, wsURL)
	cfg := hyperliquid.Config{
		Realm:       spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "acct1"},
		MarketType:  spec.MarketPerp,
		Registry:    reg,
		RESTBaseURL: srv.URL,
		WSBaseURL:   wsURL,
		Creds: hyperliquid.Credentials{
			AgentPrivateKey: testPrivHex,
			AccountAddress:  testAccountAddr,
		},
		Universe: []spec.InstrumentID{
			{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"},
			{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "TSLA"},
		},
	}
	ports, err := hyperliquid.NewVenuePorts(cfg)
	if err != nil {
		t.Fatalf("NewVenuePorts: %v", err)
	}
	return ports.Exec.(*hyperliquid.Client), reg
}

func TestCredentialsAndConfigLoading(t *testing.T) {
	dir := t.TempDir()
	secPath := filepath.Join(dir, "secrets.env")
	payload := "HYPERLIQUID_PAPER_ACCT1_AGENT_PRIVATE_KEY=" + testPrivHex + "\nHYPERLIQUID_PAPER_ACCT1_ACCOUNT_ADDRESS=" + testAccountAddr + "\nHYPERLIQUID_PAPER_ACCT1_VAULT_ADDRESS=" + testVaultAddr + "\n"
	if err := os.WriteFile(secPath, []byte(payload), 0o600); err != nil {
		t.Fatalf("write secrets: %v", err)
	}
	store := secrets.LoadFrom([]string{secPath}, nil)
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "acct1"}
	cfg, err := hyperliquid.LoadConfigFromStore(store, realm, "", reg)
	if err != nil {
		t.Fatalf("LoadConfigFromStore: %v", err)
	}
	if strings.Contains(cfg.String(), "ac0974") || strings.Contains(cfg.GoString(), "ac0974") {
		t.Fatalf("secret leaked in config String/GoString: %s", cfg.String())
	}
	vb, err := cfg.Creds.VaultBytes()
	if err != nil || len(vb) != 20 || cfg.Creds.TradingAddress() != testVaultAddr {
		t.Fatalf("unexpected vault/trading address: %s err=%v", cfg.Creds.TradingAddress(), err)
	}
	restLive, _ := hyperliquid.DefaultRESTBaseURL(spec.EnvLive)
	wsPaper, _ := hyperliquid.DefaultWSBaseURL(spec.EnvPaper)
	if restLive != hyperliquid.RESTLive || wsPaper != hyperliquid.WSPaper {
		t.Fatalf("unexpected default URLs: %s %s", restLive, wsPaper)
	}
	if _, err := hyperliquid.DefaultRESTBaseURL(spec.EnvBacktest); err == nil {
		t.Fatalf("expected error for EnvBacktest REST URL")
	}
	badCfg := cfg
	badCfg.RESTBaseURL = "https://evil.example.com"
	if err := badCfg.ValidateAndNormalize(); err == nil {
		t.Fatalf("expected disallowed endpoint error")
	}
}

func TestMsgpackAndPhantomAgentSigning(t *testing.T) {
	ordRaw := hyperliquid.EncodeOrderAction([]hyperliquid.OrderWire{{
		Asset: 0, IsBuy: true, LimitPx: "50000", Size: "0.1",
		ReduceOnly: false, TIF: "Gtc", Cloid: "0x00000000000000000000000000000001",
	}})
	wantPrefix := []byte{0x83, 0xa4, 't', 'y', 'p', 'e', 0xa5, 'o', 'r', 'd', 'e', 'r'}
	if !bytes.HasPrefix(ordRaw, wantPrefix) {
		t.Fatalf("unexpected msgpack order prefix: %x", ordRaw[:min(len(ordRaw), 24)])
	}
	if !bytes.Contains(ordRaw, []byte{0xa8, 'g', 'r', 'o', 'u', 'p', 'i', 'n', 'g', 0xa2, 'n', 'a'}) {
		t.Fatalf("missing grouping=na in order msgpack: %x", ordRaw)
	}
	verifyActionSignature(t, spec.EnvPaper, ordRaw, nil, 1700000000001, 1700000010001)
	vaultBytes := make([]byte, 20)
	vaultBytes[19] = 0x22
	verifyActionSignature(t, spec.EnvLive, hyperliquid.EncodeScheduleCancelAction(1700000090000), vaultBytes, 1700000000002, 0)
	cancelCloid := hyperliquid.EncodeCancelByCloidAction([]hyperliquid.CancelByCloidWire{{Asset: 110001, Cloid: "0x00000000000000000000000000000009"}})
	cancelOID := hyperliquid.EncodeCancelByOIDAction([]hyperliquid.CancelByOIDWire{{Asset: 0, OID: 999}})
	if !bytes.Contains(cancelCloid, []byte("cancelByCloid")) || !bytes.Contains(cancelOID, []byte("cancels")) {
		t.Fatalf("unexpected cancel encodings")
	}
}

func verifyActionSignature(t *testing.T, env spec.Env, msgpack []byte, vault []byte, nonce, expires uint64) {
	t.Helper()
	req := hyperliquid.SignActionReq{Env: env, MsgpackAction: msgpack, Nonce: nonce, VaultBytes: vault, ExpiresAfterMs: expires}
	connID := hyperliquid.ConnectionID(req)
	manualConnID := computeReferenceConnID(msgpack, vault, nonce, expires)
	if connID != manualConnID {
		t.Fatalf("ConnectionID mismatch: got %x want %x", connID, manualConnID)
	}
	sig, digest, err := hyperliquid.SignL1Action(testPrivHex, req)
	if err != nil {
		t.Fatalf("SignL1Action: %v", err)
	}
	if sig.V != 27 && sig.V != 28 {
		t.Fatalf("invalid recovery id V=%d", sig.V)
	}
	rBytes, _ := hex.DecodeString(strings.TrimPrefix(sig.R, "0x"))
	sBytes, _ := hex.DecodeString(strings.TrimPrefix(sig.S, "0x"))
	compact := append([]byte{byte(sig.V)}, append(rBytes, sBytes...)...)
	pub, wasComp, err := ecdsa.RecoverCompact(compact, digest[:])
	if err != nil || wasComp {
		t.Fatalf("RecoverCompact failed: err=%v comp=%v", err, wasComp)
	}
	if addr := hyperliquid.AddressFromPubKey(pub); addr != testAgentAddr {
		t.Fatalf("recovered addr %s != %s", addr, testAgentAddr)
	}
	keyBytes, _ := hex.DecodeString(strings.TrimPrefix(testPrivHex, "0x"))
	priv := secp256k1.PrivKeyFromBytes(keyBytes)
	if hyperliquid.AddressFromPubKey(priv.PubKey()) != testAgentAddr {
		t.Fatalf("AddressFromPubKey mismatch")
	}
}

func computeReferenceConnID(msgpack, vault []byte, nonce, expires uint64) [32]byte {
	var raw []byte
	raw = append(raw, msgpack...)
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], nonce)
	raw = append(raw, b8[:]...)
	if len(vault) == 20 {
		raw = append(raw, 0x01)
		raw = append(raw, vault...)
	} else {
		raw = append(raw, 0x00)
	}
	if expires > 0 {
		raw = append(raw, 0x00)
		binary.BigEndian.PutUint64(b8[:], expires)
		raw = append(raw, b8[:]...)
	}
	h := sha3.NewLegacyKeccak256()
	_, _ = h.Write(raw)
	var out [32]byte
	_ = h.Sum(out[:0])
	return out
}

func mustDec(raw string) fixed.Int128 {
	v, err := fixed.ParseInt128(raw)
	if err != nil {
		panic(err)
	}
	return v
}

func TestQuantizeAndTickTable(t *testing.T) {
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	btcList, err := reg.ListingAt(spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}, "", time.Now().UnixMicro())
	if err != nil {
		t.Fatalf("ListingAt BTC: %v", err)
	}
	table := hyperliquid.BuildTickTable(5, false)
	if len(table) != len(btcList.TickTable) || table[0].TickSize != btcList.TickTable[0].TickSize || table[1].TickSize != btcList.TickTable[1].TickSize {
		t.Fatalf("BuildTickTable(5,false) mismatch vs listings.json: got %+v want %+v", table, btcList.TickTable)
	}
	buyPx, err := hyperliquid.FormatWirePrice(mustDec("12345.67"), 5, true, false)
	if err != nil || buyPx != "12346" {
		t.Fatalf("buy 5-sig-fig floor/tick got %q err=%v", buyPx, err)
	}
	sellPx, err := hyperliquid.FormatWirePrice(mustDec("12345.12"), 5, false, false)
	if err != nil || sellPx != "12345" {
		t.Fatalf("sell 5-sig-fig floor got %q err=%v", sellPx, err)
	}
	subDec, err := hyperliquid.FormatWirePrice(mustDec("1.23456"), 4, true, false)
	if err != nil || subDec != "1.24" {
		t.Fatalf("(6-4)=2 max decimals ceil got %q err=%v", subDec, err)
	}
	qpx, err := hyperliquid.QuantizeWirePrice(mustDec("100.0000"), 4, false, false)
	if err != nil || qpx.String() != "100" {
		t.Fatalf("QuantizeWirePrice got %s err=%v", qpx.String(), err)
	}
	sz, err := hyperliquid.FormatWireSize(mustDec("0.123459"), 5)
	if err != nil || sz != "0.12345" {
		t.Fatalf("FormatWireSize got %q err=%v", sz, err)
	}
}

func TestSubUnitQuantize5SigFig(t *testing.T) {
	buySub, err := hyperliquid.FormatWirePrice(mustDec("0.123456"), 0, true, false)
	if err != nil || buySub != "0.12346" {
		t.Fatalf("sub-1 buy 5-sig-fig got %q err=%v", buySub, err)
	}
	sellSub, err := hyperliquid.FormatWirePrice(mustDec("0.123456"), 0, false, false)
	if err != nil || sellSub != "0.12345" {
		t.Fatalf("sub-1 sell 5-sig-fig got %q err=%v", sellSub, err)
	}
	buyCent, err := hyperliquid.FormatWirePrice(mustDec("0.0123456"), 1, true, false)
	if err != nil || buyCent != "0.01235" {
		t.Fatalf("sub-0.1 szDecimals=1 buy got %q err=%v", buyCent, err)
	}
	buyCentSz0, err := hyperliquid.FormatWirePrice(mustDec("0.0123456"), 0, true, false)
	if err != nil || buyCentSz0 != "0.012346" {
		t.Fatalf("sub-0.1 szDecimals=0 buy got %q err=%v", buyCentSz0, err)
	}
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(body, &req)
		if req.Type == "perpDexs" {
			_, _ = w.Write([]byte(`[null]`))
			return
		}
		_, _ = w.Write([]byte(`[{"universe":[{"name":"DOGE","szDecimals":0,"maxLeverage":20}],"marginTables":[]},[{"markPx":"0.5001","funding":"0.0001"}]]`))
	})
	if _, err := c.FetchVenueMeta(context.Background(), nil); err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}
	doge := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "DOGE"}
	tx, err := c.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: "doge-mkt-1", InstrumentID: doge, Side: spec.SideBuy, OrderType: spec.OrderMarket,
		Qty: mustDec("100"), MarkPrice: mustDec("0.5001"), MaxSlippageBps: fixed.MustBps(50), Nonce: 10, ExpiresAfterMs: 20,
	})
	if err != nil {
		t.Fatalf("sub-1 OrderMarket PrepareAndSignOrder failed: %v", err)
	}
	if !bytes.Contains(tx.RawPayload, []byte(`"p":"0.50261"`)) {
		t.Fatalf("expected quantized market limitPx 0.50261 in %s", string(tx.RawPayload))
	}
}

func TestCloidRoundTripOpenOrdersAndFallback(t *testing.T) {
	origRuntimeID := "a1b2c3d4e5f60708090a0b0c0d0e0f10"
	wireCloid, err := execution.NormalizeCloid128(origRuntimeID)
	if err != nil {
		t.Fatalf("NormalizeCloid128: %v", err)
	}
	unmappedWire := "0x99999999999999999999999999999999"
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Type string `json:"type"`
			Dex  string `json:"dex"`
		}
		_ = json.Unmarshal(body, &req)
		switch req.Type {
		case "perpDexs":
			_, _ = w.Write([]byte(`[null]`))
		case "metaAndAssetCtxs":
			writeMockMetaInfo(w, body)
		case "frontendOpenOrders":
			_, _ = w.Write([]byte(`[{"coin":"BTC","side":"B","limitPx":"48000","sz":"0.1","origSz":"0.1","oid":9101,"timestamp":1700000000000,"cloid":"` + strings.ToUpper(wireCloid[:2]) + strings.ToUpper(wireCloid[2:]) + `"},{"coin":"BTC","side":"A","limitPx":"52000","sz":"0.1","origSz":"0.1","oid":9102,"timestamp":1700000000001,"cloid":"` + unmappedWire + `"}]`))
		case "orderStatus":
			_, _ = w.Write([]byte(`{"status":"order","order":{"order":{"coin":"BTC","side":"B","limitPx":"48000","sz":"0.1","origSz":"0.1","oid":9101,"cloid":"` + wireCloid + `","timestamp":1700000000000},"status":"open","statusTimestamp":1700000000100}}`))
		}
	})
	ctx := context.Background()
	if _, err := c.FetchVenueMeta(ctx, nil); err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}
	btc := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}
	tx, err := c.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: origRuntimeID, InstrumentID: btc, Side: spec.SideBuy, OrderType: spec.OrderLimit,
		TIF: spec.TIFGTC, Qty: mustDec("0.1"), LimitPrice: mustDec("48000"), Nonce: 100, ExpiresAfterMs: 200,
	})
	if err != nil || !bytes.Contains(tx.RawPayload, []byte(wireCloid)) {
		t.Fatalf("PrepareAndSignOrder failed or missing wire cloid: err=%v payload=%s", err, string(tx.RawPayload))
	}
	oo, err := c.QueryOpenOrders(ctx, nil)
	if err != nil || len(oo) != 2 {
		t.Fatalf("QueryOpenOrders got %+v err=%v", oo, err)
	}
	if oo[0].ClientOrderID != origRuntimeID || oo[1].ClientOrderID != unmappedWire {
		t.Fatalf("expected [origRuntimeID, unmappedWire], got [%q, %q]", oo[0].ClientOrderID, oo[1].ClientOrderID)
	}
	rep, err := c.QueryOrder(ctx, execution.QueryOrderReq{InstrumentID: btc, VenueOrderID: "9101"})
	if err != nil || rep.ClientOrderID != origRuntimeID {
		t.Fatalf("QueryOrder by VenueOrderID should recover origRuntimeID, got %q err=%v", rep.ClientOrderID, err)
	}
}

func TestOrderSignValidateAndBroadcast(t *testing.T) {
	var seenExchangeBody []byte
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/info" {
			writeMockMetaInfo(w, body)
			return
		}
		seenExchangeBody = body
		_, _ = w.Write([]byte(`{"status":"ok","response":{"type":"order","data":{"statuses":[{"resting":{"oid":4242}}]}}}`))
	})
	ctx := context.Background()
	if _, err := c.FetchVenueMeta(ctx, nil); err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}
	btc := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}
	verifyOrderRejections(t, c, btc)
	tx, err := c.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: "0x000000000000000000000000000000aa", InstrumentID: btc, Side: spec.SideBuy,
		OrderType: spec.OrderLimit, Qty: mustDec("0.01"), LimitPrice: mustDec("50000"),
		TIF: spec.TIFDay, Nonce: 1001, ExpiresAfterMs: 1061,
	})
	if err == nil {
		t.Fatalf("expected TIFDay rejection")
	}
	if !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("want ErrOrderRejected, got %v", err)
	}
	resp, err := c.SubmitOrder(ctx, execution.SubmitOrderReq{
		ClientOrderID: "ord-btc-1", InstrumentID: btc, Side: spec.SideBuy, OrderType: spec.OrderMarket,
		Qty: mustDec("0.01"), MarkPrice: mustDec("50000"), Nonce: 1002, ExpiresAfterMs: 1062,
	})
	if err != nil || resp.VenueOrderID != "4242" {
		t.Fatalf("SubmitOrder got %+v err=%v", resp, err)
	}
	if !bytes.Contains(seenExchangeBody, []byte(`"t":{"limit":{"tif":"Ioc"}}`)) {
		t.Fatalf("market order should map to Ioc limit wire: %s", string(seenExchangeBody))
	}
	cancelTx, err := c.PrepareAndSignCancel(execution.CancelOrderReq{InstrumentID: btc, VenueOrderID: "4242", Nonce: 1003})
	if err != nil {
		t.Fatalf("PrepareAndSignCancel: %v", err)
	}
	if _, err := c.BroadcastSigned(ctx, cancelTx); err != nil {
		t.Fatalf("BroadcastSigned cancel: %v", err)
	}
	schedTx, err := c.PrepareAndSignScheduleCancel(1004, 2000)
	if err != nil || len(schedTx.RawPayload) == 0 {
		t.Fatalf("PrepareAndSignScheduleCancel: %v", err)
	}
	_ = tx
}

func verifyOrderRejections(t *testing.T, c *hyperliquid.Client, btc spec.InstrumentID) {
	t.Helper()
	if _, err := c.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: "c1", InstrumentID: btc, Side: spec.SideBuy, OrderType: spec.OrderStopLimit,
		Qty: mustDec("0.01"), LimitPrice: mustDec("50000"), Nonce: 1, ExpiresAfterMs: 2,
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("expected OrderStopLimit rejection, got %v", err)
	}
	if _, err := c.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: "c2", InstrumentID: btc, Side: spec.SideBuy, OrderType: spec.OrderMarket,
		Qty: mustDec("0.01"), Nonce: 1, ExpiresAfterMs: 2,
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("expected zero MarkPrice rejection, got %v", err)
	}
	if _, err := c.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: "c3", InstrumentID: btc, Side: spec.SideBuy, OrderType: spec.OrderLimit,
		Qty: mustDec("0.01"), LimitPrice: mustDec("50000"),
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("expected zero nonce rejection, got %v", err)
	}
	if _, err := c.PrepareAndSignCancel(execution.CancelOrderReq{InstrumentID: btc, Nonce: 5}); !errors.Is(err, execution.ErrCancelRejected) {
		t.Fatalf("expected empty cancel ID rejection, got %v", err)
	}
	if err := c.CancelOrder(context.Background(), execution.CancelOrderReq{InstrumentID: btc}); err == nil {
		t.Fatalf("expected CancelOrder zero nonce error")
	}
}

func writeMockMetaInfo(w http.ResponseWriter, body []byte) {
	var req struct {
		Type string `json:"type"`
		Dex  string `json:"dex"`
	}
	_ = json.Unmarshal(body, &req)
	w.Header().Set("Date", time.UnixMilli(1700000000000).UTC().Format(http.TimeFormat))
	switch req.Type {
	case "perpDexs":
		_, _ = w.Write([]byte(`[null,{"name":"xyz"}]`))
	case "metaAndAssetCtxs":
		if req.Dex == "xyz" {
			_, _ = w.Write([]byte(`[{"universe":[{"name":"TSLA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true,"marginTableId":1}],"marginTables":[[1,{"description":"tsla","marginTiers":[{"lowerBound":"0","maxLeverage":10},{"lowerBound":"5000000","maxLeverage":5}]}]]},[{"markPx":"300.0","funding":"0.0001"}]]`))
			return
		}
		_, _ = w.Write([]byte(`[{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}],"marginTables":[]},[{"markPx":"50000","funding":"0.0001"}]]`))
	}
}

func TestServerTimeMetaHIP3AndReconcile(t *testing.T) {
	c, reg := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		writeMockMetaInfo(w, body)
	})
	ctx := context.Background()
	ts, err := c.ServerTimeMs(ctx)
	if err != nil || ts != 1700000000000 {
		t.Fatalf("ServerTimeMs got %d err=%v", ts, err)
	}
	snaps, err := c.FetchVenueMeta(ctx, nil)
	if err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}
	if err := execution.ReconcileLiveSpecs(snaps, reg, execution.SpecReconcileOpts{}); err != nil {
		t.Fatalf("ReconcileLiveSpecs L1+HIP-3: %v", err)
	}
	cErr, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Date"] = nil
		_, _ = w.Write([]byte(`[{},[]]`))
	})
	if _, err := cErr.ServerTimeMs(ctx); err == nil {
		t.Fatalf("expected error when remote Date and JSON time are both missing")
	}
}

func TestAccountLedgerAndOrderQueries(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		handleAccountLedgerInfo(w, body)
	})
	ctx := context.Background()
	acct, positions, err := c.QueryAccountState(ctx, nil)
	if err != nil {
		t.Fatalf("QueryAccountState: %v", err)
	}
	if acct.Cash[spec.AssetUSDC].String() != "900" {
		t.Fatalf("expected cross cash 900 (1000-100 unrealized, excluding xyz:NVDA isolated margin), got %s", acct.Cash[spec.AssetUSDC].String())
	}
	if len(positions) != 2 {
		t.Fatalf("expected 2 positions (BTC + TSLA), got %d", len(positions))
	}
	rep, err := c.QueryOrder(ctx, execution.QueryOrderReq{
		ClientOrderID: "0x000000000000000000000000000000ab",
		InstrumentID:  spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"},
		SubmittedAtUs: 1700000000000000,
	})
	if err != nil || rep.State != spec.StateFilled || len(rep.Fills) != 1 {
		t.Fatalf("QueryOrder unknownOid fallback failed: %+v err=%v", rep, err)
	}
	openOrders, err := c.QueryOpenOrders(ctx, nil)
	if err != nil || len(openOrders) != 1 {
		t.Fatalf("QueryOpenOrders got %d err=%v", len(openOrders), err)
	}
	unattr, err := c.QueryUnattributedOrders(ctx, 0, 1)
	if err != nil || len(unattr) != 0 {
		t.Fatalf("QueryUnattributedOrders got %+v err=%v", unattr, err)
	}
	events, err := c.QueryDowntimeLedgerEvents(ctx, 1699000000000000, 1700100000000000)
	if err != nil || len(events) != 5 {
		t.Fatalf("QueryDowntimeLedgerEvents want 5 events, got %d err=%v", len(events), err)
	}
}

func handleAccountLedgerInfo(w http.ResponseWriter, body []byte) {
	var req struct {
		Type string `json:"type"`
		Dex  string `json:"dex"`
	}
	_ = json.Unmarshal(body, &req)
	switch req.Type {
	case "perpDexs":
		_, _ = w.Write([]byte(`[null,{"name":"xyz"}]`))
	case "metaAndAssetCtxs":
		writeMockMetaInfo(w, body)
	case "clearinghouseState":
		if req.Dex == "xyz" {
			_, _ = w.Write([]byte(`{"crossMarginSummary":{"accountValue":"500"},"assetPositions":[{"position":{"coin":"xyz:TSLA","szi":"2","entryPx":"300","positionValue":"600","unrealizedPnl":"10","marginUsed":"60","leverage":{"type":"isolated","value":10}}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"crossMarginSummary":{"accountValue":"1000"},"assetPositions":[{"position":{"coin":"BTC","szi":"0.1","entryPx":"50000","positionValue":"5100","unrealizedPnl":"100","marginUsed":"125","leverage":{"type":"cross","value":40}}}]}`))
	case "orderStatus":
		_, _ = w.Write([]byte(`{"status":"unknownOid"}`))
	case "userFillsByTime":
		_, _ = w.Write([]byte(`[{"coin":"BTC","px":"50000","sz":"0.1","side":"B","time":1700000001000,"oid":777,"tid":888,"fee":"1.5","feeToken":"USDC","cloid":"0x000000000000000000000000000000ab"},{"coin":"BTC","px":"49000","sz":"0.05","side":"A","time":1700000002000,"oid":778,"tid":889,"fee":"0","feeToken":"USDC","liquidation":{"liquidatedUser":"0x1"}}]`))
	case "frontendOpenOrders":
		if req.Dex == "xyz" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`[{"coin":"BTC","side":"B","limitPx":"48000","sz":"0.1","origSz":"0.2","oid":9001,"timestamp":1700000000000,"cloid":"0x01"}]`))
	case "userFunding":
		_, _ = w.Write([]byte(`[{"time":1700000000000,"hash":"0xf1","delta":{"coin":"BTC","usdc":"-2.5","fundingRate":"0.0001"}}]`))
	case "userNonFundingLedgerUpdates":
		_, _ = w.Write([]byte(`[{"time":1700000003000,"hash":"0xl1","delta":{"type":"deposit","usdc":"500"}},{"time":1700000004000,"hash":"0xl2","delta":{"type":"withdraw","usdc":"100"}},{"time":1700000005000,"hash":"0xl3","delta":{"type":"isolatedTransfer","coin":"xyz:TSLA","usdc":"50"}}]`))
	}
}

func TestHIP3MultiDexAccountAndOpenOrders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(handleMultiDexInfo))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	reg := testHLRegistry(t, srv.URL, wsURL)
	tsla := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "TSLA"}
	nvda := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "NVDA"}
	c, err := hyperliquid.NewClient(hyperliquid.Config{
		Realm:           spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "acct1"},
		MarketType:      spec.MarketPerp,
		Registry:        reg,
		RESTBaseURL:     srv.URL,
		WSBaseURL:       wsURL,
		Creds:           hyperliquid.Credentials{AgentPrivateKey: testPrivHex, AccountAddress: testAccountAddr},
		Universe:        []spec.InstrumentID{tsla, nvda},
		DexByInstrument: map[spec.InstrumentID]string{tsla: "xyz", nvda: "flx"},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx := context.Background()
	bal, pos, err := c.QueryAccountState(ctx, nil)
	if err != nil {
		t.Fatalf("QueryAccountState: %v", err)
	}
	if bal.Marks[tsla].Price.String() != "300" || bal.Marks[nvda].Price.String() != "141" {
		t.Fatalf("marks mismatch: tsla=%s nvda=%s", bal.Marks[tsla].Price.String(), bal.Marks[nvda].Price.String())
	}
	if len(pos) != 2 || pos[0].InstrumentID != nvda && pos[1].InstrumentID != nvda {
		t.Fatalf("positions mismatch: %+v", pos)
	}
	for _, p := range pos {
		if (p.InstrumentID == tsla && p.SignedQty.String() != "2") || (p.InstrumentID == nvda && p.SignedQty.String() != "3") {
			t.Fatalf("picked wrong dex position: %+v", p)
		}
	}
	oo, err := c.QueryOpenOrders(ctx, nil)
	if err != nil || len(oo) != 2 {
		t.Fatalf("QueryOpenOrders got %+v err=%v", oo, err)
	}
	for _, o := range oo {
		if (o.InstrumentID == tsla && o.VenueOrderID != "101") || (o.InstrumentID == nvda && o.VenueOrderID != "202") {
			t.Fatalf("picked wrong dex open order: %+v", o)
		}
	}
}

func handleMultiDexInfo(w http.ResponseWriter, r *http.Request) {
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
		writeMultiDexMeta(w, req.Dex)
	case "clearinghouseState":
		writeMultiDexCH(w, req.Dex)
	case "frontendOpenOrders":
		writeMultiDexOpenOrders(w, req.Dex)
	}
}

func writeMultiDexMeta(w http.ResponseWriter, dex string) {
	switch dex {
	case "xyz":
		_, _ = w.Write([]byte(`[{"universe":[{"name":"xyz:TSLA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true},{"name":"xyz:NVDA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true}],"marginTables":[]},[{"markPx":"300","oraclePx":"300","funding":"0"},{"markPx":"140","oraclePx":"140","funding":"0"}]]`))
	case "flx":
		_, _ = w.Write([]byte(`[{"universe":[{"name":"flx:TSLA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true},{"name":"flx:NVDA","szDecimals":3,"maxLeverage":10,"onlyIsolated":true}],"marginTables":[]},[{"markPx":"301","oraclePx":"301","funding":"0"},{"markPx":"141","oraclePx":"141","funding":"0"}]]`))
	default:
		_, _ = w.Write([]byte(`[{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}],"marginTables":[]},[{"markPx":"50000","oraclePx":"50000","funding":"0"}]]`))
	}
}

func writeMultiDexCH(w http.ResponseWriter, dex string) {
	switch dex {
	case "xyz":
		_, _ = w.Write([]byte(`{"crossMarginSummary":{"accountValue":"500"},"assetPositions":[{"position":{"coin":"xyz:TSLA","szi":"2","entryPx":"300","unrealizedPnl":"0","marginUsed":"60","leverage":{"type":"isolated","value":10}}},{"position":{"coin":"xyz:NVDA","szi":"9","entryPx":"140","unrealizedPnl":"0","marginUsed":"90","leverage":{"type":"isolated","value":10}}}]}`))
	case "flx":
		_, _ = w.Write([]byte(`{"crossMarginSummary":{"accountValue":"500"},"assetPositions":[{"position":{"coin":"flx:TSLA","szi":"8","entryPx":"301","unrealizedPnl":"0","marginUsed":"80","leverage":{"type":"isolated","value":10}}},{"position":{"coin":"flx:NVDA","szi":"3","entryPx":"141","unrealizedPnl":"0","marginUsed":"42","leverage":{"type":"isolated","value":10}}}]}`))
	default:
		_, _ = w.Write([]byte(`{"crossMarginSummary":{"accountValue":"1000"},"assetPositions":[]}`))
	}
}

func writeMultiDexOpenOrders(w http.ResponseWriter, dex string) {
	switch dex {
	case "xyz":
		_, _ = w.Write([]byte(`[{"coin":"xyz:TSLA","side":"B","limitPx":"290","sz":"1","origSz":"1","oid":101,"timestamp":1700000000000,"cloid":"0x01"},{"coin":"xyz:NVDA","side":"B","limitPx":"130","sz":"1","origSz":"1","oid":102,"timestamp":1700000000000,"cloid":"0x02"}]`))
	case "flx":
		_, _ = w.Write([]byte(`[{"coin":"flx:TSLA","side":"B","limitPx":"291","sz":"1","origSz":"1","oid":201,"timestamp":1700000000000,"cloid":"0x03"},{"coin":"flx:NVDA","side":"B","limitPx":"131","sz":"1","origSz":"1","oid":202,"timestamp":1700000000000,"cloid":"0x04"}]`))
	default:
		_, _ = w.Write([]byte(`[]`))
	}
}
