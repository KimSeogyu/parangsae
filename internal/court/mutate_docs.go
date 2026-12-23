package court

import (
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func mutateBuybackDoc(d buyback.Doc) buyback.Doc {
	if d.AmountKRW > 0 {
		d.AmountKRW = -2
	} else {
		d.AmountKRW = 1
	}
	if d.Shares > 0 {
		d.Shares = 0
	} else {
		d.Shares = 1
	}
	if d.Action == buyback.ActionCancel {
		d.Action = buyback.ActionDispose
	} else {
		d.Action = buyback.ActionCancel
	}
	d.OtherShares++
	d.Disposal.Market++
	d.Disposal.Block++
	d.Disposal.OffMarket++
	d.Disposal.Other++
	d.IsThirdPartyOrEB = !d.IsThirdPartyOrEB
	return d
}

func mutateContractDoc(d contract.Doc) contract.Doc {
	if d.ContractAmountKRW > 0 {
		d.ContractAmountKRW = -2
	} else {
		d.ContractAmountKRW = 1
	}
	d.IsTerminated = !d.IsTerminated
	d.SalesRatioBps = fixed.NewBps(-d.SalesRatioBps.Int64() - 1)
	return d
}

func mutateOwnershipDoc(d ownership.Doc) ownership.Doc {
	if d.DeltaShares > 0 {
		d.DeltaShares = -2
	} else {
		d.DeltaShares = 1
	}
	d.IsOnMarketBuy = !d.IsOnMarketBuy
	if d.Purpose == ownership.PurposeManagement {
		d.Purpose = ownership.PurposeSimple
	} else {
		d.Purpose = ownership.PurposeManagement
	}
	return d
}

func mutateMezzanineDoc(d mezzanine.Doc) mezzanine.Doc {
	if d.ConversionPrice > 0 {
		d.ConversionPrice += 100
	} else {
		d.ConversionPrice = 1000
	}
	d.IsUpwardRefix = !d.IsUpwardRefix
	d.FloorPrice++
	d.NewShares++
	return d
}

func mutateGovernanceDoc(d governance.Doc) governance.Doc {
	if d.DPS > 0 {
		d.DPS = 0
	} else {
		d.DPS = 500
	}
	d.HasCumulativeVoting = !d.HasCumulativeVoting
	d.HasShareholderProposal = !d.HasShareholderProposal
	if d.AuditOpinion == "unqualified" {
		d.AuditOpinion = "disclaimer"
	} else {
		d.AuditOpinion = "unqualified"
	}
	return d
}

func mutateDisclosureDetail(detail any, fallback string) any {
	if next, ok := mutateOperatingDocDetail(detail, fallback); ok {
		return next
	}
	if next, ok := mutateCapitalDocDetail(detail, fallback); ok {
		return next
	}
	if detail == fallback {
		return fallback + "_ALT"
	}
	return fallback
}

func mutateOperatingDocDetail(detail any, fallback string) (any, bool) {
	switch d := detail.(type) {
	case buyback.Doc:
		return mutateBuybackDoc(d), true
	case *buyback.Doc:
		if d == nil {
			return fallback, true
		}
		cp := mutateBuybackDoc(*d)
		return &cp, true
	case contract.Doc:
		return mutateContractDoc(d), true
	case *contract.Doc:
		if d == nil {
			return fallback, true
		}
		cp := mutateContractDoc(*d)
		return &cp, true
	case ownership.Doc:
		return mutateOwnershipDoc(d), true
	case *ownership.Doc:
		if d == nil {
			return fallback, true
		}
		cp := mutateOwnershipDoc(*d)
		return &cp, true
	default:
		return nil, false
	}
}

func mutateCapitalDocDetail(detail any, fallback string) (any, bool) {
	switch d := detail.(type) {
	case mezzanine.Doc:
		return mutateMezzanineDoc(d), true
	case *mezzanine.Doc:
		if d == nil {
			return fallback, true
		}
		cp := mutateMezzanineDoc(*d)
		return &cp, true
	case governance.Doc:
		return mutateGovernanceDoc(d), true
	case *governance.Doc:
		if d == nil {
			return fallback, true
		}
		cp := mutateGovernanceDoc(*d)
		return &cp, true
	default:
		return nil, false
	}
}
