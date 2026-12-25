package execution

import (
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type HedgeGroupReceiptReq struct {
	ReceiptPath           string
	TrialLogPath          string
	ExpectedVersions      forward.ExpectedCodeVersions
	Doc                   HedgeGroupConfigDoc
	StrategyID            string
	CanonicalSpec         string
	AssetClass            spec.AssetClass
	SelectsByFilings      bool
	Registry              *spec.Registry
	AssetSpecProvider     spec.AssetSpecProvider
	MemberInitialCapitals map[spec.Realm]map[spec.AssetID]fixed.Int128
	FX                    ledgerFXLookupAlias
	IsFreshRealm          bool
	NowUs                 int64
}

func VerifyHedgeGroupReceiptCompatibility(req HedgeGroupReceiptReq) (*forward.VerifiedReceiptV2, error) {
	raw, err := os.ReadFile(req.ReceiptPath)
	if err != nil {
		return nil, UsageError(fmt.Sprintf("read receipt %s: %v", req.ReceiptPath, err))
	}
	verified, err := forward.VerifyReceipt(raw, req.ExpectedVersions, req.TrialLogPath)
	if err != nil {
		return nil, err
	}
	if err := verifyHedgeGroupPayload(req, verified.Payload); err != nil {
		return nil, err
	}
	return verified, nil
}

func verifyHedgeGroupPayload(req HedgeGroupReceiptReq, p forward.ReceiptPayloadV2) error {
	allIDs, boards := groupUniverseAndBoards(req.Doc)
	baseReq := ReceiptCompatRequest{
		ReceiptPath: req.ReceiptPath, TrialLogPath: req.TrialLogPath, ExpectedVersions: req.ExpectedVersions,
		StrategyID: req.StrategyID, CanonicalSpec: req.CanonicalSpec, AssetClass: req.AssetClass,
		SelectsByFilings: req.SelectsByFilings, ReportingCurrency: req.Doc.ReportingCurrency,
		BarInterval: req.Doc.BarInterval, Universe: allIDs, Boards: boards, Registry: req.Registry,
		AssetSpecProvider: req.AssetSpecProvider, FX: req.FX, IsFreshRealm: req.IsFreshRealm, NowUs: req.NowUs,
	}
	if err := checkReceiptFixedMeta(baseReq, p); err != nil {
		return err
	}
	if err := checkReceiptUniverseAndFloors(baseReq, p); err != nil {
		return err
	}
	initRep, err := fixed.ParseInt128(p.InitialCapitalReporting)
	if err != nil || initRep.Sign() <= 0 {
		return UsageError("invalid receipt initial_capital_reporting")
	}
	if err := checkHedgeGroupCapitals(req, p, initRep); err != nil {
		return err
	}
	for i := range req.Doc.Legs {
		if err := checkLegMaxOrderNotionalCap(baseReq, p, req.Doc.Legs[i], initRep); err != nil {
			return err
		}
	}
	return nil
}

func checkLegMaxOrderNotionalCap(req ReceiptCompatRequest, p forward.ReceiptPayloadV2, leg HedgeGroupLegConfig, initRep fixed.Int128) error {
	orderRep, err := ConvertViaFX(leg.MaxOrderNotional.Amount, leg.MaxOrderNotional.Asset, p.ReportingCurrency, req.FX)
	if err != nil {
		return UsageError(fmt.Sprintf("convert max_order_notional: %v", err))
	}
	capRep := initRep
	if maxLev := legCapMultiplier(p, leg); maxLev.Cmp(fixed.ScaleInt128) > 0 {
		if scaled, err := initRep.MulDivFloor(maxLev, fixed.ScaleInt128); err == nil {
			capRep = scaled
		}
	}
	if orderRep.Cmp(capRep) > 0 {
		return UsageError(fmt.Sprintf("leg %s max_order_notional %s exceeds cap %s", leg.InstrumentID, orderRep, capRep))
	}
	return nil
}

func legCapMultiplier(p forward.ReceiptPayloadV2, leg HedgeGroupLegConfig) fixed.Int128 {
	if leg.InstrumentID.MarketType == spec.MarketSpot {
		return fixed.ScaleInt128
	}
	jf, ok := findLegJudgedFloor(p, leg)
	if !ok {
		return fixed.ScaleInt128
	}
	maxLev, hasMargin := floorMaxLeverage(jf)
	if !hasMargin || maxLev.Cmp(fixed.ScaleInt128) <= 0 {
		return fixed.ScaleInt128
	}
	return maxLev
}

func findLegJudgedFloor(p forward.ReceiptPayloadV2, leg HedgeGroupLegConfig) (forward.JudgedCostFloors, bool) {
	if jf, ok := p.CostModel.JudgedCostFloors[leg.InstrumentID]; ok {
		return jf, true
	}
	if p.SelectsByFilings && leg.InstrumentID.VenueID == spec.VenueIDKRX {
		for k, jf := range p.CostModel.JudgedTemplateFloors {
			mkt, board, ok := parseKRXTemplateKey(k)
			if ok && mkt == leg.InstrumentID.MarketType && (leg.Board == "" || board == leg.Board) {
				return jf, true
			}
		}
	}
	return forward.JudgedCostFloors{}, false
}

func matchHyperliquidListingMeta(id spec.InstrumentID, local, remote spec.ListingSpec) error {
	if remote.QuoteAsset != local.QuoteAsset || remote.MarginAsset != local.MarginAsset ||
		remote.MarginMode != local.MarginMode || remote.LotStep != local.LotStep ||
		!tickTablesEqual(local.TickTable, remote.TickTable) {
		return UsageError(fmt.Sprintf("Hyperliquid spec mismatch for %s", id))
	}
	return matchHyperliquidMarginTiers(id, local.MarginTiers, remote.MarginTiers)
}

func matchHyperliquidMarginTiers(id spec.InstrumentID, local, remote []spec.MarginTier) error {
	if len(remote) == 0 {
		return UsageError(fmt.Sprintf("Hyperliquid margin tiers missing for %s", id))
	}
	if len(remote) > 1 || remote[0].MaxNotional.Sign() > 0 {
		if !marginTiersEqual(local, remote) {
			return UsageError(fmt.Sprintf("Hyperliquid margin tiers mismatch for %s", id))
		}
		return nil
	}
	if len(local) != 1 || remote[0].MaxLeverage.Sign() <= 0 || remote[0].MaxLeverage.Cmp(local[0].MaxLeverage) != 0 {
		return UsageError(fmt.Sprintf("Hyperliquid single-tier leverage mismatch for %s", id))
	}
	imrRaw, err := fixed.Int128FromRaw(fixed.BpsDenom).MulDivCeil(fixed.ScaleInt128, remote[0].MaxLeverage)
	if err != nil {
		return UsageError(fmt.Sprintf("Hyperliquid tier IMR math error for %s: %v", id, err))
	}
	imrBps, err := imrRaw.RawToInt64()
	if err != nil {
		return UsageError(fmt.Sprintf("Hyperliquid tier IMR overflow for %s: %v", id, err))
	}
	mmrRaw, err := imrRaw.MulDivCeil(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
	if err != nil {
		return UsageError(fmt.Sprintf("Hyperliquid tier MMR math error for %s: %v", id, err))
	}
	mmrBps, err := mmrRaw.RawToInt64()
	if err != nil {
		return UsageError(fmt.Sprintf("Hyperliquid tier MMR overflow for %s: %v", id, err))
	}
	if local[0].IMRBps.Int64() != imrBps || local[0].MMRBps.Int64() != mmrBps {
		return UsageError(fmt.Sprintf("Hyperliquid derived IMR/MMR mismatch for %s", id))
	}
	return nil
}

func checkHedgeGroupCapitals(req HedgeGroupReceiptReq, p forward.ReceiptPayloadV2, initRep fixed.Int128) error {
	if !req.IsFreshRealm || len(req.MemberInitialCapitals) == 0 {
		return nil
	}
	byRealm := legsByRealm(req.Doc)
	totalCaps := make(map[spec.AssetID]fixed.Int128)
	for r, caps := range req.MemberInitialCapitals {
		ids := legIDs(byRealm[r])
		mktSet := marketTypeSetForUniverse(ids)
		if err := checkNativeCapitalCapMap(r.VenueID, mktSet, caps, p); err != nil {
			return err
		}
		for asset, amt := range caps {
			totalCaps[asset], _ = totalCaps[asset].Add(amt)
		}
	}
	totalRep, err := sumCapitalInReporting(totalCaps, p.ReportingCurrency, req.FX)
	if err != nil {
		return UsageError(fmt.Sprintf("convert hedge group initial capital: %v", err))
	}
	if totalRep.Cmp(initRep) > 0 {
		return UsageError(fmt.Sprintf("hedge group capital %s exceeds receipt initial_capital_reporting %s", totalRep, initRep))
	}
	return nil
}

func groupUniverseAndBoards(doc HedgeGroupConfigDoc) ([]spec.InstrumentID, map[spec.InstrumentID]spec.Board) {
	seen := make(map[spec.InstrumentID]bool, len(doc.Legs))
	ids := make([]spec.InstrumentID, 0, len(doc.Legs))
	boards := make(map[spec.InstrumentID]spec.Board)
	for _, leg := range doc.Legs {
		if !seen[leg.InstrumentID] {
			seen[leg.InstrumentID] = true
			ids = append(ids, leg.InstrumentID)
		}
		if leg.Board != "" {
			boards[leg.InstrumentID] = leg.Board
		}
	}
	return sortedIDs(ids), boards
}

func legIDs(legs []HedgeGroupLegConfig) []spec.InstrumentID {
	seen := make(map[spec.InstrumentID]bool, len(legs))
	out := make([]spec.InstrumentID, 0, len(legs))
	for _, l := range legs {
		if !seen[l.InstrumentID] {
			seen[l.InstrumentID] = true
			out = append(out, l.InstrumentID)
		}
	}
	return sortedIDs(out)
}
