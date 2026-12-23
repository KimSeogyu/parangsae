package main

import (
	"os"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

func TestW2LiveDeclaredFilingDateKeepsAnAmendmentOutOfATradedLineage(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	earlier := w2SessionsAfterOffer(-8)
	traded := w2TenderFiling(t, v, earlier, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(65_000, earlier, w2SessionsAfterOffer(4), ""))
	reoffer := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수신고서", "갑홀딩스", wp8bOfferXML(67_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	amended := w2TenderFiling(t, v, w2OfferDay, 23, "[기재정정]공개매수신고서", "갑홀딩스", w2DeclaredDateOfferXML(reoffer, 15))
	g := newW2DocumentGate(t, v, reoffer)
	v.setDartByRange([]opendart.ListItem{traded, reoffer, amended})
	c := newW2GatedRunner(t, v, f, g)
	c.runner.state.filledRcepts[traded.RceptNo] = true
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	w2AssertEntries(t, c, amended)
	g.publish(reoffer)
	for i := range 3 {
		w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 1+i, 0))
	}
	if got := c.runner.state.filings[amended.RceptNo].parent; got != reoffer.RceptNo {
		t.Fatalf("the amendment is linked to %q, want %s", got, reoffer.RceptNo)
	}
	w2AssertEntries(t, c, amended)
}

func TestW2LiveLateAmendmentOfAHeldOfferIsLinkedByItsDeclaredDate(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	held := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	c, _ := w2EnterAndHoldTender(t, v, f, held, w2OfferDay)
	day := w2SessionsAfterOffer(5)
	newer := w2TenderFiling(t, v, day, 22, "공개매수신고서", "갑홀딩스", wp8bOfferXML(67_000, day, w2SessionsAfterOffer(18), ""))
	extension := w2TenderFiling(t, v, day, 23, "[기재정정]공개매수신고서", "갑홀딩스", w2DeclaredDateOfferXML(held, 20))
	g := newW2DocumentGate(t, v, extension)
	c.runner.dart = opendart.New("w2-dart", g.url)
	v.setDartByRange([]opendart.ListItem{held, newer, extension})
	w2MustPoll(t, c, wp8bKST(day, 10, 0, 0))
	if got, want := c.runner.state.targetExit[w2TenderSym], w2SessionsAfterOffer(9); got != want {
		t.Fatalf("setup: exit %s, want %s before the extension can be read", got.ISO(), want.ISO())
	}
	g.publish(extension)
	w2MustPoll(t, c, wp8bKST(day, 10, 1, 0))
	if got := c.runner.state.filings[extension.RceptNo].parent; got != held.RceptNo {
		t.Fatalf("the extension is linked to %q, want %s", got, held.RceptNo)
	}
	if got, want := c.runner.state.targetExit[w2TenderSym], w2SessionsAfterOffer(17); got != want {
		t.Fatalf("exit %s, want %s once the extension is readable", got.ISO(), want.ISO())
	}
}

func TestW2LiveHeldLineageChecksAnUnreadableAmendmentOnSchedule(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
	c, qty := w2EnterTender(t, v, f, offer, w2OfferDay)
	extension := w2TenderFiling(t, v, w2OfferDay, 31, "[기재정정]공개매수신고서", "갑홀딩스", w2DeclaredDateOfferXML(offer, 20))
	g := newW2DocumentGate(t, v)
	c.runner.dart = opendart.New("w2-dart", g.url)
	v.setDartByRange([]opendart.ListItem{offer, extension})
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 1, 0))
	if err := os.RemoveAll(f.cache); err != nil {
		t.Fatal(err)
	}
	g.withdraw(extension)
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	at := wp8bKST(w2OfferDay, 10, 2, 0)
	w2MustPoll(t, c, at)
	st := c.runner.state
	if got := st.filings[extension.RceptNo]; got.status != liveFilingAwaitingDocument || got.parent != offer.RceptNo || livePosQty(c.runner.led, w2TenderSym).IsZero() {
		t.Fatalf("setup: the offer must be held while its linked amendment waits for a document, status %q parent %q", got.status, got.parent)
	}

	sent := g.requestsFor(extension)
	for end := at.Add(time.Hour); at.Before(end); {
		at = at.Add(30 * time.Second)
		w2MustPoll(t, c, at)
	}
	if got := g.requestsFor(extension) - sent; got < 5 || got > 20 {
		t.Fatalf("120 polls in one hour sent %d document requests for a held lineage, want 5 to 20", got)
	}
	g.publish(extension)
	w2MustPoll(t, c, at.Add(time.Hour))
	if got, want := st.targetExit[w2TenderSym], w2SessionsAfterOffer(17); got != want {
		t.Fatalf("exit %s, want %s once the extension is readable", got.ISO(), want.ISO())
	}
}
