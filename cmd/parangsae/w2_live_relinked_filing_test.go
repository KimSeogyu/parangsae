package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

type w2Reoffer struct {
	first, second, amended opendart.ListItem
}

func w2AddReoffer(t *testing.T, v *wp8bVenue) w2Reoffer {
	t.Helper()
	first := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(4), ""))
	second := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수신고서", "갑홀딩스", wp8bOfferXML(67_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	return w2Reoffer{first: first, second: second, amended: w2TenderFiling(t, v, w2OfferDay, 23, "[기재정정]공개매수신고서", "갑홀딩스", w2AmendedOfferXML(second, 15))}
}

func TestW2LiveLateParentReleasesTheNewestAmendmentOfItsLineage(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	o := w2AddReoffer(t, v)
	newest := w2TenderFiling(t, v, w2OfferDay, 24, "[기재정정]공개매수신고서", "갑홀딩스", w2AmendedOfferXML(o.amended, 16))
	g := newW2DocumentGate(t, v, o.second)
	v.setDartByRange([]opendart.ListItem{o.first, o.second, o.amended, newest})
	c := newW2GatedRunner(t, v, f, g)
	c.runner.state.filledRcepts[o.first.RceptNo] = true
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	w2AssertEntries(t, c)
	g.publish(o.second)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 1, 0))
	w2AssertEntries(t, c, newest)
}

func TestW2LiveLateParentReleasesAnAmendmentBookedWhileTheOldOfferWasHeld(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	o := w2AddReoffer(t, v)
	c, qty := w2EnterAndHoldTender(t, v, f, o.first, w2OfferDay)
	g := newW2DocumentGate(t, v, o.second)
	c.runner.dart = opendart.New("w2-dart", g.url)
	v.setDartByRange([]opendart.ListItem{o.first, o.second, o.amended})
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 0))
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 30))
	if got := c.runner.state.filings[o.amended.RceptNo].parent; got != o.first.RceptNo {
		t.Fatalf("setup: without its parent the amendment is linked to %q", got)
	}
	g.publish(o.second)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 4, 0))

	exitDay := w2SessionsAfterOffer(1)
	w2MustPoll(t, c, wp8bKST(exitDay, 10, 0, 0))
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("the held offer must be sold on its own schedule on %s, sells=%d", exitDay.ISO(), got)
	}
	w2AssertEntries(t, c, o.first)
	v.fillOrder("0000002", qty, qty*60_000, 60_000)
	w2MustPoll(t, c, wp8bKST(exitDay, 10, 1, 0))
	w2MustPoll(t, c, wp8bKST(exitDay, 10, 2, 0))
	w2AssertEntries(t, c, o.first, o.amended)
}

func TestW2LiveLateParentReleasesTheOfferItsAmendmentReplacedByMistake(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	v.setSpot(w2TenderSym, 70_000)
	o := w2AddReoffer(t, v)
	g := newW2DocumentGate(t, v, o.second)
	v.setDartByRange([]opendart.ListItem{o.first, o.second, o.amended})
	c := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	if got := c.runner.state.filings[o.first.RceptNo].status; got != liveFilingDone {
		t.Fatalf("setup: the first offer must be replaced while the parent is unread, status %q", got)
	}
	g.publish(o.second)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 1, 0))
	v.setSpot(w2TenderSym, 60_000)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 2, 0))
	w2AssertEntries(t, c, o.first)
}
