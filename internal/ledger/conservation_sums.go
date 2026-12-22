package ledger

import "math/big"

const conservationSumWords = 3

type conservationSums struct {
	lhs             big.Int
	rhs             big.Int
	cashPlusPending big.Int
	committed       big.Int
	unrealized      big.Int
	lotQty          big.Int
	lotBasis        big.Int
	term            big.Int
	words           [8][conservationSumWords]big.Word
}

func newConservationSums() *conservationSums {
	s := &conservationSums{}
	for i, sum := range [...]*big.Int{&s.lhs, &s.rhs, &s.cashPlusPending, &s.committed, &s.unrealized, &s.lotQty, &s.lotBasis, &s.term} {
		sum.SetBits(s.words[i][:0])
	}
	return s
}

func (s *conservationSums) add(sum *big.Int, ticks int64) {
	sum.Add(sum, s.term.SetInt64(ticks))
}

func (s *conservationSums) sub(sum *big.Int, ticks int64) {
	sum.Sub(sum, s.term.SetInt64(ticks))
}

func (s *conservationSums) equals(sum *big.Int, ticks int64) bool {
	return sum.Cmp(s.term.SetInt64(ticks)) == 0
}
