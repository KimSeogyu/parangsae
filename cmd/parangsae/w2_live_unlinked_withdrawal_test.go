package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

func w2PeriodWithdrawalXML(cited string, endSession int) string {
	return "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 " + cited + "</P><P>공개매수기간 " + w2SessionsAfterOffer(-3).ISO() + " ~ " + w2SessionsAfterOffer(endSession).ISO() + "</P></DOCUMENT>"
}

func TestW2LiveUnlinkedWithdrawalActsOnlyOnAnOfferItMayBelongTo(t *testing.T) {
	t.Parallel()
	const own, rival = "갑홀딩스", "을파트너스"
	for _, tc := range []struct {
		name, unreadFiler, withdrawalFiler string
		xml                                func(unread opendart.ListItem) string
		unreadSeq, sells                   int
	}{
		{"rival_cites_its_unread_offer", rival, rival, func(unread opendart.ListItem) string { return w2WithdrawalXML(unread.RceptNo) }, 22, 0},
		{"rival_cites_nothing", rival, rival, func(opendart.ListItem) string { return w2WithdrawalXML("미기재") }, 22, 0},
		{"same_filer_cites_its_later_unread_offer", own, own, func(unread opendart.ListItem) string { return w2PeriodWithdrawalXML(unread.RceptNo, 9) }, 22, 0},
		{"same_filer_cites_its_earlier_unread_offer", own, own, func(unread opendart.ListItem) string { return w2PeriodWithdrawalXML(unread.RceptNo, 9) }, 20, 0},
		{"same_filer_cites_nothing", own, own, func(opendart.ListItem) string { return w2PeriodWithdrawalXML("미기재", 9) }, 22, 1},
		{"filer_unknown", rival, "", func(opendart.ListItem) string { return w2WithdrawalXML("미기재") }, 22, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			held := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", own, wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
			c, _ := w2EnterAndHoldTender(t, v, f, held, w2OfferDay)
			unread := w2TenderFiling(t, v, w2OfferDay, tc.unreadSeq, "공개매수신고서", tc.unreadFiler, wp8bOfferXML(67_000, w2SessionsAfterOffer(-3), w2SessionsAfterOffer(9), ""))
			withdrawal := w2TenderFiling(t, v, w2OfferDay, 23, "공개매수철회신고서", tc.withdrawalFiler, tc.xml(unread))
			g := newW2DocumentGate(t, v, unread)
			c.runner.dart = opendart.New("w2-dart", g.url)
			v.setDartByRange([]opendart.ListItem{held, unread, withdrawal})
			w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 0))
			st := c.runner.state
			if got := st.filings[withdrawal.RceptNo]; got.parent != "" {
				t.Fatalf("setup: the withdrawal is linked to %q", got.parent)
			}
			if got := len(w2SellPosts(v)); got != tc.sells {
				t.Fatalf("sells=%d after a withdrawal by %q of an unread offer, want %d", got, tc.withdrawalFiler, tc.sells)
			}
			if tc.sells > 0 {
				return
			}
			g.publish(unread)
			for i := range 3 {
				w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 3, 0).Add(time.Duration(i)*time.Minute))
			}
			if got, want := st.targetExit[w2TenderSym], w2SessionsAfterOffer(9); got != want || len(w2SellPosts(v)) != 0 {
				t.Fatalf("the held offer left its schedule after the withdrawn offer became readable: exit %s, want %s, sells=%d", got.ISO(), want.ISO(), len(w2SellPosts(v)))
			}
		})
	}
}

func TestW2LiveWithdrawalCitingTheUnreadOriginalOfTheHeldAmendmentExits(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	original := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2SessionsAfterOffer(-3), w2SessionsAfterOffer(9), ""))
	amended := w2TenderFiling(t, v, w2OfferDay, 22, "[기재정정]공개매수신고서", "갑홀딩스", w2AmendedOfferXML(original, 12))
	traded := w2TenderFiling(t, v, w2OfferDay, 23, "[기재정정]공개매수신고서", "갑홀딩스", w2AmendedOfferXML(amended, 14))
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 24, "공개매수철회신고서", "갑홀딩스", w2PeriodWithdrawalXML(original.RceptNo, 9))
	g := newW2DocumentGate(t, v, original)
	v.setDartByRange([]opendart.ListItem{original, amended, traded})
	c := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	w2AssertEntries(t, c, traded)
	qty := w2OrdQty(t, v.buyPosts()[0])
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 30))
	v.setDartByRange([]opendart.ListItem{original, amended, traded, withdrawal})
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 0))
	if got := c.runner.state.filings[withdrawal.RceptNo].parent; got != "" {
		t.Fatalf("setup: the withdrawal is linked to %q", got)
	}
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("the cited original may be the one the held amendment revises, so its withdrawal must sell the holding, sells=%d", got)
	}
}

func TestW2LiveWithdrawalCitingAnotherUnreadOfferKeepsTheHeldAmendment(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(9), ""))
	unread := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수신고서", "갑홀딩스", wp8bOfferXML(67_000, w2SessionsAfterOffer(-3), w2SessionsAfterOffer(9), ""))
	traded := w2TenderFiling(t, v, w2OfferDay, 23, "[기재정정]공개매수신고서", "갑홀딩스", w2AmendedOfferXML(offer, 12))
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 24, "공개매수철회신고서", "갑홀딩스", w2PeriodWithdrawalXML(unread.RceptNo, 9))
	g := newW2DocumentGate(t, v, unread)
	v.setDartByRange([]opendart.ListItem{offer, unread, traded})
	c := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	w2AssertEntries(t, c, traded)
	qty := w2OrdQty(t, v.buyPosts()[0])
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 30))
	v.setDartByRange([]opendart.ListItem{offer, unread, traded, withdrawal})
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 0))
	if got := len(w2SellPosts(v)); got != 0 {
		t.Fatalf("the held amendment revises %s, not the withdrawn %s, sells=%d", offer.RceptNo, unread.RceptNo, got)
	}
}
