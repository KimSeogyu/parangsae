package rights

import "github.com/KimSeogyu/parangsae/internal/event"

var (
	newSharesLabel      = event.NewFormLabel("신주의 종류와 주식수", "신주의 종류와 수", "신주의 수")
	issuePriceLabel     = event.NewFormLabel("신주 발행가액")
	confirmedPriceLabel = event.NewFormLabel("확정발행가액", "확정발행가")
	plannedPriceLabel   = event.NewFormLabel("예정발행가액", "예정발행가")
	recordDateLabel     = event.NewFormLabel("신주배정기준일")
)

func statesNoIssuePrice(form string) bool {
	return issuePriceLabel.StatesNone(form) || (confirmedPriceLabel.StatesNone(form) && plannedPriceLabel.StatesNone(form))
}

func unreadTerms(doc RightsOfferingDoc, plainText string) string {
	if doc.IsWithdrawn {
		return ""
	}
	form := event.RestatedBody(plainText)
	needsRecordDate := doc.Method == MethodShareholderAllotment
	return event.UnreadFields(
		event.FieldRead{Name: "method", Read: doc.Method != MethodUnknown},
		event.FieldRead{Name: "new_shares", Read: !doc.NewShares.IsZero() || newSharesLabel.StatesNone(form)},
		event.FieldRead{Name: "issue_price", Read: !doc.IssuePrice.IsZero() || statesNoIssuePrice(form)},
		event.FieldRead{Name: "record_date", Read: !needsRecordDate || !doc.RecordDate.IsZero() || recordDateLabel.StatesNone(form)},
	)
}
