package opendart

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
