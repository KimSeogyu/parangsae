package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
)

func TestW2LiveFailedDocumentRequestIsRetriedAMinuteLater(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
	v.setDartByRange([]opendart.ListItem{offer})
	g := newW2DocumentGate(t, v, offer)
	c := newW2GatedRunner(t, v, f, g)
	next := w2SessionsAfterOffer(1)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 16, 0, 0))
	w2MustPoll(t, c, wp8bKST(next, 8, 24, 0))

	g.publish(offer)
	g.setBroken(offer, true)
	failedAt := wp8bKST(next, 9, 24, 0)
	if err := c.poll(failedAt); err == nil {
		t.Fatal("a document request that failed must fail the poll")
	}
	g.setBroken(offer, false)
	sent := g.requestsFor(offer)
	w2MustPoll(t, c, failedAt.Add(30*time.Second))
	if got := g.requestsFor(offer); got != sent {
		t.Fatalf("a failed request was repeated within 30 seconds, requests went from %d to %d", sent, got)
	}
	w2MustPoll(t, c, failedAt.Add(time.Minute))
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("the document was readable a minute after one failed request, buys=%d", got)
	}
}

func TestW2LiveFailingDocumentRequestsDoNotStarveOtherFilings(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	var items []opendart.ListItem
	for i := range liveDocumentChecksPerPoll + 1 {
		items = append(items, v.addFiling(t, wp8bFiling{
			sym: fmt.Sprintf("%06d", 100_000+i*10), corpCode: fmt.Sprintf("%08d", 500_000+i), corpName: fmt.Sprintf("회사%d", i),
			filed: w2OfferDay, seq: 100 + i, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""),
		}))
	}
	v.setDartByRange(items)
	g := newW2DocumentGate(t, v, items...)
	c := newW2GatedRunner(t, v, f, g)
	at := wp8bKST(w2OfferDay, 10, 0, 0)
	w2MustPoll(t, c, at)
	last := items[liveDocumentChecksPerPoll]
	for _, item := range items[:liveDocumentChecksPerPoll] {
		g.setBroken(item, true)
	}
	g.publish(last)
	for i := range 2 {
		if err := c.poll(at.Add(time.Duration(i+1) * time.Minute)); err == nil {
			t.Fatal("a document request that failed must fail the poll")
		}
	}
	if buys := v.buyPosts(); len(buys) != 1 || buys[0]["PDNO"] != last.StockCode {
		t.Fatalf("requests that keep failing must not keep filing %s from being checked, buys=%v", last.RceptNo, buys)
	}
}
