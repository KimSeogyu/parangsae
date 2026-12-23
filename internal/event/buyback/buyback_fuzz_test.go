package buyback

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func FuzzParserParse(f *testing.F) {
	for _, seed := range []string{
		"자기주식 취득 결정\n1. 취득예정주식(주)\n보통주식\n546,747\n기타주식\n-\n2. 취득예정금액(원)\n보통주식\n100,000,026,300\n",
		"취득예정기간 2024년 01월 02일 ~ 2024년 04월 01일\n소각예정일 2024.05.01",
		"1. 처분예정주식(주) | 보통주식 | 1,486\n처분예정금액(원) | 2,018,842\n시간외대량매매(주) | -\n",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, plain string) {
		for _, reportName := range []string{"주요사항보고서(자기주식취득결정)", "주요사항보고서(자기주식처분결정)", "주요사항보고서(자기주식소각결정)", "자기주식취득결과보고서", "[기재정정]주요사항보고서(자기주식취득결정)"} {
			pd, err := Parser{}.Parse(event.DisclosureInput{RceptNo: "20240102000001", RceptDt: "20240102", StockCode: "005930", CorpName: "fuzz", ReportName: reportName, PlainText: plain})
			if err != nil {
				continue
			}
			d, ok := pd.Detail.(Doc)
			if !ok {
				t.Fatalf("%s produced unexpected detail type %T", reportName, pd.Detail)
			}
			if d.Shares < 0 || d.AmountKRW < 0 {
				t.Fatalf("%s accepted negative values: %+v", reportName, d)
			}
		}
	})
}
