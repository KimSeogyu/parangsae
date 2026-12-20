package opendart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
