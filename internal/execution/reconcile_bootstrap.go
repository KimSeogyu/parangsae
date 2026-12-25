package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func CheckRealmEmptyForBootstrap(realmDir string) error {
	if _, err := os.Lstat(RealmSnapshotPath(realmDir)); err == nil {
		return UsageError("bootstrap-from-broker requires empty realm (snapshot.json exists)")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(RealmActiveWALPath(realmDir)); err == nil {
		return UsageError("bootstrap-from-broker requires empty realm (active WAL exists)")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	segs, err := ListRotatedSegments(RealmWALDir(realmDir), "realm")
	if err != nil {
		return err
	}
	if len(segs) > 0 {
		return UsageError("bootstrap-from-broker requires empty realm (rotated WAL segments exist)")
	}
	return nil
}

type BootstrapBuildReq struct {
	Realm             spec.Realm
	DefaultSleeveID   string
	Universe          []spec.InstrumentID
	Boards            map[spec.InstrumentID]spec.Board
	Registry          *spec.Registry
	AssetSpecProvider spec.AssetSpecProvider
	SleeveAllocations map[string]map[spec.AssetID]fixed.Int128
	NowUs             int64
}

func BuildBootstrapFromBroker(ctx context.Context, exec ExecutionPort, req BootstrapBuildReq) (ledger.BootstrapRequest, AccountBalanceReport, error) {
	openOrders, err := exec.QueryOpenOrders(ctx, req.Universe)
	if err != nil {
		return ledger.BootstrapRequest{}, AccountBalanceReport{}, err
	}
	if len(openOrders) > 0 {
		return ledger.BootstrapRequest{}, AccountBalanceReport{}, UsageError(fmt.Sprintf("bootstrap refused: %d open orders exist on venue", len(openOrders)))
	}
	bal, positions, err := exec.QueryAccountState(ctx, req.Universe)
	if err != nil {
		return ledger.BootstrapRequest{}, AccountBalanceReport{}, err
	}
	settled, unsettled, err := validateBootstrapBalances(req.Realm, bal)
	if err != nil {
		return ledger.BootstrapRequest{}, AccountBalanceReport{}, err
	}
	if err := validateSleeveAllocationsCap(settled, req.SleeveAllocations); err != nil {
		return ledger.BootstrapRequest{}, AccountBalanceReport{}, err
	}
	bootPos, err := convertBootstrapPositions(req, positions)
	if err != nil {
		return ledger.BootstrapRequest{}, AccountBalanceReport{}, err
	}
	defSleeve := req.DefaultSleeveID
	if len(req.SleeveAllocations) > 0 {
		defSleeve = ""
	}
	return ledger.BootstrapRequest{
		AvailUs:           req.NowUs,
		DefaultSleeveID:   defSleeve,
		SettledBalances:   settled,
		UnsettledBalances: unsettled,
		SleeveAllocations: req.SleeveAllocations,
		Positions:         bootPos,
		Correlation:       spec.CorrelationEnvelope{Realm: req.Realm, SleeveID: defSleeve},
	}, bal, nil
}

func validateBootstrapBalances(realm spec.Realm, bal AccountBalanceReport) (map[spec.AssetID]fixed.Int128, map[spec.AssetID]fixed.Int128, error) {
	if len(bal.ProjectedTotal) > 0 {
		return validateKISBootstrapBalances(bal)
	}
	settled := make(map[spec.AssetID]fixed.Int128, len(bal.Cash))
	for a, v := range bal.Cash {
		if v.Sign() < 0 && realm.VenueID == spec.VenueIDKRX {
			return nil, nil, UsageError(fmt.Sprintf("negative cash %s on %s", v, a))
		}
		settled[a] = v
	}
	unsettled := make(map[spec.AssetID]fixed.Int128, len(bal.Unsettled))
	for a, v := range bal.Unsettled {
		if !v.IsZero() {
			unsettled[a] = v
		}
	}
	return settled, unsettled, nil
}

func validateKISBootstrapBalances(bal AccountBalanceReport) (map[spec.AssetID]fixed.Int128, map[spec.AssetID]fixed.Int128, error) {
	settled := make(map[spec.AssetID]fixed.Int128, len(bal.Cash))
	for asset, cash := range bal.Cash {
		proj, hasProj := bal.ProjectedTotal[asset]
		if !hasProj || proj.Sign() < 0 || cash.Sign() < 0 || cash.Cmp(proj) != 0 {
			return nil, nil, UsageError(fmt.Sprintf("KIS bootstrap requires settled cash == projected_total >= 0 for %s (cash=%s projected=%s)", asset, cash, proj))
		}
		settled[asset] = cash
	}
	for asset, proj := range bal.ProjectedTotal {
		if _, seen := bal.Cash[asset]; !seen && !proj.IsZero() {
			return nil, nil, UsageError(fmt.Sprintf("KIS bootstrap unsettled projected_total %s for %s", proj, asset))
		}
	}
	return settled, nil, nil
}

func validateSleeveAllocationsCap(settled map[spec.AssetID]fixed.Int128, allocs map[string]map[spec.AssetID]fixed.Int128) error {
	if len(allocs) == 0 {
		return nil
	}
	sums := make(map[spec.AssetID]fixed.Int128)
	for _, byAsset := range allocs {
		for asset, amt := range byAsset {
			if amt.Sign() < 0 {
				return UsageError(fmt.Sprintf("negative allocated_capital for %s", asset))
			}
			var err error
			if sums[asset], err = sums[asset].Add(amt); err != nil {
				return UsageError(err.Error())
			}
		}
	}
	for asset, total := range sums {
		if total.Cmp(settled[asset]) > 0 {
			return UsageError(fmt.Sprintf("sum sleeve allocated_capital %s > broker settled %s for %s", total, settled[asset], asset))
		}
	}
	return nil
}

func convertBootstrapPositions(req BootstrapBuildReq, positions []VenuePositionReport) ([]ledger.BootstrapPosition, error) {
	if len(positions) == 0 {
		return nil, nil
	}
	if len(req.SleeveAllocations) > 0 {
		return nil, UsageError("multi-sleeve bootstrap with pre-existing broker positions is unsupported")
	}
	venue, err := req.Registry.Venue(req.Realm.VenueID)
	if err != nil {
		return nil, UsageError(err.Error())
	}
	rule := lookupMarginRule(req.AssetSpecProvider, req.Realm.VenueID)
	out := make([]ledger.BootstrapPosition, 0, len(positions))
	for _, p := range positions {
		if p.SignedQty.IsZero() {
			continue
		}
		im := p.InitialMargin
		if p.InstrumentID.MarketType == spec.MarketPerp && p.MarginMode == spec.MarginCross && im.IsZero() {
			im, err = computeCrossBootstrapIM(req, venue, rule, p)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, ledger.BootstrapPosition{
			SleeveID:       req.DefaultSleeveID,
			InstrumentID:   p.InstrumentID,
			SignedQty:      p.SignedQty,
			AvgEntry:       p.EntryPrice,
			IsolatedLocked: p.IsolatedLocked,
			InitialMargin:  im,
			MarginMode:     p.MarginMode,
		})
	}
	return out, nil
}

func computeCrossBootstrapIM(req BootstrapBuildReq, venue spec.VenueSpec, rule spec.MarginRule, p VenuePositionReport) (fixed.Int128, error) {
	listing, err := req.Registry.ListingAt(p.InstrumentID, req.Boards[p.InstrumentID], req.NowUs)
	if err != nil {
		return fixed.Int128{}, UsageError(err.Error())
	}
	markPx := p.MarkPrice
	if markPx.Sign() <= 0 {
		markPx = p.EntryPrice
	}
	if markPx.Sign() <= 0 {
		return fixed.Int128{}, UsageError(fmt.Sprintf("missing mark/entry price for cross perp bootstrap %s", p.InstrumentID))
	}
	return evalRuleIM(rule, spec.MarginContext{
		Realm: req.Realm, Venue: venue, Listing: listing, MarginMode: spec.MarginCross,
		PositionQty: p.SignedQty, MarkPrice: markPx,
	})
}

func VerifyBrokerFlatWhenNotBootstrapping(ctx context.Context, exec ExecutionPort, ids []spec.InstrumentID) error {
	bal, positions, err := exec.QueryAccountState(ctx, ids)
	if err != nil {
		return err
	}
	for a, v := range bal.Cash {
		if !v.IsZero() {
			return UsageError(fmt.Sprintf("non-zero broker cash %s=%s on fresh realm without --bootstrap-from-broker", a, v))
		}
	}
	for a, v := range bal.Unsettled {
		if !v.IsZero() {
			return UsageError(fmt.Sprintf("non-zero broker unsettled %s=%s on fresh realm without --bootstrap-from-broker", a, v))
		}
	}
	for _, p := range positions {
		if !p.SignedQty.IsZero() {
			return UsageError(fmt.Sprintf("non-zero broker position %s=%s on fresh realm without --bootstrap-from-broker", p.InstrumentID, p.SignedQty))
		}
	}
	return nil
}

func buildBootstrapLedgerFact(req ledger.BootstrapRequest, nowUs int64, eventID string) (timeline.Fact, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return timeline.Fact{}, err
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator,
		ReasonCode:    "bootstrap",
		RealmKey:      req.Correlation.Realm.String(),
		SleeveID:      req.DefaultSleeveID,
		VenueEventID:  eventID,
		RawJSON:       raw,
	}), nil
}
