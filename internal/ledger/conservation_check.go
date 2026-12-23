package ledger

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

const conservationSumWords = 3

type ConservationCheck struct {
	lhs             big.Int
	rhs             big.Int
	cashPlusPending big.Int
	committed       big.Int
	unrealized      big.Int
	term            big.Int
	words           [6][conservationSumWords]big.Word
}

func NewConservationCheck() *ConservationCheck {
	c := &ConservationCheck{}
	for i, sum := range [...]*big.Int{&c.lhs, &c.rhs, &c.cashPlusPending, &c.committed, &c.unrealized, &c.term} {
		sum.SetBits(c.words[i][:0])
	}
	return c
}

func (c *ConservationCheck) add(sum *big.Int, ticks int64) {
	sum.Add(sum, c.term.SetInt64(ticks))
}

func (c *ConservationCheck) sub(sum *big.Int, ticks int64) {
	sum.Sub(sum, c.term.SetInt64(ticks))
}

func (l *Ledger) VerifyConservation(marks map[string]fixed.Price) error {
	return NewConservationCheck().Verify(l, marks)
}
