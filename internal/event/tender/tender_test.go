package tender

import (
	"testing"

	"parangsae/internal/fixed"
)

func TestParseOfferDocPureFixedPoint(t *testing.T) {
	sample := `공개매수신고서 현금 지급 매수가격 15,000원 매수예정수량 1,000,000주 발행주식총수의 25.5% 2024년 5월 1일 ~ 2024년 5월 20일 결제일 2024년 5월 22일 응모주식수 전부를 매수합니다`
	doc, err := ParseOfferDoc("20240501000001", "20240501", "005930", "테스트", "공개매수신고서", sample)
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsCash || doc.IsShareSwap {
		t.Fatalf("expected cash offer: %+v", doc)
	}
	if doc.OfferPrice.Ticks() != 15_000*fixed.Scale {
		t.Fatalf("offer price got %d", doc.OfferPrice.Ticks())
	}
	if doc.TargetShares.WholeInt() != 1_000_000 {
		t.Fatalf("target shares got %d", doc.TargetShares.WholeInt())
	}
	if doc.TargetPctBps.Int64() != 2550 {
		t.Fatalf("target pct bps got %d want 2550", doc.TargetPctBps.Int64())
	}
	if doc.Condition != ConditionUnconditionalFull {
		t.Fatalf("condition got %s", doc.Condition)
	}
	mkt, _ := fixed.PriceFromInt(14_700)
	disc, err := DiscountBps(doc.OfferPrice, mkt)
	if err != nil || disc.Int64() != 204 {
		t.Fatalf("discount bps got %d err=%v", disc.Int64(), err)
	}
}
