package lftqvqm

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

type stubRoundTripper struct {
	t     *testing.T
	hosts map[string]bool
	body  func() io.ReadCloser
}

func (s stubRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if !s.hosts[req.URL.Host] {
		s.t.Errorf("unexpected outbound host %q", req.URL.Host)
		return nil, errors.New("unexpected outbound host")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     make(http.Header),
		Body:       s.body(),
		Request:    req,
	}, nil
}

func stubClient(t *testing.T, body func() io.ReadCloser, hosts ...string) *http.Client {
	allowed := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		allowed[h] = true
	}
	return &http.Client{Transport: stubRoundTripper{t: t, hosts: allowed, body: body}}
}

var spacePad = []byte(strings.Repeat(" ", 32*1024))

type paddedBody struct {
	prefix    []byte
	remaining int64
	consumed  int64
}

func (b *paddedBody) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		return 0, io.EOF
	}
	var n int
	if len(b.prefix) > 0 {
		n = copy(p, b.prefix)
		b.prefix = b.prefix[n:]
	} else {
		chunk := spacePad
		if int64(len(chunk)) > b.remaining {
			chunk = chunk[:b.remaining]
		}
		n = copy(p, chunk)
	}
	b.remaining -= int64(n)
	b.consumed += int64(n)
	return n, nil
}

func (b *paddedBody) Close() error {
	return nil
}

type oversizedResponses struct {
	prefix string
	size   int64
	bodies []*paddedBody
}

func (o *oversizedResponses) next() io.ReadCloser {
	b := &paddedBody{prefix: []byte(o.prefix), remaining: o.size}
	o.bodies = append(o.bodies, b)
	return b
}

func (o *oversizedResponses) assertBounded(t *testing.T, limit int64) {
	t.Helper()
	if len(o.bodies) == 0 {
		t.Fatalf("no response body was requested")
	}
	for i, b := range o.bodies {
		if b.consumed > limit+1 {
			t.Fatalf("response %d: read %d bytes, limit is %d", i, b.consumed, limit)
		}
	}
}

func TestSECCompanyFactsRejectsOversizedResponse(t *testing.T) {
	limit := int64(maxSECCompanyFactsBytes)
	resp := &oversizedResponses{prefix: `{"cik":`, size: limit + 1<<20}
	client := NewSECPITClient("", 7, stubClient(t, resp.next, "data.sec.gov"))
	if _, _, err := client.FetchCompanyFacts("320193"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversized SEC response must fail with ErrResponseTooLarge, got %v", err)
	}
	resp.assertBounded(t, limit)
	if len(resp.bodies) != 1 {
		t.Fatalf("oversized SEC response must not be retried, got %d requests", len(resp.bodies))
	}
}

func TestYahooPriceProviderRejectsOversizedResponse(t *testing.T) {
	limit := int64(maxHTTPResponseBytes)
	resp := &oversizedResponses{prefix: `{"chart":`, size: limit + 1<<20}
	provider := NewYahooPriceProvider("", stubClient(t, resp.next, "query1.finance.yahoo.com", "query2.finance.yahoo.com"))
	if _, _, err := provider.FetchDailyBarsCached("SPY", "2026-01-02", "2026-12-18"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversized Yahoo response must fail with ErrResponseTooLarge, got %v", err)
	}
	resp.assertBounded(t, limit)
	if len(resp.bodies) != 1 {
		t.Fatalf("oversized Yahoo response must not be retried, got %d requests", len(resp.bodies))
	}
}

func TestLoadSP500ConstituentsRejectsOversizedResponse(t *testing.T) {
	limit := int64(maxHTTPResponseBytes)
	cacheDir := t.TempDir()
	resp := &oversizedResponses{prefix: "Symbol,Security,GICS Sector,CIK", size: limit + 1<<20}
	if _, err := LoadSP500Constituents(cacheDir, "2026-12-19", stubClient(t, resp.next, "raw.githubusercontent.com")); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("oversized constituents response must fail with ErrResponseTooLarge, got %v", err)
	}
	resp.assertBounded(t, limit)
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("read cache dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("oversized constituents response must not be cached, found %d entries", len(entries))
	}
}
