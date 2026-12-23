package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2DocumentGate struct {
	url      string
	mu       sync.Mutex
	missing  map[string]bool
	stalled  map[string]bool
	broken   map[string]bool
	requests map[string]int
}

func newW2DocumentGate(t *testing.T, v *wp8bVenue, missing ...opendart.ListItem) *w2DocumentGate {
	t.Helper()
	g := &w2DocumentGate{missing: make(map[string]bool), stalled: make(map[string]bool), broken: make(map[string]bool), requests: make(map[string]int)}
	for _, item := range missing {
		g.missing[item.RceptNo] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/document.xml" {
			v.serve(w, r)
			return
		}
		rc := r.URL.Query().Get("rcept_no")
		g.mu.Lock()
		g.requests[rc]++
		missing, stalled, broken := g.missing[rc], g.stalled[rc], g.broken[rc]
		g.mu.Unlock()
		if broken {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if stalled {
			<-r.Context().Done()
			return
		}
		if missing {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><result><status>014</status><message>파일이 존재하지 않습니다.</message></result>`))
			return
		}
		v.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	g.url = srv.URL
	return g
}

func (g *w2DocumentGate) publish(item opendart.ListItem) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.missing, item.RceptNo)
}

func (g *w2DocumentGate) withdraw(item opendart.ListItem) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.missing[item.RceptNo] = true
}

func (g *w2DocumentGate) stall(item opendart.ListItem) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stalled[item.RceptNo] = true
}

func (g *w2DocumentGate) setBroken(item opendart.ListItem, broken bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.broken[item.RceptNo] = broken
}

func (g *w2DocumentGate) requestsFor(item opendart.ListItem) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests[item.RceptNo]
}

func (g *w2DocumentGate) totalRequests() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, n := range g.requests {
		total += n
	}
	return total
}

func newW2GatedRunner(t *testing.T, v *wp8bVenue, f wp8bLiveFiles, g *w2DocumentGate) *wp8bClockedRunner {
	t.Helper()
	c := newWP8bClockedRunner(t, v, f)
	c.runner.dart = opendart.New("w2-dart", g.url)
	return c
}

func w2MustPoll(t *testing.T, c *wp8bClockedRunner, at time.Time) {
	t.Helper()
	if err := c.poll(at); err != nil {
		t.Fatalf("poll %s: %v", at.Format(time.RFC3339), err)
	}
	if got, today := c.runner.state.listWatermark, timeline.DateFromKSTMicros(timeline.UtcMicros(at.UnixMicro())); got != today {
		t.Fatalf("poll %s: list watermark %s, want %s", at.Format(time.RFC3339), got.ISO(), today.ISO())
	}
}

func TestW2LiveFilingWithoutADocumentIsTradedOnceItAppearsAfterARestart(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
	v.setDartByRange([]opendart.ListItem{offer})
	g := newW2DocumentGate(t, v, offer)
	c := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))
	w2MustPoll(t, c, wp8bKST(w2SessionsAfterOffer(1), 10, 0, 0))
	if got := len(v.buyPosts()); got != 0 {
		t.Fatalf("an unread offer was traded, buys=%d", got)
	}
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}

	g.publish(offer)
	restarted := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, restarted, wp8bKST(w2SessionsAfterOffer(2), 10, 0, 0))
	queries := v.listQueries()
	if last := queries[len(queries)-1]; last.bgn <= offer.RceptDt {
		t.Fatalf("setup: the last list from %s still covers the filing of %s", last.bgn, offer.RceptDt)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("the offer became readable after the restart and must be entered, buys=%d", got)
	}
}

func TestW2LiveFilingThatNeverGetsADocumentIsCheckedSparinglyAndExpires(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
	v.setDartByRange([]opendart.ListItem{offer})
	g := newW2DocumentGate(t, v, offer)
	c := newW2GatedRunner(t, v, f, g)
	at := wp8bKST(w2OfferDay, 10, 0, 0)
	for hourEnd := at.Add(time.Hour); at.Before(hourEnd); at = at.Add(30 * time.Second) {
		w2MustPoll(t, c, at)
	}
	if got := g.requestsFor(offer); got < 5 || got > 20 {
		t.Fatalf("120 polls in the first hour sent %d document requests, want 5 to 20", got)
	}

	justChecked := g.requestsFor(offer) + 1
	for g.requestsFor(offer) < justChecked {
		at = at.Add(30 * time.Second)
		w2MustPoll(t, c, at)
	}
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}
	c = newW2GatedRunner(t, v, f, g)
	at = at.Add(30 * time.Second)
	w2MustPoll(t, c, at)
	if got := g.requestsFor(offer); got != justChecked {
		t.Fatalf("a restart 30 seconds after a check must keep the schedule, requests went from %d to %d", justChecked, got)
	}

	lastDay := w2SessionsAfterOffer(5)
	for end := wp8bKST(lastDay, 23, 59, 0); at.Before(end); at = at.Add(10 * time.Minute) {
		w2MustPoll(t, c, at)
	}
	waiting := g.requestsFor(offer)
	if hours := int(at.Sub(wp8bKST(w2OfferDay, 10, 0, 0)) / time.Hour); waiting < hours/2 || waiting > hours+20 {
		t.Fatalf("%d document requests in %d hours, want about one per hour", waiting, hours)
	}
	for end := at.Add(2 * time.Hour); at.Before(end); at = at.Add(10 * time.Minute) {
		w2MustPoll(t, c, at)
	}
	expired := g.requestsFor(offer)
	if got := c.runner.state.filings[offer.RceptNo].status; got != liveFilingNoDocument {
		t.Fatalf("a filing without a document five sessions after it was filed must expire, status %q", got)
	}
	g.publish(offer)
	for _, d := range []timeline.Date{w2SessionsAfterOffer(6), w2SessionsAfterOffer(7)} {
		w2MustPoll(t, c, wp8bKST(d, 10, 0, 0))
	}
	if got := g.requestsFor(offer); got != expired || len(v.buyPosts()) != 0 {
		t.Fatalf("an expired filing was requested again: %d requests after %d, buys=%d", got, expired, len(v.buyPosts()))
	}
}

func TestW2LiveFirstStartGivesUpAtOnceOnAnOldFilingWithoutADocument(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
	v.setDartByRange([]opendart.ListItem{offer})
	g := newW2DocumentGate(t, v, offer)
	c := newW2GatedRunner(t, v, f, g)
	for i := range 5 {
		w2MustPoll(t, c, wp8bKST(w2SessionsAfterOffer(8), 10+i, 0, 0))
	}
	if got := g.requestsFor(offer); got != 1 {
		t.Fatalf("a filing already past its waiting period was requested %d times, want 1", got)
	}
}

func TestW2LiveManyFilingsWithoutDocumentsAreCheckedAFewPerPoll(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	var items []opendart.ListItem
	for i := range 40 {
		items = append(items, v.addFiling(t, wp8bFiling{
			sym: fmt.Sprintf("%06d", 100_000+i*10), corpCode: fmt.Sprintf("%08d", 500_000+i), corpName: fmt.Sprintf("회사%d", i),
			filed: w2OfferDay, seq: 100 + i, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""),
		}))
	}
	v.setDartByRange(items)
	g := newW2DocumentGate(t, v, items...)
	c := newW2GatedRunner(t, v, f, g)
	at := wp8bKST(w2OfferDay, 16, 0, 0)
	w2MustPoll(t, c, at)
	if got := g.totalRequests(); got != len(items) {
		t.Fatalf("setup: the first poll requests every listed document once, got %d", got)
	}
	for range 10 {
		at = at.Add(time.Minute)
		before := g.totalRequests()
		w2MustPoll(t, c, at)
		if sent := g.totalRequests() - before; sent > 5 {
			t.Fatalf("poll %s re-requested %d documents at once", at.Format(time.RFC3339), sent)
		}
	}
	for _, item := range items {
		if g.requestsFor(item) < 2 {
			t.Fatalf("filing %s was never checked again while others were", item.RceptNo)
		}
	}
}

func TestW2LiveStalledDocumentCheckLeavesTimeToTradeOtherFilings(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	const otherSym = "247540"
	v.setSpot(otherSym, 60_000)
	xml := wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), "")
	awaited := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", xml)
	other := v.addFiling(t, wp8bFiling{sym: otherSym, corpCode: "01133217", corpName: "에코프로비엠", filed: w2OfferDay, seq: 22, reportNm: "공개매수신고서", xml: xml})
	v.setDartByRange([]opendart.ListItem{awaited})
	g := newW2DocumentGate(t, v, awaited)
	c := newW2GatedRunner(t, v, f, g)
	c.runner.pollTimeout = 3 * time.Second
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 10, 0, 0))

	g.stall(awaited)
	v.setDartByRange([]opendart.ListItem{awaited, other})
	at := wp8bKST(w2OfferDay, 10, 1, 0)
	if err := c.poll(at); err == nil {
		t.Fatal("a document request that timed out must fail the poll")
	}
	if got := g.requestsFor(awaited); got != 2 {
		t.Fatalf("setup: the awaited document was requested %d times, want 2", got)
	}
	if buys := v.buyPosts(); len(buys) != 1 || buys[0]["PDNO"] != otherSym {
		t.Fatalf("a stalled document check must not cost another filing its entry, buys=%v", buys)
	}
	if got := c.runner.state.listWatermark; got != w2OfferDay {
		t.Fatalf("a stalled document check must not hold the list watermark, got %s", got.ISO())
	}
	w2MustPoll(t, c, at.Add(10*time.Second))
	if got := g.requestsFor(awaited); got != 2 {
		t.Fatalf("a timed-out check must wait for its next slot, requests=%d", got)
	}
}

func TestW2LiveFilingWhoseCachedDocumentIsLostWaitsForItAgain(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(15), ""))
	v.setDartByRange([]opendart.ListItem{offer})
	g := newW2DocumentGate(t, v)
	c := newW2GatedRunner(t, v, f, g)
	w2MustPoll(t, c, wp8bKST(w2OfferDay, 16, 0, 0))
	if err := os.RemoveAll(f.cache); err != nil {
		t.Fatal(err)
	}
	g.withdraw(offer)
	next := w2SessionsAfterOffer(1)
	w2MustPoll(t, c, wp8bKST(next, 10, 0, 0))
	if got := len(v.buyPosts()); got != 0 {
		t.Fatalf("setup: the offer cannot be read, buys=%d", got)
	}
	g.publish(offer)
	w2MustPoll(t, c, wp8bKST(next, 11, 0, 0))
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("the offer is readable again and must be entered, buys=%d", got)
	}
}
