package execution

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

func TestOrderCannotLowerItsCountedNotionalWithItsOwnRate(t *testing.T) {
	order := oneUnitOrder(t, instrument.MarketUS, "")
	order.Qty, _ = fixed.QtyFromInt(2)
	one, _ := fixed.PriceFromInt(1)
	fields := reflect.ValueOf(&order).Elem()
	for i := range fields.NumField() {
		if strings.Contains(fields.Type().Field(i).Name, "FX") {
			t.Errorf("an order can carry its own rate in %s", fields.Type().Field(i).Name)
			fields.Field(i).Set(reflect.ValueOf(one))
		}
	}
	if _, err := newKRWCappedExecutor(t).Dispatch(context.Background(), nil, order); !errors.Is(err, ErrOrderNotionalCap) {
		t.Fatalf("2 x 500 USD at 1400 is 1.4M KRW and must exceed the 1M KRW cap, got %v", err)
	}
}
