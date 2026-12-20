package event

import (
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type Family string

const (
	FamilyTender  Family = "tender"
	FamilyRights  Family = "rights"
	FamilyBuyback Family = "buyback"
	FamilyAdmin   Family = "admin"
)

type ParsedDisclosure struct {
	Family      Family
	RceptNo     string
	Supersedes  string
	StockCode   string
	ReportName  string
	EventDate   timeline.Date
	AvailableTs timeline.AvailableTs
	Detail      any
}

type Parser interface {
	Family() Family
	Matches(reportName string) bool
	Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ParsedDisclosure, error)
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
			Payload:     d.Detail,
		},
	}
}
