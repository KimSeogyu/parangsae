package main

import (
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2LiveEntryWaitsForAnUnreadRevisionOfTheSameOffer(t *testing.T) {
	for _, tc := range []struct {
		name, reportNm, filer string
		xml                   func(offer opendart.ListItem) string
		enteredBefore         bool
		entersRevision        bool
	}{
		{"withdrawn", "공개매수철회신고서", "갑홀딩스", func(offer opendart.ListItem) string { return w2WithdrawalXML(offer.RceptNo) }, false, false},
		{"turned_pro_rata", "[기재정정]공개매수신고서", "갑홀딩스", func(offer opendart.ListItem) string {
			return w2ProRataAmendmentXML(offer.RceptNo, w2OfferDay, w2SessionsAfterOffer(15))
		}, false, false},
		{"extended", "[기재정정]공개매수신고서", "갑홀딩스", func(offer opendart.ListItem) string { return w2DeclaredDateOfferXML(offer, 20) }, false, true},
		{"filer_unknown", "[기재정정]공개매수신고서", "", func(offer opendart.ListItem) string { return w2DeclaredDateOfferXML(offer, 20) }, false, false},
		{"another_offer_unread", "공개매수신고서", "갑홀딩스", func(opendart.ListItem) string { return wp8bOfferXML(67_000, w2OfferDay, w2SessionsAfterOffer(20), "") }, true, false},
		{"rival_amended", "[기재정정]공개매수신고서", "을파트너스", func(offer opendart.ListItem) string { return w2DeclaredDateOfferXML(offer, 20) }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
			v, f := wp8bSetupLive(t, 50_000_000)
			offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
			revision := w2TenderFiling(t, v, w2OfferDay, 22, tc.reportNm, tc.filer, tc.xml(offer))
			g := newW2DocumentGate(t, v, revision)
			v.setDartByRange([]opendart.ListItem{offer, revision})
			c := newW2GatedRunner(t, v, f, g)
			for i := range 3 {
				w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, i, 0))
			}
			if tc.enteredBefore {
				w2AssertEntries(t, c, offer)
				return
			}
			w2AssertEntries(t, c)
			if got := c.runner.state.filings[offer.RceptNo].status; got != liveFilingActive {
				t.Fatalf("an entry that only waits must stay active, status %q", got)
			}
			if tc.filer == "" {
				return
			}
			g.publish(revision)
			for i := range 3 {
				w2MustPoll(t, c, wp8bKST(w2OfferDay, 11, i, 0))
			}
			if tc.entersRevision {
				w2AssertEntries(t, c, revision)
				return
			}
			w2AssertEntries(t, c)
		})
	}
}

func TestW2LiveEntryResumesWhenARevisionNeverGetsADocument(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
	revision := w2TenderFiling(t, v, w2OfferDay, 22, "[기재정정]공개매수신고서", "갑홀딩스", w2DeclaredDateOfferXML(offer, 20))
	g := newW2DocumentGate(t, v, revision)
	v.setDartByRange([]opendart.ListItem{offer, revision})
	c := newW2GatedRunner(t, v, f, g)
	for n := range liveDocumentWaitSessions + 1 {
		w2MustPoll(t, c, wp8bKST(w2SessionsAfterOffer(n), 10, 0, 0))
		w2AssertEntries(t, c)
	}
	w2MustPoll(t, c, wp8bKST(w2SessionsAfterOffer(liveDocumentWaitSessions+1), 10, 0, 0))
	if got := c.runner.state.filings[revision.RceptNo].status; got != liveFilingNoDocument {
		t.Fatalf("setup: the revision must have expired, status %q", got)
	}
	w2AssertEntries(t, c, offer)
}

func TestW2LiveRightsEntryWaitsForAnUnreadPostponement(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	const sym = "247540"
	oldExRights := timeline.MakeDate(2026, 12, 14)
	newExRights := instrument.AddKRXTradingDays(oldExRights, 5)
	v, f := wp8bSetupLive(t, 50_000_000)
	v.setSpot(sym, 50_000)
	filing := func(filed timeline.Date, seq int, reportNm, xml string) opendart.ListItem {
		return v.addFiling(t, wp8bFiling{sym: sym, corpCode: "01133217", corpName: "에코프로비엠", filed: filed, seq: seq, reportNm: reportNm, xml: xml})
	}
	filed := instrument.AddKRXTradingDays(oldExRights, -10)
	original := filing(filed, 10, "주요사항보고서(유상증자결정)", wp8bRightsXML(oldExRights))
	declared := "<DOCUMENT><P>2. 정정대상 공시서류의 최초제출일 : " + filed.ISO() + "</P><P>"
	postponed := filing(instrument.AddKRXTradingDays(oldExRights, -1), 11, "[기재정정]주요사항보고서(유상증자결정)", declared+strings.TrimPrefix(wp8bRightsXML(newExRights), "<DOCUMENT><P>"))
	g := newW2DocumentGate(t, v, postponed)
	v.setDartByRange([]opendart.ListItem{original, postponed})
	c := newWP8bStrategyRunner(t, v, f, "kr_rights_exrights_v1", rights.Parser{}, []string{"B001"})
	c.runner.dart = opendart.New("w2-dart", g.url)
	w2MustPoll(t, c, wp8bKST(oldExRights, 9, 0, 30))
	if got := len(v.buyPosts()); got != 0 {
		t.Fatalf("the ex-rights date may have been postponed by an unread amendment, buys=%d", got)
	}
	g.publish(postponed)
	w2MustPoll(t, c, wp8bKST(oldExRights, 11, 0, 0))
	if got := len(v.buyPosts()); got != 0 {
		t.Fatalf("the ex-rights date was postponed to %s, buys=%d", newExRights.ISO(), got)
	}
	w2MustPoll(t, c, wp8bKST(newExRights, 9, 0, 30))
	live := wp8bLiveEntryOrders(t, c.wal)
	if len(live) != 1 || live[0].rcept != postponed.RceptNo || live[0].session != newExRights {
		t.Fatalf("want one entry on %s from filing %s, got %v", newExRights.ISO(), postponed.RceptNo, wp8bSortOrders(live))
	}
}
