package main

import (
	"parangsae/internal/event"
	"parangsae/internal/ingest/opendart"
)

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
