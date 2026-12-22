package ledger

type fillRollback struct {
	before      Ledger
	symbol      string
	long        *Position
	longBefore  Position
	short       *ShortPosition
	shortBefore ShortPosition
}

func (l *Ledger) beginFill(symbol string) fillRollback {
	r := fillRollback{before: *l, symbol: symbol, long: l.Positions[symbol], short: l.ShortPositions[symbol]}
	if r.long != nil {
		r.longBefore = *r.long
	}
	if r.short != nil {
		r.shortBefore = *r.short
	}
	return r
}

func (r *fillRollback) undo(l *Ledger) {
	if r.long == nil {
		delete(l.Positions, r.symbol)
	} else {
		*r.long = r.longBefore
		l.Positions[r.symbol] = r.long
	}
	if r.short == nil {
		delete(l.ShortPositions, r.symbol)
	} else {
		*r.short = r.shortBefore
		l.ShortPositions[r.symbol] = r.short
	}
	*l = r.before
}
