package main

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

func liveFilingMayRevise(later, earlier opendart.ListItem) bool {
	revises := event.IsAmendmentTitle(later.ReportNm) || strings.Contains(later.ReportNm, "철회")
	return revises && opendart.MaySucceed(later, earlier)
}

func (st *liveRuntimeState) unreadRevisionOf(filing opendart.ListItem) string {
	newest := ""
	for rc, f := range st.filings {
		if f.status == liveFilingAwaitingDocument && liveFilingMayRevise(f.item, filing) {
			newest = max(newest, rc)
		}
	}
	return newest
}

func (st *liveRuntimeState) citesAnotherOffer(entryRc, citedRc string) bool {
	cited, booked := st.filings[citedRc]
	rootRc := st.lineageRoot(entryRc)
	root := st.filings[rootRc].item
	mayAmendCited := event.IsAmendmentTitle(root.ReportNm) && opendart.MaySucceed(root, cited.item)
	return booked && st.lineageRoot(citedRc) != rootRc && !mayAmendCited
}

func (st *liveRuntimeState) unlinkedWithdrawalMayEnd(entryRc string, withdrawal opendart.ListItem, citedRc string) bool {
	return opendart.MaySucceed(withdrawal, st.filings[entryRc].item) && !st.citesAnotherOffer(entryRc, citedRc)
}
