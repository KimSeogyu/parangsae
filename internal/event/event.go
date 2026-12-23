package event

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Family string

const (
	FamilyTender     Family = "tender"
	FamilyRights     Family = "rights"
	FamilyBuyback    Family = "buyback"
	FamilyContract   Family = "contract"
	FamilyOwnership  Family = "ownership"
	FamilyMezzanine  Family = "mezzanine"
	FamilyGovernance Family = "governance"
	FamilyAdmin      Family = "admin"
)

type ParsedDisclosure struct {
	Family      Family
	RceptNo     string
	Supersedes  string
	StockCode   string
	ReportName  string
	EventDate   timeline.Date
	AvailableTs timeline.AvailableTs
	Unread      string
	Detail      any
}

func (d ParsedDisclosure) Clone() any {
	d.Detail = timeline.ClonePayload(d.Detail)
	return d
}

func (d *ParsedDisclosure) ClonePtr() any {
	if d == nil {
		return (*ParsedDisclosure)(nil)
	}
	cp := *d
	cp.Detail = timeline.ClonePayload(cp.Detail)
	return &cp
}

type DisclosureInput struct {
	RceptNo    string
	RceptDt    string
	StockCode  string
	CorpName   string
	ReportName string
	PlainText  string
}

type Parser interface {
	Family() Family
	Matches(reportName string) bool
	Parse(in DisclosureInput) (ParsedDisclosure, error)
}

func ToDisclosureFact(d ParsedDisclosure, seq uint64) timeline.Fact {
	evTs := timeline.NewEventTs(d.EventDate.KSTMarketCloseMicros())
	avTs := d.AvailableTs
	if avTs.Micros() == 0 {
		avTs = timeline.NewAvailableTs(d.EventDate.KSTMarketCloseMicros())
	}
	return timeline.Fact{
		TS: timeline.Timestamps{
			Event:     evTs,
			Available: avTs,
			Received:  timeline.NewReceivedTs(avTs.Micros()),
		},
		Seq:    seq,
		Symbol: d.StockCode,
		Kind:   timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{
			RceptNo:     d.RceptNo,
			Supersedes:  d.Supersedes,
			StockCode:   d.StockCode,
			ReportName:  d.ReportName,
			EventTs:     evTs,
			AvailableTs: avTs,
			Payload:     d.StreamPayload(),
		},
	}
}

func IsValidRceptNoDigits(cand string) bool {
	if len(cand) != 14 {
		return false
	}
	for i := 0; i < 14; i++ {
		if cand[i] < '0' || cand[i] > '9' {
			return false
		}
	}
	dt, err := timeline.ParseDate(cand[:8])
	if err != nil {
		return false
	}
	return dt.Year() >= 1990 && dt.Year() <= 2100
}

func IsAttachmentOnlyAmendment(reportName string) bool {
	return strings.Contains(reportName, "[첨부정정]")
}

func IsAmendmentTitle(reportName string) bool {
	return strings.Contains(reportName, "정정") ||
		strings.Contains(reportName, "발행조건확정")
}
