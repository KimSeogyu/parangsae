package opendart

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

var realDataDir = flag.String("realdata", "", "path to data/real_run for real OpenDART cache golden tests")

func requireRealData(t *testing.T) string {
	t.Helper()
	if *realDataDir == "" {
		t.Skip("real-data golden test: pass -args -realdata=<data/real_run>")
	}
	return *realDataDir
}

func readRealTenderDoc(t *testing.T, root, rceptNo string) string {
	t.Helper()
	txt, err := ReadZipPlainText(filepath.Join(root, "tender_cache", "dart_docs", rceptNo+".zip"))
	if err != nil {
		t.Fatalf("read %s: %v", rceptNo, err)
	}
	return txt
}

func TestRealDARTDocsKeepTableCellDelimiters(t *testing.T) {
	root := requireRealData(t)
	if txt := readRealTenderDoc(t, root, "20240926000001"); strings.Count(txt, "|") == 0 {
		t.Fatalf("20240926000001: normalized text lost every table cell delimiter")
	}
	results := []struct {
		rceptNo, date, symbol string
		wantPx                int64
	}{
		{"20230323000085", "2023-03-23", "009240", 55_000},
		{"20230328000300", "2023-03-28", "041510", 150_000},
	}
	for _, tc := range results {
		doc, err := tender.ParseResultDoc(event.DisclosureInput{RceptNo: tc.rceptNo, RceptDt: tc.date, StockCode: tc.symbol, ReportName: "공개매수결과보고서", PlainText: readRealTenderDoc(t, root, tc.rceptNo)})
		if err != nil {
			t.Fatalf("%s: %v", tc.rceptNo, err)
		}
		wantPx, err := fixed.Int128FromInt(tc.wantPx)
		if err != nil {
			t.Fatal(err)
		}
		if doc.OfferPrice != wantPx {
			t.Fatalf("%s: OfferPrice=%s, want %d won", tc.rceptNo, doc.OfferPrice, tc.wantPx)
		}
	}
	oci, err := tender.ParseOfferDoc(event.DisclosureInput{RceptNo: "20230728000579", RceptDt: "2023-07-28", StockCode: "456040", ReportName: "공개매수신고서", PlainText: readRealTenderDoc(t, root, "20230728000579")})
	if err != nil {
		t.Fatal(err)
	}
	wantOCI, _ := fixed.Int128FromInt(139_000)
	if oci.OfferPrice != wantOCI {
		t.Fatalf("20230728000579: OfferPrice=%s, want 139000 won", oci.OfferPrice)
	}
	unconditional := []struct{ rceptNo, date, symbol, name string }{
		{"20240418000003", "2024-04-18", "115390", "공개매수신고서"},
		{"20240429000009", "2024-04-29", "119860", "공개매수신고서"},
		{"20240503000004", "2024-05-03", "119860", "[기재정정]공개매수신고서"},
		{"20240516000002", "2024-05-16", "115390", "공개매수신고서"},
		{"20240527000003", "2024-05-27", "119860", "공개매수신고서"},
		{"20240725000001", "2024-07-25", "287410", "공개매수신고서"},
	}
	for _, tc := range unconditional {
		doc, err := tender.ParseOfferDoc(event.DisclosureInput{RceptNo: tc.rceptNo, RceptDt: tc.date, StockCode: tc.symbol, ReportName: tc.name, PlainText: readRealTenderDoc(t, root, tc.rceptNo)})
		if err != nil {
			t.Fatalf("%s: %v", tc.rceptNo, err)
		}
		if doc.Condition != tender.ConditionUnconditionalFull {
			t.Fatalf("%s: Condition=%s, want %s", tc.rceptNo, doc.Condition, tender.ConditionUnconditionalFull)
		}
	}
}

func loadRealCorpus(t *testing.T, root, docDir string, lists ...string) []RawDisclosure {
	t.Helper()
	var items []ListItem
	for _, l := range lists {
		raw, err := os.ReadFile(filepath.Join(root, l))
		if err != nil {
			t.Fatal(err)
		}
		var page []ListItem
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		items = append(items, page...)
	}
	var out []RawDisclosure
	for _, it := range items {
		if strings.TrimSpace(it.CorpCls) == "N" {
			continue
		}
		zipPath := filepath.Join(root, docDir, strings.TrimSpace(it.RceptNo)+".zip")
		if _, err := os.Stat(zipPath); err != nil {
			continue
		}
		txt, err := ReadZipPlainText(zipPath)
		if err != nil {
			t.Fatalf("%s: %v", it.RceptNo, err)
		}
		out = append(out, RawDisclosure{Item: it, PlainText: txt})
	}
	return out
}

func TestRealDARTAmendmentLineage(t *testing.T) {
	root := requireRealData(t)
	cases := []struct {
		docDir string
		lists  []string
		want   map[string]string
	}{
		{
			docDir: "tender_cache/dart_docs",
			lists:  []string{"tender_cache/dart_d004_20230101_20241231.json"},
			want: map[string]string{
				"20230718000244": "20230609000002",
				"20230719000154": "20230717000001",
				"20230810000563": "20230719000154",
				"20240517000420": "20240418000003",
				"20240610000291": "20240516000002",
				"20240529000540": "20240503000004",
				"20240619000388": "20240527000003",
				"20240419000650": "20240419000206",
				"20240724000503": "20240724000284",
				"20240816000178": "20240725000001",
				"20241017000004": "20241004000148",
				"20241017000006": "20241004000004",
				"20241023000069": "20241011000619",
				"20241028000007": "20241011000061",
			},
		},
		{
			docDir: "b001_sample/dart_docs",
			lists:  []string{"b001_sample/dart_b001_20241216_20241231.json"},
			want: map[string]string{
				"20241220000633": "20241220000536",
				"20241227000203": "20241226000562",
				"20241230000358": "",
				"20241230000380": "",
				"20241230000407": "",
				"20241223000433": "20241216000003",
				"20241231000428": "20241220000739",
				"20241231000405": "20241217000374",
				"20241224000522": "20241218000428",
				"20241219000413": "20241218000432",
				"20241219000427": "20241218000435",
				"20241219000432": "20241218000437",
				"20241231000296": "20241227000582",
				"20241220000470": "",
				"20241220000517": "",
				"20241227000784": "20241220000470",
				"20241227000786": "20241220000517",
				"20241220000486": "",
				"20241230000336": "20241220000409",
				"20241227000505": "",
				"20241223000298": "",
				"20241226000218": "20241216000001",
				"20241217000492": "",
				"20241227000543": "20241217000492",
				"20241227000560": "20241217000433",
				"20241220000639": "",
				"20241220000648": "",
				"20241230000584": "20241220000639",
				"20241230000590": "20241220000648",
				"20241226000404": "",
				"20241227000484": "",
				"20241227000494": "",
				"20241224000612": "20241223000448",
				"20241230000364": "20241227000751",
				"20241230000580": "20241230000547",
				"20241226000416": "20241220000320",
				"20241217000054": "20241217000004",
			},
		},
		{
			docDir: "intraday_20261222/dart_today/dart_docs",
			lists: []string{
				"intraday_20261222/dart_today/dart_b001_20261222_20261222.json",
				"intraday_20261222/dart_today/dart_d004_20261222_20261222.json",
			},
			want: map[string]string{"20261221000397": ""},
		},
	}
	for _, tc := range cases {
		got := linkSupersedes(t, loadRealCorpus(t, root, tc.docDir, tc.lists...))
		for rcept := range tc.want {
			if _, ok := got[rcept]; !ok {
				t.Fatalf("%s: %s missing from linked corpus", tc.docDir, rcept)
			}
		}
		assertSupersedes(t, got, tc.want)
	}
}
