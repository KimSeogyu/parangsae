package execution

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func commitFlattenFact(fc flattenCtx, f timeline.Fact, walKind string, stateAfter spec.OrderState) error {
	if fc.sleeves != nil {
		return fc.sleeves.CommitAndStepControl(fc.wal, f, walKind, stateAfter)
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: walKind, After: stateAfter}, fc.interner)
	if err != nil {
		return err
	}
	if _, err := fc.wal.AppendAndSync(rec); err != nil {
		return err
	}
	_, err = runtime.Step(fc.state, f)
	return err
}

func netPositionsByInstrument(snap ledger.GLSnapshot, sleeveID string) map[spec.InstrumentID]fixed.Int128 {
	out := make(map[spec.InstrumentID]fixed.Int128)
	for k, v := range snap.Balances {
		if k.InstrumentID.IsZero() {
			continue
		}
		if sleeveID != "" && k.SleeveID != sleeveID {
			continue
		}
		switch k.Bucket {
		case ledger.BucketPositionInventory:
			out[k.InstrumentID], _ = out[k.InstrumentID].Add(v)
		case ledger.BucketShortInventory:
			out[k.InstrumentID], _ = out[k.InstrumentID].Sub(v)
		}
	}
	return out
}

type flattenPxReq struct {
	reg      *spec.Registry
	id       spec.InstrumentID
	side     spec.Side
	mark     fixed.Int128
	fallback fixed.Int128
	slippage fixed.Bps
	nowUs    int64
}

func resolveFlattenLimitPx(r flattenPxReq) fixed.Int128 {
	px := r.mark
	if px.Sign() <= 0 {
		px = r.fallback
	}
	if px.Sign() <= 0 {
		return fixed.ScaleInt128
	}
	slipped, err := px.ApplySlippage(r.slippage, r.side == spec.SideBuy)
	if err != nil {
		slipped = px
	}
	l, err := r.reg.ListingAt(r.id, "", r.nowUs)
	if err != nil || len(l.TickTable) == 0 {
		return slipped
	}
	tick := tickFromTable(l.TickTable, slipped)
	if tick.Sign() <= 0 {
		return slipped
	}
	return quantizeToTick(slipped, tick, r.side == spec.SideBuy)
}

func quantizeToTick(px, tick fixed.Int128, ceil bool) fixed.Int128 {
	k, err := px.MulDivFloor(fixed.Int128FromRaw(1), tick)
	if err != nil {
		return px
	}
	floored, err := k.MulDivFloor(tick, fixed.Int128FromRaw(1))
	if err != nil {
		return px
	}
	if ceil && floored.Cmp(px) < 0 {
		if up, err := floored.Add(tick); err == nil {
			return up
		}
	}
	if floored.Sign() <= 0 {
		return tick
	}
	return floored
}

func encodeSideUint8(s spec.Side) uint8 {
	if s == spec.SideSell {
		return 2
	}
	return 1
}

func encodeOrderTypeUint8(o spec.OrderType) uint8 {
	if o == spec.OrderMarket {
		return 1
	}
	return 2
}

func encodeTIFUint8(t spec.TimeInForce) uint8 {
	switch t {
	case spec.TIFIOC:
		return 2
	case spec.TIFFOK:
		return 3
	default:
		return 1
	}
}

func tickFromTable(table []spec.TickBand, px fixed.Int128) fixed.Int128 {
	var tick fixed.Int128
	for _, b := range table {
		if px.Cmp(b.MinPrice) >= 0 {
			tick = b.TickSize
		}
	}
	return tick
}

func defaultSlippage(b fixed.Bps) fixed.Bps {
	if b.Int64() == 0 {
		return fixed.MustBps(500)
	}
	return b
}

func countRemainingBrokerPositions(ctx context.Context, exec ExecutionPort) (int, error) {
	_, positions, err := exec.QueryAccountState(ctx, nil)
	if err != nil {
		return 0, err
	}
	rem := 0
	for _, p := range positions {
		if !p.SignedQty.IsZero() {
			rem++
		}
	}
	return rem, nil
}

func collectInstrumentsFromInterner(entries []spec.InternedInstrument) []spec.InstrumentID {
	out := make([]spec.InstrumentID, 0, len(entries))
	for _, e := range entries {
		if !e.ID.IsZero() {
			out = append(out, e.ID)
		}
	}
	return sortedIDs(out)
}

type noopFlattenStrategy struct{}

func (noopFlattenStrategy) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (noopFlattenStrategy) OnDecision(int64, runtime.PortfolioView) ([]runtime.Intent, error) {
	return nil, nil
}

func (noopFlattenStrategy) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (noopFlattenStrategy) Ready() bool               { return true }
func (noopFlattenStrategy) CanonicalSpec() string     { return "{}" }
func (noopFlattenStrategy) Snapshot() ([]byte, error) { return nil, nil }
func (noopFlattenStrategy) Restore([]byte) error      { return nil }

func flattenSideAndQty(q fixed.Int128) (spec.Side, fixed.Int128) {
	if q.Sign() < 0 {
		absQ, _ := q.Neg()
		return spec.SideBuy, absQ
	}
	return spec.SideSell, q
}

func flattenGLForCtx(fc flattenCtx) (*ledger.GLControl, bool) {
	if fc.sleeves != nil && fc.sleeves.PhysicalGL != nil {
		return fc.sleeves.PhysicalGL, true
	}
	return fc.state.Account(fc.realm)
}

type multiFlattenReq struct {
	wal      *FramedLog
	recs     []WALRecord
	reg      *spec.Registry
	interner spec.MutableInterner
	snap     RealmSnapshot
	req      EmergencyFlattenRequest
	exec     ExecutionPort
	ids      []spec.InstrumentID
}

func restoreOfflineMultiHost(r multiFlattenReq) (*MultiSleeveHost, error) {
	host, err := NewMultiSleeveHost(r.req.Realm, r.reg, r.interner, r.req.AssetSpecProvider)
	if err != nil {
		return nil, err
	}
	host.AlertSink = r.req.AlertSink
	if glSnap, ok := r.snap.Accounts[r.req.Realm]; ok {
		if err := host.PhysicalGL.Restore(glSnap); err != nil {
			return nil, err
		}
	}
	if ids := r.snap.AppliedLedgerEventIDs[r.req.Realm]; ids != nil {
		host.AppliedEventIDs = maps.Clone(ids)
	}
	marginRules := map[spec.VenueID]spec.MarginRule{
		r.req.Realm.VenueID: lookupMarginRule(r.req.AssetSpecProvider, r.req.Realm.VenueID),
	}
	for sid, ss := range r.snap.Sleeves {
		rcfg := runtime.RunConfig{
			Mode: runtime.RunModeOnline, Registry: r.reg, Interner: r.interner,
			DefaultRealm: r.req.Realm, DefaultSleeveID: sid,
			AssetSpecProvider: r.req.AssetSpecProvider, MarginRules: marginRules,
		}
		st, err := runtime.NewRuntimeState(rcfg, noopFlattenStrategy{})
		if err != nil {
			return nil, err
		}
		if err := st.Restore(ss.RuntimeState); err != nil {
			return nil, err
		}
		host.Sleeves[sid] = &SleeveHost{SleeveID: sid, StrategyID: ss.StrategyID, State: st}
	}
	return host, replayMultiOfflineRecords(host, r.recs)
}

func replayMultiOfflineRecords(host *MultiSleeveHost, recs []WALRecord) error {
	for _, rec := range recs {
		if rec.Kind == WALKindSleeveQueue {
			if err := host.Queue.ReplayRecord(rec); err != nil {
				return err
			}
			continue
		}
		if err := replayMultiSleeveRecord(host, rec); err != nil {
			return err
		}
	}
	return nil
}

func runMultiOfflineFlatten(ctx context.Context, r multiFlattenReq) (EmergencyFlattenResult, error) {
	host, err := restoreOfflineMultiHost(r)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	lastRec := maps.Clone(r.snap.LastReconciledLedgerUs)
	if lastRec == nil {
		lastRec = make(map[spec.Realm]int64)
	}
	if err := RunStep2Reconcile(ctx, &Step2Context{
		Realm: r.req.Realm, WAL: r.wal, Interner: r.interner, Registry: r.reg,
		Exec: r.exec, AlertSink: r.req.AlertSink, Universe: r.ids, LastReconciledLedgerUs: lastRec, Sleeves: host,
	}); err != nil {
		return EmergencyFlattenResult{}, err
	}
	nowUs := time.Now().UTC().UnixMicro()
	sent, err := flattenAllHostSleeves(ctx, multiFlattenExecReq{
		host: host, wal: r.wal, reg: r.reg, exec: r.exec, alert: r.req.AlertSink,
		slip: defaultSlippage(r.req.MaxSlippageBps), nowUs: nowUs,
	})
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	rem, err := countRemainingBrokerPositions(ctx, r.exec)
	if err != nil {
		return EmergencyFlattenResult{}, err
	}
	return EmergencyFlattenResult{FlattenedOrders: sent, RemainingPositions: map[spec.Realm]int{r.req.Realm: rem}, OfflinePath: true}, nil
}

type forceFlattenReportArgs struct {
	realmDir string
	realm    spec.Realm
	nowUs    int64
	sent     int
	rem      int
}

func writeForceFlattenJSON(a forceFlattenReportArgs) error {
	raw, err := json.Marshal(struct {
		Realm              string `json:"realm"`
		AvailUs            int64  `json:"avail_us"`
		FlattenedOrders    int    `json:"flattened_orders"`
		RemainingPositions int    `json:"remaining_positions"`
	}{Realm: a.realm.String(), AvailUs: a.nowUs, FlattenedOrders: a.sent, RemainingPositions: a.rem})
	if err != nil {
		return err
	}
	return forward.WriteFileAtomic(filepath.Join(a.realmDir, "force_venue_flatten.json"), raw, 0o600, 0o700)
}
