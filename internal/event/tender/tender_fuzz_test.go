package tender

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func FuzzParserParse(f *testing.F) {
	for _, seed := range []string{
		"주식 등의 종류\n매수가격\n매수예정수량\n결제수단\n주권\n주당 20,000원\n최소 19,315,214주 최대 25,934,385주\n현금 지급\n",
		"4. 응모 및 매수현황\n주식등의 종류\n예정주식수\n응모주식수\n매수주식수\n보통주\n1,000,000주\n800,000주\n800,000주\n",
		"정 정 전\n정 정 후\n공개매수가격 1주당 10,000원\n공개매수기간 2024.01.02 ~ 2024.01.22\n결제일 2024.01.25\n지급방법 자기주식 교부",
		"주식등의 종류 | 매수가격 | 매수예정수량\n보통주 | 55,000 | 1,234,567주\n우선주 | 50,000 | 10,000주\n",
		"(주1) 정정 전\n공개매수가격 9,000원\n",
		"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, plain string) {
		for _, code := range []string{"005930", "005935"} {
			for _, reportName := range []string{"공개매수신고서", "[기재정정]공개매수신고서", "공개매수결과보고서", "공개매수철회신고서"} {
				pd, err := Parser{}.Parse(event.DisclosureInput{RceptNo: "20240102000001", RceptDt: "20240102", StockCode: code, CorpName: "fuzz", ReportName: reportName, PlainText: plain})
				if err != nil {
					continue
				}
				switch d := pd.Detail.(type) {
				case OfferDoc:
					if d.OfferPrice.Ticks() < 0 || d.TargetShares.Ticks() < 0 || d.TargetPctBps.Int64() < 0 {
						t.Fatalf("%s accepted negative offer fields: %+v", reportName, d)
					}
				case ResultDoc:
					if d.OfferPrice.Ticks() < 0 || d.TargetShares.Ticks() < 0 || d.TenderedShares.Ticks() < 0 || d.BoughtShares.Ticks() < 0 {
						t.Fatalf("%s accepted negative result fields: %+v", reportName, d)
					}
				default:
					t.Fatalf("%s produced unexpected detail type %T", reportName, pd.Detail)
				}
			}
		}
	})
}
