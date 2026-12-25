package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

type wp5KISRow struct {
	date               timeline.Date
	open, high, low    int64
	rawClose, adjClose int64
	volume             int64
}

type wp5Market struct {
	t           *testing.T
	mu          sync.Mutex
	kisRows     map[string][]wp5KISRow
	fchartXML   map[string]string
	corpCodes   map[string]string
	filings     []opendart.ListItem
	docText     string
	chartCalls  map[string]int
	chartDelay  map[string]time.Duration
	kisMeta     map[string]wp5KISMeta
	bonusIssues map[string]string
}

type wp5KISMeta struct {
	market string
	status string
}

func newWP5Market(t *testing.T) *wp5Market {
	return &wp5Market{
		t:          t,
		kisRows:    make(map[string][]wp5KISRow),
		fchartXML:  make(map[string]string),
		corpCodes:  make(map[string]string),
		chartCalls: make(map[string]int),
		chartDelay: make(map[string]time.Duration),
		kisMeta:    make(map[string]wp5KISMeta),
		docText:    "<DOCUMENT><P>현금 공개매수가격 12,500원 공개매수예정수량 50,000주 응모주식수 전부를 매수 공개매수기간 2024.12.02 ~ 2024.12.31</P></DOCUMENT>",
	}
}

func (m *wp5Market) chartCallCount(sym string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chartCalls[sym]
}

func (m *wp5Market) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch r.URL.Path {
	case "/oauth2/tokenP":
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "wp5-token", "expires_in": 3600})
	case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
		sym := q.Get("FID_INPUT_ISCD")
		m.mu.Lock()
		m.chartCalls[sym]++
		delay := m.chartDelay[sym]
		rows := append([]wp5KISRow(nil), m.kisRows[sym]...)
		m.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		from, _ := timeline.ParseDate(q.Get("FID_INPUT_DATE_1"))
		to, _ := timeline.ParseDate(q.Get("FID_INPUT_DATE_2"))
		raw := q.Get("FID_ORG_ADJ_PRC") == "1"
		var out []map[string]string
		for i := len(rows) - 1; i >= 0; i-- {
			row := rows[i]
			if row.date.Before(from) || row.date.After(to) {
				continue
			}
			o, h, l, c := row.open, row.high, row.low, row.rawClose
			if !raw {
				o, h, l, c = row.adjClose, row.adjClose, row.adjClose, row.adjClose
			}
			out = append(out, map[string]string{
				"stck_bsop_date": row.date.Compact(),
				"stck_oprc":      fmt.Sprintf("%d", o),
				"stck_hgpr":      fmt.Sprintf("%d", h),
				"stck_lwpr":      fmt.Sprintf("%d", l),
				"stck_clpr":      fmt.Sprintf("%d", c),
				"acml_vol":       fmt.Sprintf("%d", row.volume),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output2": out})
	case "/uapi/domestic-stock/v1/quotations/inquire-price":
		meta, ok := m.kisMeta[q.Get("FID_INPUT_ISCD")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output": map[string]string{
			"rprs_mrkt_kor_name": meta.market, "iscd_stat_cls_code": meta.status, "stck_prpr": "10000",
		}})
	case "/sise.nhn":
		sym := q.Get("symbol")
		body, ok := m.fchartXML[sym]
		if !ok {
			body = "<chartdata symbol=\"" + sym + "\"></chartdata>"
		}
		_, _ = w.Write([]byte(body))
	case "/api/list.json":
		if q.Get("pblntf_ty") == "B" || len(m.filings) == 0 {
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})
			return
		}
		_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "000", PageNo: 1, PageCount: 100, TotalCount: len(m.filings), TotalPage: 1, List: m.filings})
	case "/api/document.xml":
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(makeMockZipXML(m.t, m.docText))
	case "/api/corpCode.xml":
		var buf bytes.Buffer
		buf.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?><result>")
		for sym, code := range m.corpCodes {
			buf.WriteString("<list><corp_code>" + code + "</corp_code><corp_name>WP5</corp_name><stock_code>" + sym + "</stock_code><modify_date>20240101</modify_date></list>")
		}
		buf.WriteString("</result>")
		_, _ = w.Write(makeRTZipBytes(m.t, "CORPCODE.xml", buf.Bytes()))
	case "/api/fricDecsn.json":
		for sym, recordDate := range m.bonusIssues {
			if q.Get("corp_code") == m.corpCodes[sym] {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "000", "message": "ok", "list": []map[string]string{{
					"rcept_no": "20240520000001", "rcept_dt": "20240520", "nstk_ostk_cnt": "1,000,000", "bfic_tisstk_ostk": "1,000,000",
					"nstk_asstd": recordDate, "nstk_ascnt_ps_ostk": "1", "bddd": "2024년 05월 20일",
				}}})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})
	case "/api/crDecsn.json", "/api/piicDecsn.json":
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})
	default:
		http.NotFound(w, r)
	}
}

func (m *wp5Market) start() *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	m.t.Cleanup(srv.Close)
	return srv
}

func wp5Env(t *testing.T, srv *httptest.Server, now time.Time) collectEnv {
	keys := map[string]string{
		"OPENDART_API_KEY":    "wp5-dart-key",
		"KIS_LIVE_APP_KEY":    "wp5-kis-key",
		"KIS_LIVE_APP_SECRET": "wp5-kis-secret",
	}
	return collectEnv{
		store:             secrets.LoadFrom(nil, func(k string) string { return keys[k] }),
		dartBaseURL:       srv.URL,
		kisBaseURL:        srv.URL,
		fchartBaseURL:     srv.URL,
		kisTokenCachePath: filepath.Join(t.TempDir(), "kis_token.json"),
		now:               func() time.Time { return now },
	}
}

func wp5KST(y int, mo time.Month, d, hh, mm int) time.Time {
	return time.Date(y, mo, d, hh, mm, 0, 0, time.FixedZone("KST", 9*3600))
}

func wp5Logger(buf *bytes.Buffer) *slog.Logger {
	if buf == nil {
		return slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	return slog.New(slog.NewJSONHandler(buf, nil))
}

func wp5FlatRows(from, to timeline.Date, px int64) []wp5KISRow {
	cal, _ := spec.CalendarByName("KRX")
	var rows []wp5KISRow
	for d := from; !d.After(to); d = d.AddDays(1) {
		if !cal.IsTradingDay(d) {
			continue
		}
		rows = append(rows, wp5KISRow{date: d, open: px, high: px + 100, low: px - 100, rawClose: px, adjClose: px, volume: 50_000})
	}
	return rows
}

func wp5Price(t *testing.T, won int64) fixed.Int128 {
	t.Helper()
	px, err := fixed.Int128FromInt(won)
	if err != nil {
		t.Fatal(err)
	}
	return px
}

func wp5Qty(t *testing.T, n int64) fixed.Int128 {
	return wp5Price(t, n)
}

func wp5Dual(t *testing.T, sym string, _ spec.Board, d timeline.Date, o, h, l, c, vol, adj int64) kis.DualDailyBar {
	t.Helper()
	flags := timeline.FactFlagBarVerifiedRaw
	if o == 0 || vol == 0 {
		flags = timeline.FactFlagBarHalted
	}
	return kis.DualDailyBar{
		Bar: timeline.BarPayload{
			Date: d, Symbol: sym, Open: wp5Price(t, o), High: wp5Price(t, h), Low: wp5Price(t, l),
			Close: wp5Price(t, c), Volume: wp5Price(t, vol), Flags: flags,
		},
		AdjClose: wp5Price(t, adj),
	}
}

func wp5WriteParquetManifest(t *testing.T, dir, split string, assetClass spec.AssetClass, barIV, hStart, hEnd string, interner spec.InstrumentInterner, facts []timeline.Fact) string {
	t.Helper()
	mfOut := filepath.Join(dir, "manifest.json")
	meta := parquet.WriteMeta{
		Split: split, BarInterval: barIV, AssetClass: assetClass,
		HoldoutStart: hStart, HoldoutEnd: hEnd, Interner: interner,
	}
	if _, err := commitParquetDataset(dir, mfOut, meta, facts); err != nil {
		t.Fatalf("commitParquetDataset: %v", err)
	}
	return mfOut
}

func wp5ReadManifestFacts(t *testing.T, manifestPath string) ([]timeline.Fact, forward.ManifestMeta) {
	t.Helper()
	fac := parquet.NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	it, meta, err := fac.Open(manifestPath, forward.RangeFilter{})
	if err != nil {
		t.Fatalf("open parquet manifest %s: %v", manifestPath, err)
	}
	defer func() { _ = it.Close() }()
	var out []timeline.Fact
	for f, ok := it.Next(); ok; f, ok = it.Next() {
		out = append(out, f)
	}
	if err := it.Err(); err != nil {
		t.Fatalf("iterate parquet manifest %s: %v", manifestPath, err)
	}
	return out, meta
}

func wp5BarDates(facts []timeline.Fact, interner spec.InstrumentInterner, sym string) []string {
	var out []string
	for _, f := range facts {
		if f.Kind != timeline.FactBar {
			continue
		}
		if id, ok := interner.InstrumentByKey(f.InstrumentKey); ok && id.NativeSymbol == sym {
			if b, ok := f.Bar(); ok {
				d := b.Date
				if d.IsZero() {
					d = timeline.DateFromKSTMicros(timeline.UtcMicros(f.TS.SourceAvailable))
				}
				out = append(out, d.ISO())
			}
		}
	}
	return out
}

func wp5DisclosureRceptNos(facts []timeline.Fact) []string {
	var out []string
	for _, f := range facts {
		if f.Kind != timeline.FactDisclosure {
			continue
		}
		if dm, ok := f.DisclosureMeta(); ok {
			out = append(out, dm.RceptNo)
		}
	}
	return out
}

func wp5CorpRecords(recs []reconciledCorpAction, kind timeline.CorpActionKind) []reconciledCorpAction {
	var out []reconciledCorpAction
	for _, r := range recs {
		if r.Payload.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

func wp5CorpActionFacts(facts []timeline.Fact, kind timeline.CorpActionKind) []timeline.Fact {
	var out []timeline.Fact
	for _, f := range facts {
		if f.Kind == timeline.FactCorpAction {
			if ca, ok := f.CorpActionData(); ok && ca.Kind == kind {
				out = append(out, f)
			}
		}
	}
	return out
}

func wp5EnsureNoFile(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("%s must not exist (err=%v)", p, err)
	}
}
