package opendart

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

func TestPureGoCP949DecodeMatchesKoreanDisclosures(t *testing.T) {
	cp949Bytes := []byte{
		0xB0, 0xF8, 0xB0, 0xB3, 0xB8, 0xC5, 0xBC, 0xF6, 0xBD, 0xC5, 0xB0, 0xED, 0xBC, 0xAD,
	}
	got := DecodeCP949(cp949Bytes)
	if got != "공개매수신고서" {
		t.Fatalf("CP949 decode got %q want %q", got, "공개매수신고서")
	}
	xml := append([]byte(`<?xml version="1.0" encoding="euc-kr"?><DOC><TITLE>`), cp949Bytes...)
	xml = append(xml, []byte(`</TITLE></DOC>`)...)
	txt := NormalizeXMLToText(xml)
	if txt != "공개매수신고서" {
		t.Fatalf("NormalizeXMLToText got %q", txt)
	}
}

func TestClientScrubsKeyAndParsesList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("last_reprt_at") != "N" {
			t.Errorf("expected last_reprt_at=N, got %q", r.URL.Query().Get("last_reprt_at"))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"000","message":"정상","page_no":1,"total_page":1,"total_count":1,"list":[{"rcept_no":"20240101000001","stock_code":"005930","report_nm":"공개매수신고서","rcept_dt":"20240101"}]}`))
	}))
	defer srv.Close()
	c := New("SECRET_KEY_XYZ", srv.URL)
	resp, err := c.FetchListPage(context.Background(), "20240101", "20241231", "D004", 1)
	if err != nil {
		t.Fatalf("FetchListPage error: %v", err)
	}
	if len(resp.List) != 1 || resp.List[0].StockCode != "005930" {
		t.Fatalf("unexpected list: %+v", resp.List)
	}
	scrubbed := c.scrub(http.ErrHandlerTimeout)
	if strings.Contains(scrubbed.Error(), "SECRET_KEY_XYZ") {
		t.Fatalf("key leaked")
	}
	if !errors.Is(scrubbed, http.ErrHandlerTimeout) {
		t.Fatalf("expected scrubbed error to preserve errors.Is(http.ErrHandlerTimeout)")
	}
}

func TestLoadKeyFromStoreAndNoLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for _, rel := range []string{
		filepath.Join(".config", "parangsae", "opendart.key"),
		filepath.Join(".config", "kr-event", "opendart.key"),
	} {
		legacy := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacy, []byte("legacy-opendart-key\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	envPath := filepath.Join(dir, "secrets.env")
	if err := os.WriteFile(envPath, []byte("DART_API_KEY=dart-test-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{envPath}, nil)
	k, err := LoadKeyFromStore(store)
	if err != nil || k != "dart-test-secret" {
		t.Fatalf("LoadKeyFromStore failed: k=%q err=%v", k, err)
	}
	status := CredentialStatus(store)
	if len(status) != 1 || !status[0].Present || status[0].MatchedName != "DART_API_KEY" {
		t.Fatalf("unexpected credential status: %+v", status)
	}
	emptyStore := secrets.LoadFrom([]string{filepath.Join(dir, "missing.env")}, func(string) string { return "" })
	_, err = LoadKeyFromStore(emptyStore)
	if err == nil || !strings.Contains(err.Error(), "OPENDART_API_KEY") || strings.Contains(err.Error(), "dart-test-secret") {
		t.Fatalf("unexpected missing key error: %v", err)
	}

	widePath := filepath.Join(dir, "wide.env")
	if err := os.WriteFile(widePath, []byte("DART_API_KEY=wide-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(widePath, 0o644); err != nil {
		t.Fatal(err)
	}
	wideStore := secrets.LoadFrom([]string{widePath}, nil)
	if _, err := LoadKeyFromStore(wideStore); !errors.Is(err, secrets.ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions on 0644 file, got %v", err)
	}
}

func TestFetchListStatusHandlingAndRangeChunking(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		bgn := r.URL.Query().Get("bgn_de")
		end := r.URL.Query().Get("end_de")
		if bgn == "20240101" && end == "20240329" {
			_, _ = w.Write([]byte(`{"status":"000","message":"정상","page_no":1,"total_page":1,"total_count":1,"list":[{"rcept_no":"R1","stock_code":"005930","report_nm":"공개매수신고서","rcept_dt":"20240201"}]}`))
			return
		}
		if bgn == "20240330" && end == "20240626" {
			_, _ = w.Write([]byte(`{"status":"000","message":"정상","page_no":1,"total_page":1,"total_count":2,"list":[{"rcept_no":"R1","stock_code":"005930","report_nm":"공개매수신고서","rcept_dt":"20240201"},{"rcept_no":"R2","stock_code":"000660","report_nm":"공개매수신고서","rcept_dt":"20240415"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"013","message":"조회된 데이타가 없습니다."}`))
	}))
	defer srv.Close()

	c := New("SECRET_KEY_ABC", srv.URL)
	items, err := c.FetchListRange(
		context.Background(),
		timeline.MakeDate(2024, time.January, 1),
		timeline.MakeDate(2024, time.December, 31),
		"D004",
	)
	if err != nil {
		t.Fatalf("FetchListRange error: %v", err)
	}
	if calls < 5 {
		t.Fatalf("expected >= 5 <=89-day chunks for 1 year, got %d", calls)
	}
	if len(items) != 2 || items[0].RceptNo != "R1" || items[1].RceptNo != "R2" {
		t.Fatalf("unexpected deduped items: %+v", items)
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"010","message":"등록되지 않은 키 SECRET_KEY_ABC"}`))
	}))
	defer errSrv.Close()
	cErr := New("SECRET_KEY_ABC", errSrv.URL)
	_, err = cErr.FetchListPage(context.Background(), "20240101", "20240201", "D004", 1)
	if err == nil || !strings.Contains(err.Error(), "status=010") || strings.Contains(err.Error(), "SECRET_KEY_ABC") {
		t.Fatalf("unexpected opendart error handling: %v", err)
	}
}

func makeSingleEntryZipBytes(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestValidateRceptNoBlocksPathTraversalAndCachesValidZip(t *testing.T) {
	if err := ValidateCorpCode("00126380"); err != nil {
		t.Fatalf("valid corp_code rejected: %v", err)
	}
	if err := ValidateCorpCode("126380"); !errors.Is(err, ErrInvalidCorpCode) {
		t.Fatalf("expected ErrInvalidCorpCode, got %v", err)
	}
	if err := ValidateKRXSymbol("00593K"); err != nil {
		t.Fatalf("valid alphanumeric KRX symbol rejected: %v", err)
	}
	if err := ValidateKRXSymbol("00593k"); !errors.Is(err, ErrInvalidKRXSymbol) {
		t.Fatalf("expected ErrInvalidKRXSymbol, got %v", err)
	}

	hits := 0
	zipData := makeSingleEntryZipBytes(t, "20240304000123.xml", []byte(`<DOC><P>공개매수신고서 본문</P></DOC>`))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write(zipData)
	}))
	defer srv.Close()

	c := New("SECRET_DOC_KEY", srv.URL)
	cacheDir := filepath.Join(t.TempDir(), "docs")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"../../evil", "../20240304000123", "12345", "2024030400012a", ""} {
		if _, err := c.FetchDocumentZipCached(context.Background(), bad, cacheDir); !errors.Is(err, ErrInvalidRceptNo) {
			t.Fatalf("expected ErrInvalidRceptNo for %q, got %v", bad, err)
		}
	}
	if hits != 0 {
		t.Fatalf("expected 0 HTTP calls on invalid rcept_no inputs, got %d", hits)
	}

	p1, err := c.FetchDocumentZipCached(context.Background(), "20240304000123", cacheDir)
	if err != nil {
		t.Fatalf("valid FetchDocumentZipCached failed: %v", err)
	}
	p2, err := c.FetchDocumentZipCached(context.Background(), "20240304000123", cacheDir)
	if err != nil || p1 != p2 || hits != 1 {
		t.Fatalf("expected cached zip hit with hits=1, got p1=%s p2=%s hits=%d err=%v", p1, p2, hits, err)
	}
	txt, err := ReadZipPlainText(p1)
	if err != nil || txt != "공개매수신고서 본문" {
		t.Fatalf("ReadZipPlainText got %q err=%v", txt, err)
	}
}

func TestFetchDocumentZipCachedStatus014ReturnsErrDocumentNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.URL.Query().Get("rcept_no") == "20240926000514" {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><result><status>014</status><message>파일이 존재하지 않습니다.</message></result>`))
			return
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><result><status>020</status><message>요청 제한을 초과하였습니다.</message></result>`))
	}))
	defer srv.Close()

	cacheDir := filepath.Join(t.TempDir(), "docs")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := New("SECRET_014_KEY", srv.URL)

	gotPath, err := c.FetchDocumentZipCached(context.Background(), "20240926000514", cacheDir)
	if !errors.Is(err, ErrDocumentNotFound) {
		t.Fatalf("expected ErrDocumentNotFound for status 014, got %v", err)
	}
	if gotPath != "" || !strings.Contains(err.Error(), "20240926000514") || strings.Contains(err.Error(), "SECRET_014_KEY") {
		t.Fatalf("unexpected status 014 return: path=%q err=%v", gotPath, err)
	}
	if _, statErr := os.Stat(filepath.Join(cacheDir, "20240926000514.zip")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("status 014 XML response must not be cached as .zip, statErr=%v", statErr)
	}

	_, otherErr := c.FetchDocumentZipCached(context.Background(), "20240926000520", cacheDir)
	if otherErr == nil || errors.Is(otherErr, ErrDocumentNotFound) {
		t.Fatalf("expected non-014 invalid zip error without ErrDocumentNotFound, got %v", otherErr)
	}
}

func patchZipUncompressedSize32(raw []byte, fakeSize uint32) []byte {
	out := append([]byte(nil), raw...)
	var fake [4]byte
	binary.LittleEndian.PutUint32(fake[:], fakeSize)
	for i := 0; i+30 <= len(out); i++ {
		if out[i] == 'P' && out[i+1] == 'K' && out[i+2] == 3 && out[i+3] == 4 {
			flags := binary.LittleEndian.Uint16(out[i+6 : i+8])
			if flags&0x08 == 0 {
				copy(out[i+22:i+26], fake[:])
			}
		}
		if i+46 <= len(out) && out[i] == 'P' && out[i+1] == 'K' && out[i+2] == 1 && out[i+3] == 2 {
			copy(out[i+24:i+28], fake[:])
		}
		if i+16 <= len(out) && out[i] == 'P' && out[i+1] == 'K' && out[i+2] == 7 && out[i+3] == 8 {
			copy(out[i+12:i+16], fake[:])
		}
	}
	return out
}

func TestSpoofedHeaderZipBombRejectionAndSinglePassNormalizeXML(t *testing.T) {
	oversizedLen := int(MaxZipUncompressedBytes) + 4096
	payload := bytes.Repeat([]byte("A"), oversizedLen)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{
		Name:   "bomb.xml",
		Method: zip.Deflate,
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	unspoofedPath := filepath.Join(dir, "unspoofed.zip")
	if err := os.WriteFile(unspoofedPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadZipPlainText(unspoofedPath); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected unspoofed >64MiB zip to fail with ErrResponseTooLarge, got %v", err)
	}

	spoofedBytes := patchZipUncompressedSize32(buf.Bytes(), 100)
	spoofedPath := filepath.Join(dir, "spoofed.zip")
	if err := os.WriteFile(spoofedPath, spoofedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(spoofedPath)
	if err != nil {
		t.Fatal(err)
	}
	spoofedHdrSize := zr.File[0].UncompressedSize64
	_ = zr.Close()
	if spoofedHdrSize != 100 {
		t.Fatalf("expected spoofed header size 100, got %d", spoofedHdrSize)
	}
	if _, err := ReadZipPlainText(spoofedPath); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected spoofed-header ZIP bomb to fail with ErrResponseTooLarge, got %v", err)
	}

	xmlDoc := []byte(`<TABLE><TR><TH>신주의 종류와 수</TH></TR><TR><TD>보통주식 (주)</TD><TD>5,000,000</TD></TR><TR><TE>발행가액</TE><TU>6,850&nbsp;원</TU></TR></TABLE><P>A&amp;B&cr;C&lt;TAG&gt;&quot;D&quot;<BR/>E</P>`)
	got := NormalizeXMLToText(xmlDoc)
	want := "신주의 종류와 수\n보통주식 (주) 5,000,000\n발행가액 6,850 원\nA&B\nC<TAG>\"D\"\nE"
	if got != want {
		t.Fatalf("NormalizeXMLToText mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestScrubRedactsRawAndURLEncodedKeysPreservingErrorsIs(t *testing.T) {
	key := "KEY+WITH/SPECIAL=CHARS 99"
	c := New(key, "https://opendart.fss.or.kr")
	qEsc := url.QueryEscape(key)
	lowerQEsc := lowerPercentHex(qEsc)
	pEsc := url.PathEscape(key)

	uerr := &url.Error{
		Op:  "Get",
		URL: "https://opendart.fss.or.kr/api/list.json?crtfc_key=" + qEsc + "&alt=" + lowerQEsc + "&p=" + pEsc + "&raw=" + key,
		Err: context.DeadlineExceeded,
	}
	scrubbed := c.scrub(uerr)
	msg := scrubbed.Error()
	for _, secretForm := range []string{key, qEsc, lowerQEsc, pEsc, "SPECIAL"} {
		if strings.Contains(msg, secretForm) {
			t.Fatalf("scrubbed error leaked %q in %q", secretForm, msg)
		}
	}
	if !errors.Is(scrubbed, context.DeadlineExceeded) {
		t.Fatalf("expected errors.Is(context.DeadlineExceeded) true, got false")
	}
	if errors.Unwrap(scrubbed) != nil {
		t.Fatalf("expected errors.Unwrap(scrubbed) == nil to block raw Unwrap leak")
	}
	var targetUE *url.Error
	if errors.As(scrubbed, &targetUE) {
		t.Fatalf("expected errors.As(*url.Error) to be blocked so raw URL cannot leak")
	}

	canceledErr := c.scrub(fmt.Errorf("aborted %s: %w", qEsc, context.Canceled))
	if !errors.Is(canceledErr, context.Canceled) || strings.Contains(canceledErr.Error(), "SPECIAL") {
		t.Fatalf("expected context.Canceled preserved and key redacted, got %v", canceledErr)
	}
}

func TestFetchCorpCodesCachedAndResolveMarketFromFiling(t *testing.T) {
	cases := []struct {
		cls  string
		rm   string
		want instrument.Market
		ok   bool
	}{
		{"E", "유", instrument.MarketKRXKOSPI, true},
		{"E", "코정", instrument.MarketKRXKOSDAQ, true},
		{"K", "넥", 0, false},
		{"", "코넥스", 0, false},
		{"Y", "", instrument.MarketKRXKOSPI, true},
		{"K", "", instrument.MarketKRXKOSDAQ, true},
		{"N", "", 0, false},
		{"E", "", 0, false},
	}
	for _, tc := range cases {
		got, ok := ResolveMarketFromFiling(tc.cls, tc.rm)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("ResolveMarketFromFiling(%q, %q) = (%v, %v), want (%v, %v)", tc.cls, tc.rm, got, ok, tc.want, tc.ok)
		}
	}

	corpXML := `<?xml version="1.0" encoding="UTF-8"?>
<result>
	<list>
		<corp_code>00126380</corp_code>
		<corp_name>삼성전자</corp_name>
		<stock_code>005930</stock_code>
		<modify_date>20240320</modify_date>
	</list>
	<list>
		<corp_code>00111111</corp_code>
		<corp_name>구상장폐지사</corp_name>
		<stock_code>012340</stock_code>
		<modify_date>20190501</modify_date>
	</list>
	<list>
		<corp_code>00222222</corp_code>
		<corp_name>신상장폐지사</corp_name>
		<stock_code>012340</stock_code>
		<modify_date>20221115</modify_date>
	</list>
	<list>
		<corp_code>00999999</corp_code>
		<corp_name>비상장법인</corp_name>
		<stock_code> </stock_code>
		<modify_date>20240101</modify_date>
	</list>
</result>`
	zipBytes := makeSingleEntryZipBytes(t, "CORPCODE.xml", []byte(corpXML))
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/corpCode.xml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits++
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	c := New("CORP_KEY", srv.URL)
	m1, err := c.FetchCorpCodesCached(context.Background(), cacheDir)
	if err != nil {
		t.Fatalf("FetchCorpCodesCached failed: %v", err)
	}
	if len(m1) != 2 {
		t.Fatalf("expected 2 6-char stock_code entries (active + delisted), got %d: %+v", len(m1), m1)
	}
	if m1["005930"].CorpCode != "00126380" || m1["012340"].CorpCode != "00222222" {
		t.Fatalf("unexpected corp entries: %+v", m1)
	}
	m2, err := c.FetchCorpCodesCached(context.Background(), cacheDir)
	if err != nil || len(m2) != 2 || hits != 1 {
		t.Fatalf("expected 24h cached corpCode reuse (hits=1), got hits=%d err=%v", hits, err)
	}
}

func TestFetchCorpActionsBonusReductionRightsAndRevisionDedup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fricDecsn.json":
			_, _ = w.Write([]byte(`{"status":"000","message":"정상","list":[
				{"rcept_no":"20240610000100","nstk_ostk_cnt":"10,000,000","bfic_tisstk_ostk":"10,000,000","nstk_asstd":"2024년 06월 30일","bddd":"20240610"}
			]}`))
		case "/api/crDecsn.json":
			_, _ = w.Write([]byte(`{"status":"000","message":"정상","list":[
				{"rcept_no":"20240801000100","bfcr_tisstk_ostk":"10,000,000","atcr_tisstk_ostk":"2,000,000","cr_std":"2024.08.20","bddd":"20240801"}
			]}`))
		case "/api/piicDecsn.json":
			_, _ = w.Write([]byte(`{"status":"000","message":"정상","list":[
				{"rcept_no":"20240901000100","ic_mthn":"주주배정후 실권주 일반공모","nstk_ostk_cnt":"5,000,000","bfic_tisstk_ostk":"10,000,000","nstk_asstd":"2024-10-15","pland_issu_prc_ostk":"7,000","bddd":"20240901"},
				{"rcept_no":"20241005000200","ic_mthn":"주주배정후 실권주 일반공모","nstk_ostk_cnt":"5,000,000","bfic_tisstk_ostk":"10,000,000","nstk_asstd":"2024-10-15","dfn_issu_prc_ostk":"6,850","bddd":"20240901"},
				{"rcept_no":"20241101000300","ic_mthn":"제3자배정증자","nstk_ostk_cnt":"1,000,000","bfic_tisstk_ostk":"15,000,000","nstk_asstd":"-","bddd":"20241101"}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New("ACTION_KEY", srv.URL)
	evs, err := c.FetchCorpActions(
		context.Background(),
		"00126380",
		"005930",
		timeline.MakeDate(2024, time.January, 1),
		timeline.MakeDate(2024, time.December, 31),
	)
	if err != nil {
		t.Fatalf("FetchCorpActions failed: %v", err)
	}
	if len(evs) != 3 {
		t.Fatalf("expected 3 deduplicated corp actions (bonus + reduction + rights), got %d: %+v", len(evs), evs)
	}

	if evs[0].Kind != ActionSplit || evs[0].EffectiveDate.ISO() != "2024-06-27" || evs[0].Num != 20_000_000 || evs[0].Den != 10_000_000 {
		t.Fatalf("unexpected bonus issue event: %+v", evs[0])
	}
	if evs[1].Kind != ActionSplit || evs[1].EffectiveDate.ISO() != "2024-08-20" || evs[1].Num != 2_000_000 || evs[1].Den != 10_000_000 {
		t.Fatalf("unexpected capital reduction event: %+v", evs[1])
	}
	if evs[2].Kind != ActionRightsIssue || evs[2].RceptNo != "20241005000200" || evs[2].EffectiveDate.ISO() != "2024-10-14" || evs[2].Num != 5_000_000 || evs[2].Den != 10_000_000 || evs[2].CashPerShare.Ticks() != 6_850*fixed.Scale {
		t.Fatalf("unexpected rights issue event (latest revision should win): %+v", evs[2])
	}

	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"013","message":"조회된 데이타가 없습니다."}`))
	}))
	defer emptySrv.Close()
	cEmpty := New("ACTION_KEY", emptySrv.URL)
	emptyEvs, err := cEmpty.FetchCorpActions(
		context.Background(),
		"00126380",
		"005930",
		timeline.MakeDate(2024, time.January, 1),
		timeline.MakeDate(2024, time.December, 31),
	)
	if err != nil || len(emptyEvs) != 0 {
		t.Fatalf("expected status 013 to return 0 events without error, got %+v err=%v", emptyEvs, err)
	}
}

func TestLinkAmendmentChainsAndExtractParentRceptNo(t *testing.T) {
	p := ExtractParentRceptNo("최초신고서 접수번호: 20240201000001, 1차 정정: 20240210000002, 금번: 20240305000003", "20240305000003")
	if p != "20240210000002" {
		t.Fatalf("ExtractParentRceptNo got %q want 20240210000002", p)
	}

	raw := []RawDisclosure{
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "공개매수결과보고서",
				RceptNo:   "20240305000003",
				RceptDt:   "20240305",
			},
			PlainText: "공개매수 결과 보고",
		},
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "공개매수신고서",
				RceptNo:   "20240201000001",
				RceptDt:   "20240201",
			},
			PlainText: "최초 공개매수신고서",
		},
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "[기재정정]공개매수신고서",
				RceptNo:   "20240210000002",
				RceptDt:   "20240210",
			},
			PlainText: "공개매수가격 정정",
		},
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "공개매수신고서",
				RceptNo:   "20260401000001",
				RceptDt:   "20260401",
			},
			PlainText: "2년 후 별도 신규 공개매수신고서",
		},
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "[기재정정]공개매수신고서",
				RceptNo:   "20280601000002",
				RceptDt:   "20280601",
			},
			PlainText: "365일 초과 고아 정정신고서",
		},
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "주요사항보고서(유상증자결정)",
				RceptNo:   "20240205000010",
				RceptDt:   "20240205",
			},
			PlainText: "주주배정 유상증자 결정",
		},
		{
			Item: ListItem{
				CorpCode:  "00126380",
				StockCode: "005930",
				ReportNm:  "[발행조건확정]주요사항보고서(유상증자결정)",
				RceptNo:   "20240310000020",
				RceptDt:   "20240310",
			},
			PlainText: "원 공시 접수번호 20240205000010 확정발행가액 결정",
		},
	}

	linked, err := LinkAmendmentChains(raw)
	if err != nil {
		t.Fatalf("LinkAmendmentChains failed: %v", err)
	}
	byRcept := make(map[string]RawDisclosure, len(linked))
	idx := pit.NewDisclosureIndex()
	for _, d := range linked {
		byRcept[d.Item.RceptNo] = d
		if d.Supersedes != "" && !(d.Supersedes < d.Item.RceptNo) {
			t.Fatalf("Supersedes ordering violated: %s -> %s", d.Item.RceptNo, d.Supersedes)
		}
		if err := idx.Add(pit.DisclosureRecord{
			RceptNo:     d.Item.RceptNo,
			Supersedes:  d.Supersedes,
			StockCode:   d.Item.StockCode,
			ReportName:  d.Item.ReportNm,
			EventTs:     d.EventTs,
			AvailableTs: d.AvailableTs,
		}); err != nil {
			t.Fatalf("DisclosureIndex rejected linked record %s: %v", d.Item.RceptNo, err)
		}
	}

	r1 := byRcept["20240201000001"]
	wantTs := timeline.MakeDate(2024, time.February, 1).KSTMarketOpenMicros() + 9*3600*1_000_000
	if r1.Supersedes != "" || r1.AvailableTs.Micros() != wantTs || r1.EventTs.Micros() != wantTs || r1.TimeSource != TimeSourceEstimatedEOD1800KST {
		t.Fatalf("unexpected R1 defaults: %+v wantTs=%d", r1, wantTs)
	}
	if byRcept["20240210000002"].Supersedes != "20240201000001" {
		t.Fatalf("expected R2 -> R1, got %q", byRcept["20240210000002"].Supersedes)
	}
	if byRcept["20240305000003"].Supersedes != "20240210000002" {
		t.Fatalf("expected R3 -> R2, got %q", byRcept["20240305000003"].Supersedes)
	}
	if byRcept["20260401000001"].Supersedes != "" {
		t.Fatalf("expected fresh offer R4 2 years later to have empty Supersedes, got %q", byRcept["20260401000001"].Supersedes)
	}
	if byRcept["20280601000002"].Supersedes != "" {
		t.Fatalf("expected >365d amendment without explicit parent to stay unlinked, got %q", byRcept["20280601000002"].Supersedes)
	}
	if byRcept["20240310000020"].Supersedes != "20240205000010" {
		t.Fatalf("expected rights finalized amendment -> initial rights, got %q", byRcept["20240310000020"].Supersedes)
	}
}
