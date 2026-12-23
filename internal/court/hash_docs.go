package court

import (
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
)

func hashEventDocPayload(h *streamHasher, payload any) bool {
	if hashOfferOrRightsPayload(h, payload) {
		return true
	}
	if hashCorporateDocPayload(h, payload) {
		return true
	}
	return hashCapitalDocPayload(h, payload)
}

func hashOfferOrRightsPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case tender.OfferDoc:
		hashTenderOffer(h, p)
	case *tender.OfferDoc:
		if p == nil {
			hashStr(h, "nil_tender_offer")
			return true
		}
		hashTenderOffer(h, *p)
	case tender.ResultDoc:
		hashTenderResult(h, p)
	case *tender.ResultDoc:
		if p == nil {
			hashStr(h, "nil_tender_result")
			return true
		}
		hashTenderResult(h, *p)
	case rights.RightsOfferingDoc:
		hashRightsOffering(h, p)
	case *rights.RightsOfferingDoc:
		if p == nil {
			hashStr(h, "nil_rights_offering")
			return true
		}
		hashRightsOffering(h, *p)
	default:
		return false
	}
	return true
}

func hashCorporateDocPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case buyback.Doc:
		hashBuybackDoc(h, p)
	case *buyback.Doc:
		if p == nil {
			hashStr(h, "nil_buyback_doc")
			return true
		}
		hashBuybackDoc(h, *p)
	case contract.Doc:
		hashContractDoc(h, p)
	case *contract.Doc:
		if p == nil {
			hashStr(h, "nil_contract_doc")
			return true
		}
		hashContractDoc(h, *p)
	case ownership.Doc:
		hashOwnershipDoc(h, p)
	case *ownership.Doc:
		if p == nil {
			hashStr(h, "nil_ownership_doc")
			return true
		}
		hashOwnershipDoc(h, *p)
	default:
		return false
	}
	return true
}

func hashCapitalDocPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case mezzanine.Doc:
		hashMezzanineDoc(h, p)
	case *mezzanine.Doc:
		if p == nil {
			hashStr(h, "nil_mezzanine_doc")
			return true
		}
		hashMezzanineDoc(h, *p)
	case governance.Doc:
		hashGovernanceDoc(h, p)
	case *governance.Doc:
		if p == nil {
			hashStr(h, "nil_governance_doc")
			return true
		}
		hashGovernanceDoc(h, *p)
	default:
		return false
	}
	return true
}

func hashTenderOffer(h *streamHasher, p tender.OfferDoc) {
	hashStr(h, "tender_offer")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.CorpName)
	hashStr(h, p.ReportName)
	hashBool(h, p.IsCash)
	hashBool(h, p.IsShareSwap)
	hashBool(h, p.IsPreferred)
	hashInt64(h, p.OfferPrice.Ticks())
	hashInt64(h, p.TargetShares.Ticks())
	hashInt64(h, p.TargetPctBps.Int64())
	hashStr(h, string(p.Condition))
	hashStr(h, p.StartDate.ISO())
	hashStr(h, p.EndDate.ISO())
	hashStr(h, p.SettleDate.ISO())
	hashBool(h, p.IsAmendment)
}

func hashTenderResult(h *streamHasher, p tender.ResultDoc) {
	hashStr(h, "tender_result")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.CorpName)
	hashStr(h, p.ReportName)
	hashInt64(h, p.OfferPrice.Ticks())
	hashInt64(h, p.TargetShares.Ticks())
	hashInt64(h, p.TenderedShares.Ticks())
	hashInt64(h, p.BoughtShares.Ticks())
	hashBool(h, p.WasCancelled)
	hashBool(h, p.IsAmendment)
}

func hashRightsOffering(h *streamHasher, p rights.RightsOfferingDoc) {
	hashStr(h, "rights_offering")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.CorpName)
	hashStr(h, p.ReportName)
	hashStr(h, string(p.Method))
	hashInt64(h, p.NewShares.Ticks())
	hashInt64(h, p.IssuePrice.Ticks())
	hashStr(h, p.RecordDate.ISO())
	hashStr(h, p.ExRightsDate.ISO())
	hashInt64(h, p.AllotRatioTicks)
	hashInt64(h, p.DiscountBps.Int64())
	hashBool(h, p.IsPreferred)
	hashBool(h, p.IsAmendment)
	hashBool(h, p.IsWithdrawn)
}

func hashBuybackDoc(h *streamHasher, p buyback.Doc) {
	hashStr(h, "buyback_doc")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashStr(h, string(p.Action))
	hashInt64(h, p.Shares)
	hashInt64(h, p.OtherShares)
	hashInt64(h, p.AmountKRW)
	hashStr(h, p.StartDate.ISO())
	hashStr(h, p.EndDate.ISO())
	hashStr(h, p.CancelDate.ISO())
	hashInt64(h, p.Disposal.Market)
	hashInt64(h, p.Disposal.Block)
	hashInt64(h, p.Disposal.OffMarket)
	hashInt64(h, p.Disposal.Other)
	hashBool(h, p.IsThirdPartyOrEB)
	hashBool(h, p.IsAmendment)
}

func hashContractDoc(h *streamHasher, p contract.Doc) {
	hashStr(h, "contract_doc")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashInt64(h, p.ContractAmountKRW)
	hashInt64(h, p.PrevSalesKRW)
	hashBool(h, p.HasPrevSales)
	hashInt64(h, p.SalesRatioBps.Int64())
	hashStr(h, p.StartDate.ISO())
	hashStr(h, p.EndDate.ISO())
	hashBool(h, p.IsTerminated)
	hashBool(h, p.IsAmendment)
}

func hashOwnershipDoc(h *streamHasher, p ownership.Doc) {
	hashStr(h, "ownership_doc")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashStr(h, string(p.Kind))
	hashStr(h, string(p.Purpose))
	hashStr(h, p.HolderName)
	hashInt64(h, p.PrevRatioBps.Int64())
	hashInt64(h, p.CurrRatioBps.Int64())
	hashInt64(h, p.DeltaShares)
	hashBool(h, p.IsOnMarketBuy)
	hashBool(h, p.IsAmendment)
}

func hashMezzanineDoc(h *streamHasher, p mezzanine.Doc) {
	hashStr(h, "mezzanine_doc")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashStr(h, string(p.Bond))
	hashStr(h, string(p.Kind))
	hashInt64(h, p.PrincipalKRW)
	hashInt64(h, p.ConversionPrice)
	hashInt64(h, p.PrevPrice)
	hashInt64(h, p.FloorPrice)
	hashInt64(h, p.FloorRefixBps.Int64())
	hashInt64(h, p.NewShares)
	hashStr(h, p.ListingDate.ISO())
	hashBool(h, p.IsUpwardRefix)
	hashBool(h, p.IsAmendment)
}

func hashGovernanceDoc(h *streamHasher, p governance.Doc) {
	hashStr(h, "governance_doc")
	hashStr(h, p.RceptNo)
	hashStr(h, p.RceptDate.ISO())
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashStr(h, string(p.Kind))
	hashStr(h, p.RecordDate.ISO())
	hashInt64(h, p.DPS)
	hashBool(h, p.HasCumulativeVoting)
	hashBool(h, p.HasShareholderProposal)
	hashStr(h, p.AuditOpinion)
	hashBool(h, p.IsAmendment)
}
