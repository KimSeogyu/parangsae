package execution

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type SpecReconcileOpts struct {
	Interner spec.InstrumentInterner
	IDs      []spec.InstrumentID
	NowUs    int64
}

func ReconcileLiveSpecs(snap VenueMetaSnapshot, reg *spec.Registry, opts SpecReconcileOpts) error {
	if reg == nil {
		return UsageError("registry required for ReconcileLiveSpecs")
	}
	for _, id := range opts.IDs {
		if !snap.Tradable[id] {
			return UsageError(fmt.Sprintf("instrument %s not tradable on venue", id))
		}
		remote, ok := snap.Listings[id]
		if !ok {
			return UsageError(fmt.Sprintf("missing venue meta listing for %s", id))
		}
		var board spec.Board
		if opts.Interner != nil {
			board, _ = opts.Interner.BoardFor(id)
		}
		local, err := reg.ListingAt(id, board, opts.NowUs)
		if err != nil {
			return UsageError(fmt.Sprintf("local listing lookup failed for %s: %v", id, err))
		}
		if err := matchListingMeta(id, local, remote); err != nil {
			return err
		}
	}
	return nil
}

func matchListingMeta(id spec.InstrumentID, local, remote spec.ListingSpec) error {
	switch id.VenueID {
	case spec.VenueIDKRX:
		if remote.Board != local.Board || !tickTablesEqual(local.TickTable, remote.TickTable) || remote.LotStep != local.LotStep {
			return UsageError(fmt.Sprintf("KRX spec mismatch for %s", id))
		}
	case spec.VenueIDBinance:
		return matchBinanceListingMeta(id, local, remote)
	case spec.VenueIDHyperliquid:
		return matchHyperliquidListingMeta(id, local, remote)
	default:
		return UsageError(fmt.Sprintf("unsupported venue %s for spec reconcile", id.VenueID))
	}
	return nil
}

func matchBinanceListingMeta(id spec.InstrumentID, local, remote spec.ListingSpec) error {
	if remote.QuoteAsset != local.QuoteAsset || remote.LotStep != local.LotStep || remote.MinNotional != local.MinNotional {
		return UsageError(fmt.Sprintf("Binance spec mismatch for %s", id))
	}
	if len(local.TickTable) == 0 || len(remote.TickTable) == 0 || local.TickTable[0].TickSize != remote.TickTable[0].TickSize {
		return UsageError(fmt.Sprintf("Binance tick size mismatch for %s", id))
	}
	if id.MarketType == spec.MarketPerp {
		if remote.MarginAsset != local.MarginAsset || !marginTiersEqual(local.MarginTiers, remote.MarginTiers) {
			return UsageError(fmt.Sprintf("Binance perp margin mismatch for %s", id))
		}
	}
	return nil
}

func matchHyperliquidListingMeta(id spec.InstrumentID, local, remote spec.ListingSpec) error {
	if remote.QuoteAsset != local.QuoteAsset || remote.MarginAsset != local.MarginAsset ||
		remote.MarginMode != local.MarginMode || remote.LotStep != local.LotStep ||
		!tickTablesEqual(local.TickTable, remote.TickTable) || !marginTiersEqual(local.MarginTiers, remote.MarginTiers) {
		return UsageError(fmt.Sprintf("Hyperliquid spec mismatch for %s", id))
	}
	return nil
}

func tickTablesEqual(a, b []spec.TickBand) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func marginTiersEqual(a, b []spec.MarginTier) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type ReceiptCompatRequest struct {
	ReceiptPath       string
	TrialLogPath      string
	ExpectedVersions  forward.ExpectedCodeVersions
	Realm             spec.Realm
	StrategyID        string
	CanonicalSpec     string
	AssetClass        spec.AssetClass
	SelectsByFilings  bool
	ReportingCurrency spec.AssetID
	BarInterval       string
	Universe          []spec.InstrumentID
	Boards            map[spec.InstrumentID]spec.Board
	Registry          *spec.Registry
	AssetSpecProvider spec.AssetSpecProvider
	InitialCapital    map[spec.AssetID]fixed.Int128
	MaxOrderNotional  *MoneyLimit
	FX                ledgerFXLookupAlias
	IsFreshRealm      bool
	NowUs             int64
}

func VerifyReceiptAndOnlineCompatibility(req ReceiptCompatRequest) (*forward.VerifiedReceiptV2, error) {
	raw, err := os.ReadFile(req.ReceiptPath)
	if err != nil {
		return nil, UsageError(fmt.Sprintf("read receipt %s: %v", req.ReceiptPath, err))
	}
	verified, err := forward.VerifyReceipt(raw, req.ExpectedVersions, req.TrialLogPath)
	if err != nil {
		return nil, err
	}
	p := verified.Payload
	if err := checkReceiptFixedMeta(req, p); err != nil {
		return nil, err
	}
	if err := checkReceiptUniverseAndFloors(req, p); err != nil {
		return nil, err
	}
	if err := checkReceiptCapitalAndNotional(req, p); err != nil {
		return nil, err
	}
	return verified, nil
}

func checkReceiptFixedMeta(req ReceiptCompatRequest, p forward.ReceiptPayloadV2) error {
	specSHA := forward.SHA256Bytes([]byte(req.CanonicalSpec))
	if p.StrategyID != req.StrategyID {
		return UsageError(fmt.Sprintf("receipt strategy_id %q != %q", p.StrategyID, req.StrategyID))
	}
	if p.CanonicalSpecSHA256 != specSHA {
		return UsageError("receipt canonical_spec_sha256 mismatch")
	}
	if p.AssetClass != req.AssetClass || p.SelectsByFilings != req.SelectsByFilings ||
		p.ReportingCurrency != req.ReportingCurrency || p.BarInterval != req.BarInterval {
		return UsageError("receipt metadata mismatch with runtime config")
	}
	return nil
}

func checkReceiptUniverseAndFloors(req ReceiptCompatRequest, p forward.ReceiptPayloadV2) error {
	if p.SelectsByFilings {
		return checkReceiptTemplateFloors(req, p)
	}
	if len(p.Universe) != len(req.Universe) {
		return UsageError("receipt universe size mismatch")
	}
	liveSet := make(map[spec.InstrumentID]bool, len(req.Universe))
	for _, id := range req.Universe {
		liveSet[id] = true
	}
	for _, id := range p.Universe {
		if !liveSet[id] {
			return UsageError(fmt.Sprintf("receipt universe missing/extra %s", id))
		}
	}
	for _, id := range req.Universe {
		judged, ok := p.CostModel.JudgedCostFloors[id]
		if !ok {
			return UsageError(fmt.Sprintf("receipt missing judged_cost_floors for %s", id))
		}
		if err := verifyFloorAgainstListing(req, floorCheckArgs{payload: p, id: id, board: req.Boards[id], judged: judged}); err != nil {
			return err
		}
	}
	return nil
}

func checkReceiptTemplateFloors(req ReceiptCompatRequest, p forward.ReceiptPayloadV2) error {
	if len(p.CostModel.JudgedTemplateFloors) == 0 {
		return UsageError("receipt missing judged_template_floors for filing strategy")
	}
	for key, judged := range p.CostModel.JudgedTemplateFloors {
		mkt, board, ok := parseKRXTemplateKey(key)
		if !ok {
			return UsageError(fmt.Sprintf("unsupported judged_template_floors key %q", key))
		}
		probe := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mkt, NativeSymbol: "000000"}
		if err := verifyFloorAgainstListing(req, floorCheckArgs{payload: p, id: probe, board: board, judged: judged}); err != nil {
			return err
		}
	}
	return nil
}

func parseKRXTemplateKey(key string) (spec.MarketType, spec.Board, bool) {
	switch key {
	case "KRX:equity:KOSPI:*":
		return spec.MarketEquity, spec.BoardKOSPI, true
	case "KRX:equity:KOSDAQ:*":
		return spec.MarketEquity, spec.BoardKOSDAQ, true
	case "KRX:etf:ETF:*":
		return spec.MarketETF, spec.BoardETF, true
	default:
		return "", "", false
	}
}

type SessionMetaCache struct {
	checked map[spec.InstrumentID]bool
	port    ExecutionPort
	reg     *spec.Registry
	intern  spec.InstrumentInterner
	floors  map[string]forward.JudgedCostFloors
}

func NewSessionMetaCache(port ExecutionPort, reg *spec.Registry, intern spec.InstrumentInterner, floors map[string]forward.JudgedCostFloors) *SessionMetaCache {
	return &SessionMetaCache{
		checked: make(map[spec.InstrumentID]bool),
		port:    port, reg: reg, intern: intern, floors: floors,
	}
}

func (c *SessionMetaCache) EnsureDynamicSpecOK(ctx context.Context, id spec.InstrumentID, board spec.Board, nowUs int64) error {
	if c == nil || c.checked[id] {
		return nil
	}
	if len(c.floors) > 0 {
		key := fmt.Sprintf("%s:%s:%s:*", id.VenueID, id.MarketType, board)
		if _, ok := c.floors[key]; !ok {
			return UsageError(fmt.Sprintf("unjudged dynamic template %s", key))
		}
	}
	if c.port != nil {
		snap, err := c.port.FetchVenueMeta(ctx, []spec.InstrumentID{id})
		if err != nil {
			return err
		}
		if err := ReconcileLiveSpecs(snap, c.reg, SpecReconcileOpts{Interner: c.intern, IDs: []spec.InstrumentID{id}, NowUs: nowUs}); err != nil {
			return err
		}
	}
	c.checked[id] = true
	return nil
}

func effectiveSellTaxBps(l spec.ListingSpec, board spec.Board, cal spec.Calendar, nowUs int64) fixed.Bps {
	switch l.SellTaxSchedule {
	case "none":
		return fixed.BpsZero
	case "fixed":
		return l.SellTaxBps
	case "krx_equity_statutory":
		return spec.KRXSellTaxBps(board, cal.TradingDateAt(nowUs))
	default:
		return l.SellTaxBps
	}
}

func mergeAssetKeys(a, b map[spec.AssetID]fixed.Bps) []spec.AssetID {
	seen := make(map[spec.AssetID]bool, len(a)+len(b))
	var out []spec.AssetID
	for k := range a {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range b {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
