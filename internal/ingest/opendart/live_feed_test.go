package opendart

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var _ execution.FeedEventSource = (*LiveFeed)(nil)

func makeDocZip(t *testing.T, xmlBody string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("doc.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><DOC>` + xmlBody + `</DOC>`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeCorpCodesZip(t *testing.T, sym, corpCode, corpName string) []byte {
	t.Helper()
	xmlDoc := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><result><list><corp_code>%s</corp_code><corp_name>%s</corp_name><stock_code>%s</stock_code><modify_date>20260401</modify_date></list></result>`, corpCode, corpName, sym)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("CORPCODE.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(xmlDoc)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeFactDisclosureMeta(t *testing.T, f timeline.Fact) timeline.DisclosureMeta {
	t.Helper()
	if f.Kind != timeline.FactDisclosure {
		t.Fatalf("fact kind = %v, want FactDisclosure", f.Kind)
	}
	dm, ok := f.DisclosureMeta()
	if !ok {
		t.Fatal("missing DisclosureMeta")
	}
	raw, ok := f.DisclosureJSON()
	if !ok {
		t.Fatal("missing DisclosureJSON")
	}
	if _, err := codec.DecodeDisclosure(dm, raw); err != nil {
		t.Fatalf("DecodeDisclosure: %v", err)
	}
	return dm
}

func TestNewLiveFeedValidationAndDefaults(t *testing.T) {
	if _, err := NewLiveFeed(LiveFeedConfig{}); err == nil {
		t.Fatal("expected error for nil Client")
	}
	c := New("LIVE_TEST_KEY", "http://127.0.0.1:18080")
	if _, err := NewLiveFeed(LiveFeedConfig{Client: c, Symbols: []string{"BAD"}}); err == nil {
		t.Fatal("expected invalid symbol error")
	}
	if _, err := NewLiveFeed(LiveFeedConfig{Client: c, Boards: map[string]spec.Board{"005930": spec.Board("OTC")}}); err == nil {
		t.Fatal("expected invalid board error")
	}
	lf, err := NewLiveFeed(LiveFeedConfig{
		Client:      c,
		Symbols:     []string{"005930", "005930", "035420"},
		DetailTypes: []string{" D004 ", "", "D004", "B001"},
		Boards:      map[string]spec.Board{"005930": spec.BoardKOSPI},
	})
	if err != nil {
		t.Fatalf("NewLiveFeed: %v", err)
	}
	if lf.pollInterval != defaultLivePollInterval || lf.backfillDays != defaultLiveBackfillDays {
		t.Fatalf("unexpected defaults: poll=%v backfill=%d", lf.pollInterval, lf.backfillDays)
	}
	if len(lf.detailTypes) != 2 || lf.detailTypes[0] != "D004" || lf.detailTypes[1] != "B001" {
		t.Fatalf("detailTypes = %v", lf.detailTypes)
	}
	if len(lf.explicitSyms) != 2 || lf.explicitSyms[0] != "005930" || lf.explicitSyms[1] != "035420" {
		t.Fatalf("explicitSyms = %v", lf.explicitSyms)
	}
}

func TestLiveFeedStreamRetriesTransientDocLinksAmendDedupsAndEmitsCorpActions(t *testing.T) {
	const (
		r1 = "20260401000001"
		r2 = "20260401000002"
		r3 = "20260401000003"
	)
	tender1 := `공개매수신고서 현금 지급 매수가격 15,000원 매수예정수량 1,000,000주 발행주식총수의 25.5% 공개매수기간 2026년 4월 1일 ~ 2026년 4월 20일 결제일 2026년 4월 22일 응모주식수 전부를 매수합니다`
	tender2 := `공개매수신고서 현금 지급 매수가격 25,000원 매수예정수량 500,000주 발행주식총수의 20.0% 공개매수기간 2026년 4월 1일 ~ 2026년 4월 20일 결제일 2026년 4월 22일 응모주식수 전부를 매수합니다`
	amend1 := `정정신고(보고) 최초제출일 : 2026년 4월 1일 원공시 접수번호 ` + r1 + ` 공개매수신고서 현금 지급 매수가격 16,500원 매수예정수량 1,000,000주 발행주식총수의 25.5% 공개매수기간 2026년 4월 1일 ~ 2026년 4월 20일 결제일 2026년 4월 22일 응모주식수 전부를 매수합니다`

	var listPoll atomic.Int32
	var r2Hits atomic.Int32
	var mu sync.Mutex
	var detailSaw []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			if r.URL.Query().Get("pblntf_ty") == "B" {
				_, _ = w.Write([]byte(`{"status":"013"}`))
				return
			}
			mu.Lock()
			detailSaw = append(detailSaw, r.URL.Query().Get("pblntf_detail_ty"))
			mu.Unlock()
			n := listPoll.Add(1)
			items := []ListItem{
				{CorpCode: "00126380", CorpName: "테스트홀딩스", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "공개매수신고서", RceptNo: r1, FlrNm: "에이비씨", RceptDt: "20260401"},
				{CorpCode: "00258801", CorpName: "코스닥기업", StockCode: "035420", CorpCls: "K", Rm: "코", ReportNm: "공개매수신고서", RceptNo: r2, FlrNm: "디이에프", RceptDt: "20260401"},
				{CorpCode: "00999999", CorpName: "코넥스제외", StockCode: "123456", CorpCls: "N", Rm: "넥", ReportNm: "공개매수신고서", RceptNo: "20260401000009", FlrNm: "제외", RceptDt: "20260401"},
				{CorpCode: "00126380", CorpName: "테스트홀딩스", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "미등록참고서류", RceptNo: "20260401000010", FlrNm: "에이비씨", RceptDt: "20260401"},
			}
			if n >= 2 {
				items = append(items, ListItem{CorpCode: "00126380", CorpName: "테스트홀딩스", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "[기재정정]공개매수신고서", RceptNo: r3, FlrNm: "에이비씨", RceptDt: "20260401"})
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(ListResp{Status: "000", PageNo: 1, TotalPage: 1, TotalCount: len(items), List: items})
		case "/api/document.xml":
			switch r.URL.Query().Get("rcept_no") {
			case r1:
				_, _ = w.Write(makeDocZip(t, tender1))
			case r2:
				if r2Hits.Add(1) == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				_, _ = w.Write(makeDocZip(t, tender2))
			case r3:
				_, _ = w.Write(makeDocZip(t, amend1))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api/corpCode.xml":
			_, _ = w.Write(makeCorpCodesZip(t, "005930", "00126380", "테스트홀딩스"))
		case "/api/fricDecsn.json":
			if r.URL.Query().Get("corp_code") != "00126380" {
				_, _ = w.Write([]byte(`{"status":"013"}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"000","list":[{"rcept_no":"20260331000001","rcept_dt":"20260331","nstk_ostk_cnt":"100","bfic_tisstk_ostk":"100","nstk_asstd":"2026-04-02","nstk_ascnt_ps_ostk":"1","bddd":"2026-03-31"}]}`))
		case "/api/piicDecsn.json":
			if r.URL.Query().Get("corp_code") != "00126380" {
				_, _ = w.Write([]byte(`{"status":"013"}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"000","list":[{"rcept_no":"20260331000002","rcept_dt":"20260331","ic_mthn":"주주배정증자","nstk_ostk_cnt":"50","bfic_tisstk_ostk":"200","nstk_asstd":"2026-04-02","nstk_ascnt_ps_ostk":"0.25","dfn_issu_prc_ostk":"10000","bddd":"2026-03-31"}]}`))
		default:
			_, _ = w.Write([]byte(`{"status":"013"}`))
		}
	}))
	defer srv.Close()

	cacheDir := filepath.Join(t.TempDir(), "dart_cache")
	nowVal := time.Date(2026, 4, 1, 10, 5, 0, 0, time.FixedZone("KST", 9*3600))
	var pollSeq atomic.Int32
	lf, err := NewLiveFeed(LiveFeedConfig{
		Client:       New("LIVE_STREAM_KEY", srv.URL),
		CacheDir:     cacheDir,
		DetailTypes:  []string{"D004"},
		PollInterval: 15 * time.Millisecond,
		BackfillDays: 1,
		CorpActions:  true,
		NowFn: func() time.Time {
			k := pollSeq.Add(1)
			return nowVal.Add(time.Duration(k) * time.Second)
		},
	})
	if err != nil {
		t.Fatalf("NewLiveFeed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	evCh, errCh := lf.Stream(ctx)

	var gotEvents []execution.FeedEvent
	var gotErrors []error
	for len(gotEvents) < 5 {
		select {
		case ev, ok := <-evCh:
			if !ok {
				t.Fatalf("event channel closed early with %d events", len(gotEvents))
			}
			gotEvents = append(gotEvents, ev)
		case err, ok := <-errCh:
			if ok && err != nil {
				gotErrors = append(gotErrors, err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for stream events, got %d events and %d errors (%v)", len(gotEvents), len(gotErrors), gotErrors)
		}
	}
	cancel()
	for range evCh {
	}

	if len(gotErrors) == 0 {
		t.Fatal("expected transient HTTP 500 non-fatal error from first poll")
	}
	if _, statErr := os.Stat(filepath.Join(cacheDir, r1+".zip")); statErr != nil {
		t.Fatalf("expected cached zip for %s: %v", r1, statErr)
	}

	seenRcept := make(map[string]execution.FeedEvent)
	caCount := 0
	for _, ev := range gotEvents {
		switch ev.Fact.Kind {
		case timeline.FactDisclosure:
			dm := decodeFactDisclosureMeta(t, ev.Fact)
			seenRcept[dm.RceptNo] = ev
		case timeline.FactCorpAction:
			caCount++
			if ev.Fact.Flags&timeline.FactFlagCorpActionSettled != 0 {
				t.Fatalf("live corp action must be unflagged, got flags=%#x", ev.Fact.Flags)
			}
		}
	}
	if len(seenRcept) != 3 {
		t.Fatalf("expected 3 unique disclosures across retry+amend, got %d", len(seenRcept))
	}
	if seenRcept[r1].Board != spec.BoardKOSPI || seenRcept[r2].Board != spec.BoardKOSDAQ {
		t.Fatalf("unexpected boards: r1=%s r2=%s", seenRcept[r1].Board, seenRcept[r2].Board)
	}
	dm3 := decodeFactDisclosureMeta(t, seenRcept[r3].Fact)
	if dm3.Supersedes != r1 {
		t.Fatalf("amendment %s Supersedes = %q, want %q", r3, dm3.Supersedes, r1)
	}
	if caCount != 2 {
		t.Fatalf("expected 2 corp action events (split + rights), got %d", caCount)
	}
	mu.Lock()
	sawCopy := append([]string(nil), detailSaw...)
	mu.Unlock()
	if len(sawCopy) == 0 || sawCopy[0] != "D004" {
		t.Fatalf("expected detail type D004 query param, got %v", sawCopy)
	}
}

func TestLiveFeedBackfillRangeWatermarksDedupAndTimeBounds(t *testing.T) {
	const (
		r1 = "20260401000001"
		r2 = "20260401000002"
		r3 = "20260402000003"
	)
	tender1 := `공개매수신고서 현금 지급 매수가격 15,000원 매수예정수량 1,000,000주 발행주식총수의 25.5% 공개매수기간 2026년 4월 1일 ~ 2026년 4월 20일 결제일 2026년 4월 22일 응모주식수 전부를 매수합니다`
	amend1 := `정정신고(보고) 최초제출일 : 2026년 4월 1일 원공시 접수번호 ` + r1 + ` 공개매수신고서 현금 지급 매수가격 16,000원 매수예정수량 1,000,000주 발행주식총수의 25.5% 공개매수기간 2026년 4월 1일 ~ 2026년 4월 20일 결제일 2026년 4월 22일 응모주식수 전부를 매수합니다`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			_ = json.NewEncoder(w).Encode(ListResp{
				Status: "000", PageNo: 1, TotalPage: 1, TotalCount: 3,
				List: []ListItem{
					{CorpCode: "00126380", CorpName: "테스트", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "공개매수신고서", RceptNo: r1, FlrNm: "갑", RceptDt: "20260401"},
					{CorpCode: "00126380", CorpName: "테스트", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "[기재정정]공개매수신고서", RceptNo: r2, FlrNm: "갑", RceptDt: "20260401"},
					{CorpCode: "00126380", CorpName: "테스트", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "공개매수신고서", RceptNo: r3, FlrNm: "을", RceptDt: "20260402"},
				},
			})
		case "/api/document.xml":
			switch r.URL.Query().Get("rcept_no") {
			case r1:
				_, _ = w.Write(makeDocZip(t, tender1))
			case r2:
				_, _ = w.Write(makeDocZip(t, amend1))
			case r3:
				_, _ = w.Write(makeDocZip(t, tender1))
			}
		default:
			_, _ = w.Write([]byte(`{"status":"013"}`))
		}
	}))
	defer srv.Close()

	lf, err := NewLiveFeed(LiveFeedConfig{
		Client:       New("LIVE_BF_KEY", srv.URL),
		Symbols:      []string{"005930"},
		Boards:       map[string]spec.Board{"005930": spec.BoardKOSPI},
		BackfillDays: 2,
		NowFn:        func() time.Time { return time.Date(2026, 4, 1, 18, 0, 0, 0, time.FixedZone("KST", 9*3600)) },
	})
	if err != nil {
		t.Fatal(err)
	}

	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	toUs := cal.DayStartMicros(timeline.MakeDate(2026, time.April, 2)) - 1
	id := krxBoardInstrumentID(spec.BoardKOSPI, "005930")
	fromMap := map[spec.InstrumentID]map[timeline.FactKind]int64{
		id: {timeline.FactBar: toUs},
	}

	evs, err := lf.BackfillRange(context.Background(), fromMap, toUs)
	if err != nil {
		t.Fatalf("BackfillRange: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 backfill events on 2026-04-01 (r3 filtered by toUs), got %d", len(evs))
	}
	if evs[0].Fact.TS.SourceAvailable >= evs[1].Fact.TS.SourceAvailable {
		t.Fatalf("same-day disclosures must have strictly increasing SourceAvailable: %d >= %d", evs[0].Fact.TS.SourceAvailable, evs[1].Fact.TS.SourceAvailable)
	}
	dm2 := decodeFactDisclosureMeta(t, evs[1].Fact)
	if dm2.Supersedes != r1 {
		t.Fatalf("backfill amendment Supersedes = %q, want %q", dm2.Supersedes, r1)
	}

	fromWithDisc := map[spec.InstrumentID]map[timeline.FactKind]int64{
		id: {timeline.FactDisclosure: evs[1].Fact.TS.SourceAvailable},
	}
	lf2, err := NewLiveFeed(LiveFeedConfig{
		Client:       New("LIVE_BF_KEY", srv.URL),
		Symbols:      []string{"005930"},
		Boards:       map[string]spec.Board{"005930": spec.BoardKOSPI},
		BackfillDays: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	evs2, err := lf2.BackfillRange(context.Background(), fromWithDisc, toUs)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs2) != 1 || evs2[0].Fact.TS.SourceAvailable != evs[1].Fact.TS.SourceAvailable {
		t.Fatalf("expected 1 equal-watermark event for downstream SeenDiscriminators dedup, got %d", len(evs2))
	}
	fromAfterDisc := map[spec.InstrumentID]map[timeline.FactKind]int64{
		id: {timeline.FactDisclosure: evs[1].Fact.TS.SourceAvailable + 1},
	}
	lf3, err := NewLiveFeed(LiveFeedConfig{
		Client:       New("LIVE_BF_KEY", srv.URL),
		Symbols:      []string{"005930"},
		Boards:       map[string]spec.Board{"005930": spec.BoardKOSPI},
		BackfillDays: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	evs3, err := lf3.BackfillRange(context.Background(), fromAfterDisc, toUs)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs3) != 0 {
		t.Fatalf("expected 0 events strictly before FactDisclosure watermark, got %d", len(evs3))
	}
}

func TestToTimelineCorpActionPayloadCoversSplitRightsAndDelist(t *testing.T) {
	id := krxBoardInstrumentID(spec.BoardKOSPI, "005930")
	px, err := fixed.Int128FromInt(1000)
	if err != nil {
		t.Fatal(err)
	}
	delistPayload, ok := toTimelineCorpActionPayload(id, "005930", CorpActionEvent{
		Kind:         ActionDelist,
		CashPerShare: px,
	})
	if !ok || delistPayload.Kind != timeline.CorpActionDelist || delistPayload.CashPerShare != px {
		t.Fatalf("unexpected delist payload: ok=%v payload=%+v", ok, delistPayload)
	}
	if _, badSplit := toTimelineCorpActionPayload(id, "005930", CorpActionEvent{Kind: ActionSplit, Num: 0, Den: 1}); badSplit {
		t.Fatal("expected zero-num split to be rejected")
	}
	if _, badRights := toTimelineCorpActionPayload(id, "005930", CorpActionEvent{Kind: ActionRightsIssue, Num: 1, Den: 0}); badRights {
		t.Fatal("expected zero-den rights to be rejected")
	}
	if _, unknown := toTimelineCorpActionPayload(id, "005930", CorpActionEvent{Kind: CorpActionKind(99)}); unknown {
		t.Fatal("expected unknown kind to be rejected")
	}
}

func TestLiveFeedPlainTextNoCacheDirAndCancelContext(t *testing.T) {
	const r1 = "20260401000005"
	tender1 := `공개매수신고서 현금 지급 매수가격 12,000원 매수예정수량 200,000주 발행주식총수의 10.0% 공개매수기간 2026년 4월 1일 ~ 2026년 4월 15일 결제일 2026년 4월 17일 응모주식수 전부를 매수합니다`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			_ = json.NewEncoder(w).Encode(ListResp{
				Status: "000", PageNo: 1, TotalPage: 1, TotalCount: 1,
				List: []ListItem{
					{CorpCode: "00126380", CorpName: "테스트", StockCode: "005930", CorpCls: "Y", Rm: "유", ReportNm: "공개매수신고서", RceptNo: r1, FlrNm: "갑", RceptDt: "20260401"},
				},
			})
		case "/api/document.xml":
			_, _ = w.Write(makeDocZip(t, tender1))
		default:
			_, _ = w.Write([]byte(`{"status":"013"}`))
		}
	}))
	defer srv.Close()

	lf, err := NewLiveFeed(LiveFeedConfig{
		Client:       New("LIVE_PLAIN_KEY", srv.URL),
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	evCh, errCh := lf.Stream(ctx)
	select {
	case ev := <-evCh:
		dm := decodeFactDisclosureMeta(t, ev.Fact)
		if dm.RceptNo != r1 {
			t.Fatalf("got rceptNo=%s, want %s", dm.RceptNo, r1)
		}
	case err := <-errCh:
		t.Fatalf("unexpected error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for Stream event without CacheDir")
	}
	cancel()
	for range evCh {
	}
}
