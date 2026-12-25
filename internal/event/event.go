package event

import (
	"strings"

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

type DisclosureDetail interface {
	DisclosureFamily() Family
}

type ParsedDisclosure struct {
	Family      Family
	RceptNo     string
	Supersedes  string
	StockCode   string
	ReportName  string
	EventDate   timeline.Date
	AvailableTs int64
	Unread      string
	Detail      DisclosureDetail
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
