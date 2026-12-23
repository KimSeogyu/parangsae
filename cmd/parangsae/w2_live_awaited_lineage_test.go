package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

func w2AmendedOfferXML(parent opendart.ListItem, endSession int) string {
	return wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(endSession), "정정대상 공시 접수번호 "+parent.RceptNo+" ")
}

func w2DeclaredDateOfferXML(original opendart.ListItem, endSession int) string {
	filed := original.RceptDt
	header := fmt.Sprintf("<DOCUMENT><P>정 정 신 고 (보고)</P><P>1. 정정대상 공시서류 : 공개매수신고서</P><P>2. 정정대상 공시서류의 최초제출일 : %s년 %s월 %s일</P><P>", filed[:4], filed[4:6], filed[6:])
	return header + strings.TrimPrefix(wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(endSession), ""), "<DOCUMENT><P>")
}

var w2AmendmentForms = []struct {
	name string
	xml  func(original, parent opendart.ListItem, endSession int) string
}{
	{"cites_the_parent_number", func(_, parent opendart.ListItem, endSession int) string { return w2AmendedOfferXML(parent, endSession) }},
	{"declares_the_original_filing_date", func(original, _ opendart.ListItem, endSession int) string {
		return w2DeclaredDateOfferXML(original, endSession)
	}},
}

func TestW2LiveLateDocumentOfAnOlderAmendmentDoesNotReplaceTheNewestTerms(t *testing.T) {
	t.Parallel()
	for _, form := range w2AmendmentForms {
		t.Run(form.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
			c, _ := w2EnterAndHoldTender(t, v, f, offer, w2OfferDay)
			older := w2TenderFiling(t, v, w2OfferDay, 31, "[기재정정]공개매수신고서", "갑홀딩스", form.xml(offer, offer, 20))
			newest := w2TenderFiling(t, v, w2OfferDay, 32, "[기재정정]공개매수신고서", "갑홀딩스", form.xml(offer, older, 12))
			g := newW2DocumentGate(t, v, older)
			c.runner.dart = opendart.New("w2-dart", g.url)
			v.setDartByRange([]opendart.ListItem{offer, older})
			w2MustPoll(t, c, wp8bKST(w2OfferDay, 11, 0, 0))
			v.setDartByRange([]opendart.ListItem{offer, older, newest})
			w2MustPoll(t, c, wp8bKST(w2OfferDay, 11, 1, 0))
			want := w2SessionsAfterOffer(9)
			if got := c.runner.state.targetExit[w2TenderSym]; got != want {
				t.Fatalf("setup: exit %s, want %s from the newest amendment", got.ISO(), want.ISO())
			}

			g.publish(older)
			w2MustPoll(t, c, wp8bKST(w2OfferDay, 13, 0, 0))
			st := c.runner.state
			if got := st.filings[older.RceptNo].parent; got != offer.RceptNo {
				t.Fatalf("the late amendment is linked to %q, want %s", got, offer.RceptNo)
			}
			if got := st.filings[newest.RceptNo].parent; got != older.RceptNo {
				t.Fatalf("the newest amendment is linked to %q, want %s", got, older.RceptNo)
			}
			if got := st.targetExit[w2TenderSym]; got != want {
				t.Fatalf("a late document moved the exit to %s, want %s from the newest amendment", got.ISO(), want.ISO())
			}
		})
	}
}

func TestW2LiveLateOriginalOfATradedAmendmentKeepsItsLineageConsumed(t *testing.T) {
	t.Parallel()
	for _, form := range w2AmendmentForms {
		t.Run(form.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			original := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(3), ""))
			traded := w2TenderFiling(t, v, w2OfferDay, 22, "[기재정정]공개매수신고서", "갑홀딩스", form.xml(original, original, 4))
			extended := w2TenderFiling(t, v, w2SessionsAfterOffer(3), 23, "[기재정정]공개매수신고서", "갑홀딩스", form.xml(original, traded, 15))
			g := newW2DocumentGate(t, v, original)
			v.setDartByRange([]opendart.ListItem{original, traded, extended})
			c := newW2GatedRunner(t, v, f, g)
			w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
			buys := v.buyPosts()
			if len(buys) != 1 {
				t.Fatalf("setup: expected one entry on the readable amendment, buys=%d", len(buys))
			}
			qty := w2OrdQty(t, buys[0])
			v.fillOrder("0000001", qty, qty*60_000, 60_000)
			exitDay := w2SessionsAfterOffer(1)
			w2MustPoll(t, c, wp8bKST(exitDay, 10, 0, 0))
			if got := len(w2SellPosts(v)); got != 1 {
				t.Fatalf("setup: expected the exit on %s, sells=%d", exitDay.ISO(), got)
			}
			v.fillOrder("0000002", qty, qty*60_000, 60_000)
			w2MustPoll(t, c, wp8bKST(exitDay, 10, 1, 0))
			if !livePosQty(c.runner.led, w2TenderSym).IsZero() {
				t.Fatal("setup: the position must be closed")
			}

			g.publish(original)
			w2MustPoll(t, c, wp8bKST(w2SessionsAfterOffer(2), 10, 0, 0))
			if got := c.runner.state.filings[traded.RceptNo].parent; got != original.RceptNo {
				t.Fatalf("setup: the traded amendment is linked to %q", got)
			}
			w2MustPoll(t, c, wp8bKST(w2SessionsAfterOffer(3), 10, 0, 0))
			if got := c.runner.state.lineageRoot(extended.RceptNo); got != original.RceptNo {
				t.Fatalf("setup: the extension belongs to lineage %q", got)
			}
			if got := len(v.buyPosts()); got != 1 {
				t.Fatalf("a lineage that was already traded must not be entered again, buys=%d", got)
			}
		})
	}
}

func TestW2LiveLateParentReleasesAnAmendmentHeldInATradedLineage(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	traded := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(4), ""))
	reoffer := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수신고서", "갑홀딩스", wp8bOfferXML(67_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	amended := w2TenderFiling(t, v, w2OfferDay, 23, "[기재정정]공개매수신고서", "갑홀딩스", w2AmendedOfferXML(reoffer, 15))
	g := newW2DocumentGate(t, v, reoffer)
	v.setDartByRange([]opendart.ListItem{traded, reoffer, amended})
	c := newW2GatedRunner(t, v, f, g)
	c.runner.state.filledRcepts[traded.RceptNo] = true
	f.windows = wp8bProductionSessionWindows
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	st := c.runner.state
	if !st.isConsumed(amended.RceptNo) || len(v.buyPosts()) != 0 {
		t.Fatalf("setup: without its parent the amendment is linked to %q, buys=%d", st.filings[amended.RceptNo].parent, len(v.buyPosts()))
	}
	g.publish(reoffer)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 1, 0))
	if got := st.filings[amended.RceptNo].parent; got != reoffer.RceptNo {
		t.Fatalf("setup: the amendment is linked to %q", got)
	}
	if st.isConsumed(amended.RceptNo) || st.isConsumed(reoffer.RceptNo) {
		t.Fatal("an offer that was never traded was consumed through a link that no longer exists")
	}
	w2AssertEntries(t, c, amended)
}

func TestW2LiveLateWithdrawalDocumentExitsTheOfferItWithdraws(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
	c, _ := w2EnterAndHoldTender(t, v, f, offer, w2OfferDay)
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 32, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(offer.RceptNo))
	g := newW2DocumentGate(t, v, withdrawal)
	c.runner.dart = opendart.New("w2-dart", g.url)
	v.setDartByRange([]opendart.ListItem{offer, withdrawal})
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 11, 0, 0))
	if got := len(w2SellPosts(v)); got != 0 {
		t.Fatalf("setup: the withdrawal cannot be read yet, sells=%d", got)
	}
	g.publish(withdrawal)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 11, 1, 0))
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("the withdrawn offer must be sold once the withdrawal is readable, sells=%d", got)
	}
}

func TestW2LiveLateWithdrawalDocumentKeepsAnOfferFiledAfterIt(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	unread := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(65_000, w2OfferDay, w2SessionsAfterOffer(10), ""))
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(unread.RceptNo))
	entered := w2TenderFiling(t, v, w2OfferDay, 23, "공개매수신고서", "을파트너스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	g := newW2DocumentGate(t, v, unread, withdrawal)
	v.setDartByRange([]opendart.ListItem{unread, withdrawal, entered})
	c := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	buys := v.buyPosts()
	if len(buys) != 1 {
		t.Fatalf("setup: expected one entry on the readable offer, buys=%d", len(buys))
	}
	qty := w2OrdQty(t, buys[0])
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 30))

	g.publish(withdrawal)
	for i := range 3 {
		w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 0).Add(time.Duration(i)*time.Minute))
	}
	if got := c.runner.state.filings[withdrawal.RceptNo].status; got != liveFilingDone {
		t.Fatalf("the late withdrawal must be evaluated and settled, status %q", got)
	}
	if got := len(w2SellPosts(v)); got != 0 {
		t.Fatalf("a withdrawal cannot end an offer that was filed after it, sells=%d", got)
	}
}
