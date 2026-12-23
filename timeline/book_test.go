package timeline

import "testing"

func TestBookFactKindsExported(t *testing.T) {
	if FactTradeTick == 0 || FactQuoteL1 == 0 || FactOrderBookL2 == 0 {
		t.Fatalf("expected non-zero book FactKind constants")
	}
	if FactTradeTick == FactQuoteL1 || FactQuoteL1 == FactOrderBookL2 || FactTradeTick == FactOrderBookL2 {
		t.Fatalf("expected distinct book FactKind constants")
	}
}
