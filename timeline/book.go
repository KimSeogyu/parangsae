package timeline

import inttimeline "github.com/KimSeogyu/parangsae/internal/timeline"

const (
	// FactTradeTick identifies an individual executed trade tick fact.
	FactTradeTick FactKind = inttimeline.FactTradeTick

	// FactQuoteL1 identifies a top-of-book best bid/ask quote fact.
	FactQuoteL1 FactKind = inttimeline.FactQuoteL1

	// FactOrderBookL2 identifies an L2 order book snapshot or delta update fact.
	FactOrderBookL2 FactKind = inttimeline.FactOrderBookL2
)
