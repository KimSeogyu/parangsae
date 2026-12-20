package rights

import (
	"testing"

	"parangsae/internal/fixed"
)

func TestParseRightsOfferingAndTheoreticalExRightsPrice(t *testing.T) {
	sample := `주요사항보고서(유상증자결정) 주주배정후 실권주 일반공모 신주의 종류와 수 보통주식 5,000,000주 예정발행가액 7,000원 신주배정기준일 2024년 06월 14일 1주당 신주배정주식수 0.5 할인율 20.0%`
	doc, err := ParseRightsDoc("20240501000099", "20240501", "005930", "테스트", "주요사항보고서(유상증자결정)", sample)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Method != MethodShareholderAllotment {
		t.Fatalf("method got %s", doc.Method)
	}
	if doc.NewShares.WholeInt() != 5_000_000 || doc.IssuePrice.Ticks() != 7_000*fixed.Scale {
		t.Fatalf("parsed shares/price mismatch: %+v", doc)
	}
	if doc.ExRightsDate.ISO() != "2024-06-13" {
		t.Fatalf("ex-rights date got %s want 2024-06-13", doc.ExRightsDate.ISO())
	}
	if doc.DiscountBps.Int64() != 2000 {
		t.Fatalf("discount bps got %d want 2000", doc.DiscountBps.Int64())
	}
	cum, _ := fixed.PriceFromInt(10_000)
	terp, err := TheoreticalExRightsPrice(cum, doc.IssuePrice, doc.AllotRatioTicks)
	if err != nil {
		t.Fatal(err)
	}
	if terp.Ticks() != 9_000*fixed.Scale {
		t.Fatalf("TERP got %s want 9000", fixed.FormatDecimal(terp.Ticks()))
	}
}
