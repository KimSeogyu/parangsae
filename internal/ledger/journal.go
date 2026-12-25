package ledger

import (
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type errMath struct{ err error }

func (m *errMath) add(a, b fixed.Int128) fixed.Int128 {
	if m.err != nil {
		return fixed.Int128{}
	}
	v, err := a.Add(b)
	m.err = err
	return v
}

func (m *errMath) sub(a, b fixed.Int128) fixed.Int128 {
	if m.err != nil {
		return fixed.Int128{}
	}
	v, err := a.Sub(b)
	m.err = err
	return v
}

func (m *errMath) mulFloor(a, b, d fixed.Int128) fixed.Int128 {
	if m.err != nil {
		return fixed.Int128{}
	}
	v, err := a.MulDivFloor(b, d)
	m.err = err
	return v
}

func (m *errMath) mulCeil(a, b, d fixed.Int128) fixed.Int128 {
	if m.err != nil {
		return fixed.Int128{}
	}
	v, err := a.MulDivCeil(b, d)
	m.err = err
	return v
}

type journalMeta struct {
	availUs   int64
	kind      string
	episodeID uint64
	corr      spec.CorrelationEnvelope
}

func (g *GLControl) withRollback(fn func() ([]JournalEntry, error)) ([]JournalEntry, error) {
	snap, err := g.Snapshot()
	if err != nil {
		return nil, err
	}
	out, err := fn()
	if err != nil {
		_ = g.Restore(snap)
		return nil, err
	}
	return out, nil
}

func (g *GLControl) withRollbackEntry(fn func() (JournalEntry, error)) (JournalEntry, error) {
	snap, err := g.Snapshot()
	if err != nil {
		return JournalEntry{}, err
	}
	out, err := fn()
	if err != nil {
		_ = g.Restore(snap)
		return JournalEntry{}, err
	}
	return out, nil
}

type entryBuilder struct {
	realm spec.Realm
	lines []PostingLine
	err   error
}

func newEntryBuilder(realm spec.Realm) *entryBuilder { return &entryBuilder{realm: realm} }

func (b *entryBuilder) inst(sleeve string, asset spec.AssetID, id spec.InstrumentID, bucket Bucket) CoAKey {
	return CoAKey{Realm: b.realm, SleeveID: sleeve, AssetID: asset, InstrumentID: id, Bucket: bucket}
}

func (b *entryBuilder) acct(sleeve string, asset spec.AssetID, bucket Bucket) CoAKey {
	return CoAKey{Realm: b.realm, SleeveID: sleeve, AssetID: asset, Bucket: bucket}
}

func (b *entryBuilder) dr(k CoAKey, amt fixed.Int128) {
	if b.err != nil || amt.IsZero() {
		return
	}
	if amt.Sign() < 0 {
		b.err = fmt.Errorf("%w: negative debit %s", ErrConservationViolation, amt.String())
		return
	}
	b.lines = append(b.lines, PostingLine{Key: k, Debit: amt})
}

func (b *entryBuilder) cr(k CoAKey, amt fixed.Int128) {
	if b.err != nil || amt.IsZero() {
		return
	}
	if amt.Sign() < 0 {
		b.err = fmt.Errorf("%w: negative credit %s", ErrConservationViolation, amt.String())
		return
	}
	b.lines = append(b.lines, PostingLine{Key: k, Credit: amt})
}

func (b *entryBuilder) signed(k CoAKey, amt fixed.Int128) {
	if b.err != nil || amt.IsZero() {
		return
	}
	if amt.Sign() > 0 {
		b.dr(k, amt)
		return
	}
	neg, err := amt.Neg()
	if err != nil {
		b.err = err
		return
	}
	b.cr(k, neg)
}

func (b *entryBuilder) pair(drKey, crKey CoAKey, amt fixed.Int128) {
	b.dr(drKey, amt)
	b.cr(crKey, amt)
}

func (b *entryBuilder) cashFlowDelta(sleeve string, asset spec.AssetID) (fixed.Int128, error) {
	var m errMath
	var net fixed.Int128
	for _, line := range b.lines {
		if line.Key.SleeveID == sleeve && line.Key.AssetID == asset && line.Key.Bucket == BucketSettledCash {
			net = m.sub(m.add(net, line.Debit), line.Credit)
		}
	}
	return net, m.err
}

func (b *entryBuilder) post(g *GLControl, meta journalMeta) (JournalEntry, error) {
	if b.err != nil {
		return JournalEntry{}, b.err
	}
	if err := verifyEntryLines(b.lines); err != nil {
		return JournalEntry{}, err
	}
	seq := g.nextSeq
	g.nextSeq++
	if err := applyEntryLines(g.balances, b.lines); err != nil {
		return JournalEntry{}, err
	}
	return JournalEntry{Seq: seq, AvailUs: meta.availUs, Kind: meta.kind, EpisodeID: meta.episodeID, Correlation: meta.corr, Lines: slices.Clone(b.lines)}, nil
}

func (b *entryBuilder) postSlice(g *GLControl, meta journalMeta) ([]JournalEntry, error) {
	entry, err := b.post(g, meta)
	if err != nil {
		return nil, err
	}
	return []JournalEntry{entry}, nil
}

func verifyEntryLines(lines []PostingLine) error {
	var m errMath
	net := make(map[spec.AssetID]fixed.Int128)
	dust := make(map[spec.AssetID]fixed.Int128)
	for _, line := range lines {
		if err := line.Key.Validate(); err != nil {
			return err
		}
		if line.Debit.Sign() < 0 || line.Credit.Sign() < 0 {
			return ErrConservationViolation
		}
		diff := m.sub(line.Debit, line.Credit)
		net[line.Key.AssetID] = m.add(net[line.Key.AssetID], diff)
		if line.Key.Bucket == BucketRoundingDust {
			dust[line.Key.AssetID] = m.add(dust[line.Key.AssetID], diff)
		}
	}
	if m.err != nil {
		return m.err
	}
	return checkBalancedDust(net, dust)
}

func checkBalancedDust(net, dust map[spec.AssetID]fixed.Int128) error {
	oneULP := fixed.Int128FromRaw(1)
	for asset, d := range net {
		if !d.IsZero() {
			return fmt.Errorf("%w: asset %s imbalance %s", ErrConservationViolation, asset, d)
		}
	}
	for asset, d := range dust {
		if absD, err := d.Abs(); err != nil || absD.Cmp(oneULP) > 0 {
			return fmt.Errorf("%w: rounding dust %s exceeds 1 ULP for %s", ErrConservationViolation, d, asset)
		}
	}
	return nil
}

func applyEntryLines(balances map[CoAKey]fixed.Int128, lines []PostingLine) error {
	var m errMath
	deltas := make(map[CoAKey]fixed.Int128, len(lines))
	for _, line := range lines {
		delta := m.sub(line.Credit, line.Debit)
		if line.Key.Bucket.IsDebitNormal() {
			delta = m.sub(line.Debit, line.Credit)
		}
		deltas[line.Key] = m.add(deltas[line.Key], delta)
	}
	nextVals := make(map[CoAKey]fixed.Int128, len(deltas))
	for k, delta := range deltas {
		nextVals[k] = m.add(balances[k], delta)
	}
	if m.err != nil {
		return m.err
	}
	for k, nv := range nextVals {
		if nv.IsZero() {
			delete(balances, k)
		} else {
			balances[k] = nv
		}
	}
	return nil
}

func (g *GLControl) appendBorrowPayableOffsets(b *entryBuilder, sleeve string, asset spec.AssetID) error {
	delta, err := b.cashFlowDelta(sleeve, asset)
	if err != nil {
		return err
	}
	avail, err := g.settledCash(sleeve, asset).Add(delta)
	if err != nil || avail.Sign() <= 0 {
		return err
	}
	for _, k := range g.borrowPayableKeys(sleeve, asset) {
		if avail.Sign() <= 0 {
			break
		}
		pay := minInt128(g.balances[k], avail)
		b.pair(k, b.acct(sleeve, asset, BucketSettledCash), pay)
		avail, _ = avail.Sub(pay)
	}
	return nil
}

func (g *GLControl) borrowPayableKeys(sleeve string, asset spec.AssetID) []CoAKey {
	var keys []CoAKey
	for k, v := range g.balances {
		if k.SleeveID == sleeve && k.AssetID == asset && k.Bucket == BucketBorrowPayable && v.Sign() > 0 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, c CoAKey) int {
		return strings.Compare(a.InstrumentID.String(), c.InstrumentID.String())
	})
	return keys
}

func (g *GLControl) addPendingSettlement(p PendingSettlement) {
	if p.RemainingAmount.Sign() <= 0 {
		return
	}
	p.ID = g.nextPendingID
	g.nextPendingID++
	g.pendingSettlements = append(g.pendingSettlements, p)
}

func (g *GLControl) drainPendingWhere(amt fixed.Int128, match func(PendingSettlement) bool) fixed.Int128 {
	rem := amt
	out := make([]PendingSettlement, 0, len(g.pendingSettlements))
	for _, p := range g.pendingSettlements {
		if rem.IsZero() || !match(p) {
			out = append(out, p)
			continue
		}
		if p.RemainingAmount.Cmp(rem) <= 0 {
			rem, _ = rem.Sub(p.RemainingAmount)
			continue
		}
		p.RemainingAmount, _ = p.RemainingAmount.Sub(rem)
		rem = fixed.Int128{}
		out = append(out, p)
	}
	g.pendingSettlements = out
	return rem
}

func (g *GLControl) ApplyExternalCashFlow(req CashFlowPosting) (JournalEntry, error) {
	if req.Asset == "" || req.Delta.IsZero() {
		return JournalEntry{}, fmt.Errorf("ledger: invalid cash flow posting")
	}
	return g.withRollbackEntry(func() (JournalEntry, error) {
		kind := req.ReasonCode
		if kind == "" {
			kind = "external_cashflow"
		}
		b := newEntryBuilder(g.realm)
		if req.Delta.Sign() > 0 {
			b.pair(b.acct(req.SleeveID, req.Asset, BucketSettledCash), b.acct(req.SleeveID, req.Asset, BucketPaidInCapital), req.Delta)
			if err := g.appendBorrowPayableOffsets(b, req.SleeveID, req.Asset); err != nil {
				return JournalEntry{}, err
			}
		} else {
			withdraw := mustNeg(req.Delta)
			if g.settledCash(req.SleeveID, req.Asset).Cmp(withdraw) < 0 {
				return JournalEntry{}, ErrInsufficientCash
			}
			b.pair(b.acct(req.SleeveID, req.Asset, BucketPaidInCapital), b.acct(req.SleeveID, req.Asset, BucketSettledCash), withdraw)
		}
		return b.post(g, journalMeta{availUs: req.AvailUs, kind: kind, corr: req.Correlation})
	})
}
