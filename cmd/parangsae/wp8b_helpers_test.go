package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8bOrderMode uint8

const (
	wp8bOrderAck wp8bOrderMode = iota
	wp8bOrderNumericReject
	wp8bOrderHTTP500
)

type wp8bVenue struct {
	srv         *httptest.Server
	mu          sync.Mutex
	cashWon     int64
	positions   map[string]int64
	spotWon     map[string]int64
	upperWon    map[string]int64
	orderMode   wp8bOrderMode
	orderPosts  []map[string]string
	cancelPost  int
	ccldRows    []map[string]string
	ccldCalls   int
	ccldFail    bool
	odnoSeq     int
	dartItems   []opendart.ListItem
	dartOnlyBg  string
	dartBgnSeen []string
	dartRange   bool
	dartFail    bool
	dartQueries []wp8bListQuery
	zips        map[string][]byte
}

type wp8bListQuery struct {
	bgn      string
	end      string
	detailTy string
}

func newWP8bVenue(t *testing.T, cashWon int64) *wp8bVenue {
	t.Helper()
	v := &wp8bVenue{
		cashWon:   cashWon,
		positions: make(map[string]int64),
		spotWon:   map[string]int64{"005930": 60_000},
		upperWon:  make(map[string]int64),
		zips:      make(map[string][]byte),
	}
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(v.srv.Close)
	return v
}

func (v *wp8bVenue) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/oauth2/tokenP":
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "wp8b-token", "expires_in": 3600})
	case "/uapi/domestic-stock/v1/trading/inquire-balance":
		v.mu.Lock()
		cash := fmt.Sprintf("%d", v.cashWon)
		syms := make([]string, 0, len(v.positions))
		for sym, q := range v.positions {
			if q > 0 {
				syms = append(syms, sym)
			}
		}
		sort.Strings(syms)
		rows := make([]map[string]string, 0, len(syms))
		for _, sym := range syms {
			rows = append(rows, map[string]string{"pdno": sym, "hldg_qty": fmt.Sprintf("%d", v.positions[sym])})
		}
		v.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"rt_cd":   "0",
			"msg1":    "OK",
			"output1": rows,
			"output2": []map[string]string{{"dnca_tot_amt": cash, "prvs_rcdl_excc_amt": cash}},
		})
	case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
		v.mu.Lock()
		v.ccldCalls++
		if v.ccldFail {
			v.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"","msg1":"internal"}`))
			return
		}
		rows := make([]map[string]string, 0, len(v.ccldRows))
		for _, row := range v.ccldRows {
			cp := make(map[string]string, len(row))
			for k, val := range row {
				cp[k] = val
			}
			rows = append(rows, cp)
		}
		v.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "msg1": "OK", "output1": rows})
	case "/uapi/domestic-stock/v1/quotations/inquire-price":
		sym := r.URL.Query().Get("FID_INPUT_ISCD")
		v.mu.Lock()
		px, ok := v.spotWon[sym]
		upper := v.upperWon[sym]
		v.mu.Unlock()
		if !ok {
			px = 60_000
		}
		if upper == 0 {
			upper = px * 13 / 10
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"rt_cd": "0",
			"msg1":  "OK",
			"output": map[string]string{"rprs_mrkt_kor_name": "KOSPI", "iscd_stat_cls_code": "51", "stck_prpr": fmt.Sprintf("%d", px),
				"stck_mxpr": fmt.Sprintf("%d", upper), "stck_llam": fmt.Sprintf("%d", px*7/10), "acml_vol": "1000000"},
		})
	case "/uapi/domestic-stock/v1/trading/order-cash":
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]string
		_ = json.Unmarshal(raw, &payload)
		side := "02"
		if tr := r.Header.Get("tr_id"); tr == "VTTC0801U" || tr == "TTTC0801U" {
			side = "01"
		}
		if payload == nil {
			payload = map[string]string{}
		}
		payload["wp8b_side"] = side
		v.mu.Lock()
		v.orderPosts = append(v.orderPosts, payload)
		mode := v.orderMode
		var odno string
		if mode == wp8bOrderAck {
			v.odnoSeq++
			odno = fmt.Sprintf("%07d", v.odnoSeq)
			v.ccldRows = append(v.ccldRows, map[string]string{
				"ord_gno_brno":    "91252",
				"odno":            odno,
				"pdno":            payload["PDNO"],
				"sll_buy_dvsn_cd": side,
				"ord_qty":         payload["ORD_QTY"],
				"tot_ccld_qty":    "0",
				"rmn_qty":         payload["ORD_QTY"],
				"cncl_yn":         "N",
				"avg_prvs":        "0",
			})
		}
		v.mu.Unlock()
		switch mode {
		case wp8bOrderNumericReject:
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "1", "msg_cd": "40580000", "msg1": "synthetic numeric order reject"})
		case wp8bOrderHTTP500:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"","msg1":"internal"}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd":  "0",
				"msg1":   "OK",
				"output": map[string]string{"KRX_FWDG_ORD_ORGNO": "91252", "ODNO": odno},
			})
		}
	case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]string
		_ = json.Unmarshal(raw, &payload)
		v.mu.Lock()
		for _, row := range v.ccldRows {
			if row["odno"] == payload["ORGN_ODNO"] {
				row["rmn_qty"] = "0"
				row["cncl_yn"] = "Y"
			}
		}
		v.cancelPost++
		v.odnoSeq++
		odno := fmt.Sprintf("%07d", v.odnoSeq)
		v.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "msg1": "OK", "output": map[string]string{"KRX_FWDG_ORD_ORGNO": "91252", "ODNO": odno}})
	case "/api/list.json":
		bgn := r.URL.Query().Get("bgn_de")
		end := r.URL.Query().Get("end_de")
		v.mu.Lock()
		v.dartBgnSeen = append(v.dartBgnSeen, bgn)
		v.dartQueries = append(v.dartQueries, wp8bListQuery{bgn: bgn, end: end, detailTy: r.URL.Query().Get("pblntf_detail_ty")})
		items := append([]opendart.ListItem(nil), v.dartItems...)
		only := v.dartOnlyBg
		byRange := v.dartRange
		fail := v.dartFail
		v.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if byRange {
			inRange := items[:0]
			for _, it := range items {
				if it.RceptDt >= bgn && it.RceptDt <= end {
					inRange = append(inRange, it)
				}
			}
			items = inRange
		}
		if len(items) == 0 || (only != "" && bgn != only) {
			_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "013", Message: "no data"})
			return
		}
		_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "000", PageNo: 1, PageCount: 100, TotalCount: len(items), TotalPage: 1, List: items})
	case "/api/document.xml":
		rc := r.URL.Query().Get("rcept_no")
		v.mu.Lock()
		zb, ok := v.zips[rc]
		v.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zb)
	default:
		http.NotFound(w, r)
	}
}

func (v *wp8bVenue) orderPostCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.orderPosts)
}

func (v *wp8bVenue) setOrderMode(m wp8bOrderMode) {
	v.mu.Lock()
	v.orderMode = m
	v.mu.Unlock()
}

func (v *wp8bVenue) fillOrder(odno string, totQty, totAmtWon, avgWon int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, row := range v.ccldRows {
		if row["odno"] != odno {
			continue
		}
		var ordQty int64
		_, _ = fmt.Sscanf(row["ord_qty"], "%d", &ordQty)
		row["tot_ccld_qty"] = fmt.Sprintf("%d", totQty)
		row["tot_ccld_amt"] = fmt.Sprintf("%d", totAmtWon)
		row["rmn_qty"] = fmt.Sprintf("%d", ordQty-totQty)
		row["avg_prvs"] = fmt.Sprintf("%d", avgWon)
	}
}

func (v *wp8bVenue) expireUnfilledAtClose() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, row := range v.ccldRows {
		if row["cncl_yn"] == "N" && row["rmn_qty"] != "0" {
			row["rmn_qty"] = "0"
			row["cncl_yn"] = "Y"
		}
	}
}

func (v *wp8bVenue) setAccount(cashWon int64, positions map[string]int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.cashWon = cashWon
	v.positions = make(map[string]int64, len(positions))
	for k, q := range positions {
		v.positions[k] = q
	}
}

func (v *wp8bVenue) setDartByRange(items []opendart.ListItem) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.dartItems = append([]opendart.ListItem(nil), items...)
	v.dartOnlyBg = ""
	v.dartRange = true
}

func (v *wp8bVenue) setDartFail(fail bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.dartFail = fail
}

func (v *wp8bVenue) listQueries() []wp8bListQuery {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]wp8bListQuery(nil), v.dartQueries...)
}

func (v *wp8bVenue) setSpot(sym string, won int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.spotWon[sym] = won
}

func (v *wp8bVenue) buyPosts() []map[string]string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []map[string]string
	for _, p := range v.orderPosts {
		if p["wp8b_side"] == "02" {
			out = append(out, p)
		}
	}
	return out
}

func (v *wp8bVenue) setDart(items []opendart.ListItem, onlyBgn string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.dartItems = append([]opendart.ListItem(nil), items...)
	v.dartOnlyBg = onlyBgn
}

func wp8bKST(d timeline.Date, hh, mm, ss int) time.Time {
	us := int64(d.KSTDayStartMicros()) + int64(hh*3600+mm*60+ss)*1_000_000
	return time.UnixMicro(us)
}

func wp8bDiscardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func wp8bRun(t *testing.T, args []string) (int, string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	rc := run(args)
	os.Stdout = old
	_ = f.Close()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return rc, string(b)
}

func wp8bWALKinds(t *testing.T, path string) []string {
	t.Helper()
	w, err := execution.OpenWAL(path)
	if err != nil {
		t.Fatalf("reopen WAL %s: %v", path, err)
	}
	defer func() { _ = w.Close() }()
	var out []string
	for _, rec := range w.Records() {
		out = append(out, fmt.Sprintf("%s/%s/sent=%v/cid=%s", rec.Kind, rec.State, rec.Sent, rec.ClientOrderID))
	}
	return out
}

func wp8bHasWAL(kinds []string, prefix string) bool {
	for _, k := range kinds {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

type wp8bStaticPort struct {
	cash fixed.Cash
}

func (p *wp8bStaticPort) Mode() execution.Mode { return execution.ModePaper }

func (p *wp8bStaticPort) FetchSymbolMeta(_ context.Context, sym string) (kis.SymbolMeta, error) {
	return kis.SymbolMeta{Symbol: sym, Market: instrument.MarketKRXKOSPI, StatusCode: "51"}, nil
}

func (p *wp8bStaticPort) FetchCurrentPrice(_ context.Context, _ string) (fixed.Price, error) {
	return fixed.PriceFromInt(60_000)
}

func (p *wp8bStaticPort) FetchSessionQuote(ctx context.Context, sym string) (kis.SessionQuote, error) {
	return fakeSessionQuote(ctx, p, sym)
}

type spotSource interface {
	FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error)
}

func fakeSessionQuote(ctx context.Context, spots spotSource, symbol string) (kis.SessionQuote, error) {
	price, err := spots.FetchCurrentPrice(ctx, symbol)
	if err != nil {
		return kis.SessionQuote{}, err
	}
	upper, err := fixed.PriceFromInt(price.Ticks() * 13 / 10 / fixed.Scale)
	if err != nil {
		return kis.SessionQuote{}, err
	}
	return kis.SessionQuote{Symbol: symbol, Price: price, UpperLimit: upper, LowerLimit: price, StatusCode: "51"}, nil
}

func (p *wp8bStaticPort) SubmitOrder(_ context.Context, _ execution.OrderRequest) (execution.OrderReport, error) {
	return execution.OrderReport{}, execution.ErrOrderRejected
}

func (p *wp8bStaticPort) CancelOrder(_ context.Context, _ execution.CancelRequest) (execution.OrderReport, error) {
	return execution.OrderReport{}, execution.ErrCancelDenied
}

func (p *wp8bStaticPort) QueryOrder(_ context.Context, _ execution.QueryOrderRequest) (execution.OrderReport, error) {
	return execution.OrderReport{}, execution.ErrOrderNotFound
}

func (p *wp8bStaticPort) FetchAccountState(_ context.Context) (execution.AccountState, error) {
	return execution.AccountState{Cash: p.cash, SettledT2Cash: p.cash, HasSettledT2Cash: true, Positions: map[string]fixed.Qty{}}, nil
}
