package court

import (
	"slices"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
	d.IsAmendment = !d.IsAmendment
	return d
}

func mutateContractDoc(d contract.Doc) contract.Doc {
	if d.ContractAmountKRW > 0 {
		d.ContractAmountKRW = -2
	} else {
		d.ContractAmountKRW = 1
	}
	d.IsTerminated = !d.IsTerminated
	d.IsAmendment = !d.IsAmendment
	d.SalesRatioBps = fixed.NewSignedBps(-d.SalesRatioBps.Int64() - 1)
	return d
}

func mutateOwnershipDoc(d ownership.Doc) ownership.Doc {
	if d.DeltaShares > 0 {
		d.DeltaShares = -2
	} else {
		d.DeltaShares = 1
	}
	d.IsOnMarketBuy = !d.IsOnMarketBuy
	d.IsAmendment = !d.IsAmendment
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
	d.IsAmendment = !d.IsAmendment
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
	d.IsAmendment = !d.IsAmendment
	if d.AuditOpinion == "unqualified" {
		d.AuditOpinion = "disclaimer"
	} else {
		d.AuditOpinion = "unqualified"
	}
	return d
}

func toggleOneOrTwo(v fixed.Int128) fixed.Int128 {
	one, _ := fixed.Int128FromInt(1)
	two, _ := fixed.Int128FromInt(2)
	if v.Cmp(one) == 0 {
		return two
	}
	return one
}

func mutateTenderOfferDoc(d tender.OfferDoc) tender.OfferDoc {
	d.OfferPrice = toggleOneOrTwo(d.OfferPrice)
	d.TargetShares = toggleOneOrTwo(d.TargetShares)
	d.IsCash = !d.IsCash
	d.IsShareSwap = !d.IsShareSwap
	d.IsAmendment = !d.IsAmendment
	if d.Condition == tender.ConditionUnconditionalFull {
		d.Condition = tender.ConditionPartialProRata
	} else {
		d.Condition = tender.ConditionUnconditionalFull
	}
	return d
}

func mutateTenderResultDoc(d tender.ResultDoc) tender.ResultDoc {
	d.BoughtShares = toggleOneOrTwo(d.BoughtShares)
	d.TenderedShares = toggleOneOrTwo(d.TenderedShares)
	d.WasCancelled = !d.WasCancelled
	d.IsAmendment = !d.IsAmendment
	return d
}

func mutateRightsOfferingDoc(d rights.RightsOfferingDoc) rights.RightsOfferingDoc {
	d.IssuePrice = toggleOneOrTwo(d.IssuePrice)
	d.NewShares = toggleOneOrTwo(d.NewShares)
	d.AllotRatio = toggleOneOrTwo(d.AllotRatio)
	d.IsWithdrawn = !d.IsWithdrawn
	d.IsAmendment = !d.IsAmendment
	d.ExRightsDate = mutateDateValue(d.ExRightsDate)
	if d.Method == rights.MethodShareholderAllotment {
		d.Method = rights.MethodGeneralPublic
	} else {
		d.Method = rights.MethodShareholderAllotment
	}
	return d
}

func mutateQuarantinedDoc(d event.QuarantinedDisclosure) event.QuarantinedDisclosure {
	fields := slices.Clone(d.UnreadFields)
	if slices.Contains(fields, "mutated_unread_field") {
		fields = slices.DeleteFunc(fields, func(s string) bool { return s == "mutated_unread_field" })
	} else {
		fields = append(fields, "mutated_unread_field")
	}
	slices.Sort(fields)
	d.UnreadFields = fields
	return d
}

func mutateDisclosureDetail(detail event.DisclosureDetail) (event.DisclosureDetail, bool) {
	if next, ok := mutateOperatingDisclosure(detail); ok {
		return next, true
	}
	return mutateCapitalOrEventDisclosure(detail)
}

func mutateOperatingDisclosure(detail event.DisclosureDetail) (event.DisclosureDetail, bool) {
	switch d := detail.(type) {
	case buyback.Doc:
		return mutateBuybackDoc(d), true
	case *buyback.Doc:
		if d == nil {
			return nil, false
		}
		cp := mutateBuybackDoc(*d)
		return &cp, true
	case contract.Doc:
		return mutateContractDoc(d), true
	case *contract.Doc:
		if d == nil {
			return nil, false
		}
		cp := mutateContractDoc(*d)
		return &cp, true
	case ownership.Doc:
		return mutateOwnershipDoc(d), true
	case *ownership.Doc:
		if d == nil {
			return nil, false
		}
		cp := mutateOwnershipDoc(*d)
		return &cp, true
	case event.QuarantinedDisclosure:
		return mutateQuarantinedDoc(d), true
	case *event.QuarantinedDisclosure:
		if d == nil {
			return nil, false
		}
		cp := mutateQuarantinedDoc(*d)
		return &cp, true
	default:
		return nil, false
	}
}

func mutateCapitalOrEventDisclosure(detail event.DisclosureDetail) (event.DisclosureDetail, bool) {
	if out, ok := mutateGovernanceAndMezzanine(detail); ok {
		return out, true
	}
	return mutateTenderAndRights(detail)
}

func mutateGovernanceAndMezzanine(detail event.DisclosureDetail) (event.DisclosureDetail, bool) {
	switch d := detail.(type) {
	case mezzanine.Doc:
		return mutateMezzanineDoc(d), true
	case *mezzanine.Doc:
		if d == nil {
			return nil, false
		}
		cp := mutateMezzanineDoc(*d)
		return &cp, true
	case governance.Doc:
		return mutateGovernanceDoc(d), true
	case *governance.Doc:
		if d == nil {
			return nil, false
		}
		cp := mutateGovernanceDoc(*d)
		return &cp, true
	default:
		return nil, false
	}
}

func mutateTenderAndRights(detail event.DisclosureDetail) (event.DisclosureDetail, bool) {
	switch d := detail.(type) {
	case tender.OfferDoc:
		return mutateTenderOfferDoc(d), true
	case *tender.OfferDoc:
		if d == nil {
			return nil, false
		}
		cp := mutateTenderOfferDoc(*d)
		return &cp, true
	case tender.ResultDoc:
		return mutateTenderResultDoc(d), true
	case *tender.ResultDoc:
		if d == nil {
			return nil, false
		}
		cp := mutateTenderResultDoc(*d)
		return &cp, true
	case rights.RightsOfferingDoc:
		return mutateRightsOfferingDoc(d), true
	case *rights.RightsOfferingDoc:
		if d == nil {
			return nil, false
		}
		cp := mutateRightsOfferingDoc(*d)
		return &cp, true
	default:
		return nil, false
	}
}

func mutateDisclosureFact(f timeline.Fact) (timeline.Fact, error) {
	meta, ok := f.DisclosureMeta()
	if !ok {
		return f, nil
	}
	rawJSON, _ := f.DisclosureJSON()
	detail, err := codec.DecodeDisclosure(meta, rawJSON)
	if err != nil {
		return timeline.Fact{}, err
	}
	mutated, ok := mutateDisclosureDetail(detail)
	if !ok {
		return timeline.Fact{}, codec.ErrUnsupportedDisclosureFamily
	}
	subKind, encJSON, err := codec.EncodeDisclosure(mutated)
	if err != nil {
		return timeline.Fact{}, err
	}
	meta.SubKind = subKind
	meta.Supersedes = ""
	return timeline.NewDisclosureFact(f.TS, f.InstrumentKey, meta, encJSON), nil
}

func mutateDateValue(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.MakeDate(2099, 1, 2)
	}
	return d.AddDays(1)
}
