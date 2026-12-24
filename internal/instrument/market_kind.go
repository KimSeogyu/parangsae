package instrument

import "fmt"

func KindOfMarket(m Market) string {
	if isKRXMarket(m) {
		return "KRX_STOCK"
	}
	if name, err := FormatMarket(m); err == nil {
		return name
	}
	return fmt.Sprintf("MARKET_%d", m)
}

func SymbolOfKind(symbol string, m Market) string {
	return symbol + ":" + KindOfMarket(m)
}
