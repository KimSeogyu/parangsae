package main

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const w2TenderSym = "005930"

func w2TenderFiling(t *testing.T, v *wp8bVenue, filed timeline.Date, seq int, reportNm, filer, xml string) opendart.ListItem {
	t.Helper()
	item := v.addFiling(t, wp8bFiling{sym: w2TenderSym, corpCode: "00126380", corpName: "삼성전자", filed: filed, seq: seq, reportNm: reportNm, xml: xml})
	item.FlrNm = filer
	return item
}

func w2WithdrawalXML(parent string) string {
	return "<DOCUMENT><P>공개매수를 철회합니다. 최초 접수번호 " + parent + "</P></DOCUMENT>"
}

func w2ProRataAmendmentXML(parent string, start, end timeline.Date) string {
	const tail = "</P></DOCUMENT>"
	body := strings.TrimSuffix(wp8bOfferXML(66_000, start, end, "정정대상 공시 접수번호 "+parent+" "), tail)
	return body + " 응모주식수가 매수예정수량을 초과하는 경우 안분비례하여 매수합니다" + tail
}

func w2EnterTender(t *testing.T, v *wp8bVenue, f wp8bLiveFiles, offer opendart.ListItem, day timeline.Date) (*wp8bClockedRunner, int64) {
	t.Helper()
	v.setDartByRange([]opendart.ListItem{offer})
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(day, 10, 0, 0)); err != nil {
		t.Fatalf("entry poll: %v", err)
	}
	buys := v.buyPosts()
	if len(buys) != 1 {
		t.Fatalf("setup: expected one entry order, got %d", len(buys))
	}
	return c, w2OrdQty(t, buys[0])
}

func w2EnterAndHoldTender(t *testing.T, v *wp8bVenue, f wp8bLiveFiles, offer opendart.ListItem, day timeline.Date) (*wp8bClockedRunner, int64) {
	t.Helper()
	c, qty := w2EnterTender(t, v, f, offer, day)
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	if err := c.poll(wp8bKST(day, 10, 1, 0)); err != nil {
		t.Fatalf("fill poll: %v", err)
	}
	if got := livePosQty(c.runner.led, offer.StockCode).WholeInt(); got != qty {
		t.Fatalf("setup: held %d shares, want %d", got, qty)
	}
	return c, qty
}

func w2PollUntilSell(t *testing.T, c *wp8bClockedRunner, v *wp8bVenue, from, to timeline.Date) timeline.Date {
	t.Helper()
	for d := from; !d.After(to); d = instrument.AddKRXTradingDays(d, 1) {
		for _, at := range []time.Time{wp8bKST(d, 10, 2, 0), wp8bKST(d, 18, 30, 0)} {
			if err := c.poll(at); err != nil {
				t.Fatalf("poll %s: %v", at.Format(time.RFC3339), err)
			}
		}
		if len(w2SellPosts(v)) > 0 {
			return d
		}
	}
	t.Fatalf("no sell between %s and %s", from.ISO(), to.ISO())
	return timeline.Date{}
}

func w2CourtTenderSell(t *testing.T, from, to timeline.Date, disclosures func(firstSeq uint64) []timeline.Fact) timeline.Date {
	t.Helper()
	var facts []timeline.Fact
	seq := uint64(1)
	for d := from; !d.After(to); d = instrument.AddKRXTradingDays(d, 1) {
		facts = append(facts, mkCLIBarFact(seq, d, w2TenderSym, instrument.MarketKRXKOSPI, 60_000, 60_000, 60_000, 60_000, 60_000))
		seq++
	}
	stream, err := timeline.NewStream(append(facts, disclosures(seq)...))
	if err != nil {
		t.Fatal(err)
	}
	rec := &wp8bCourtRecorder{inner: &tenderExchangeStrat{minDiscountBps: 100}}
	cash, _ := fixed.CashFromInt(50_000_000)
	if _, err := engine.Run(stream, rec, engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: cash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}); err != nil {
		t.Fatal(err)
	}
	var sells []timeline.Date
	for _, o := range rec.orders {
		if o.req.Side == ledger.SideSell {
			sells = append(sells, o.date)
		}
	}
	if len(sells) != 1 {
		t.Fatalf("court fixture drifted: sell decisions %v, want one", sells)
	}
	return sells[0]
}

var w2OfferDay = timeline.MakeDate(2026, time.November, 16)

func w2SessionsAfterOffer(n int) timeline.Date {
	return instrument.AddKRXTradingDays(w2OfferDay, n)
}

func TestW2LiveHeldTenderFollowsAmendmentsLikeCourt(t *testing.T) {
	t.Parallel()
	end := w2SessionsAfterOffer(8)
	amended := w2SessionsAfterOffer(2)
	for _, tc := range []struct {
		name string
		xml  func(parent string) string
	}{
		{"period_extended", func(parent string) string {
			return wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(20), "정정대상 공시 접수번호 "+parent+" 공개매수기간 연장 ")
		}},
		{"period_shortened", func(parent string) string {
			return wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(6), "정정대상 공시 접수번호 "+parent+" ")
		}},
		{"turned_pro_rata", func(parent string) string { return w2ProRataAmendmentXML(parent, w2OfferDay, end) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, end, ""))
			c, _ := w2EnterAndHoldTender(t, v, f, offer, w2OfferDay)
			amend := w2TenderFiling(t, v, amended, 31, "[기재정정]공개매수신고서", "갑홀딩스", tc.xml(offer.RceptNo))
			v.setDartByRange([]opendart.ListItem{offer, amend})
			live := w2PollUntilSell(t, c, v, amended, w2SessionsAfterOffer(24))
			if parent := c.runner.state.filings[amend.RceptNo].parent; parent != offer.RceptNo {
				t.Fatalf("setup: amendment linked to %q", parent)
			}
			court := w2CourtTenderSell(t, w2SessionsAfterOffer(-1), w2SessionsAfterOffer(30), func(seq uint64) []timeline.Fact {
				return []timeline.Fact{
					wp8bCourtDisclosureFact(t, seq, offer, v.zipBytes(offer.RceptNo), tender.Parser{}, ""),
					wp8bCourtDisclosureFact(t, seq+1, amend, v.zipBytes(amend.RceptNo), tender.Parser{}, offer.RceptNo),
				}
			})
			if live != court {
				t.Fatalf("live sold on %s, court decided to sell on %s", live.ISO(), court.ISO())
			}
		})
	}
}

func TestW2LiveHeldTenderKeepsFollowingAmendmentsAcrossARestart(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
	c, _ := w2EnterAndHoldTender(t, v, f, offer, w2OfferDay)
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}
	amended := w2SessionsAfterOffer(2)
	amend := w2TenderFiling(t, v, amended, 31, "[기재정정]공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(20), "정정대상 공시 접수번호 "+offer.RceptNo+" "))
	v.setDartByRange([]opendart.ListItem{offer, amend})
	restarted := newWP8bClockedRunner(t, v, f)
	if err := restarted.poll(wp8bKST(amended, 10, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if got, want := restarted.runner.state.targetExit[w2TenderSym], w2SessionsAfterOffer(17); got != want {
		t.Fatalf("exit after an extension seen by a restarted runner = %s, want %s", got.ISO(), want.ISO())
	}
	if err := restarted.poll(wp8bKST(amended, 10, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if got, want := restarted.runner.state.targetExit[w2TenderSym], w2SessionsAfterOffer(17); got != want || len(w2SellPosts(v)) != 0 {
		t.Fatalf("re-reading the same amendment moved the exit to %s (want %s), sells=%d", got.ISO(), want.ISO(), len(w2SellPosts(v)))
	}
}

func TestW2LiveIneligibleAmendmentSeenBeforeTheEntryFillExitsOnceHeld(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	end := w2SessionsAfterOffer(8)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, end, ""))
	c, qty := w2EnterTender(t, v, f, offer, w2OfferDay)
	amend := w2TenderFiling(t, v, w2OfferDay, 31, "[기재정정]공개매수신고서", "갑홀딩스", w2ProRataAmendmentXML(offer.RceptNo, w2OfferDay, end))
	v.setDartByRange([]opendart.ListItem{offer, amend})
	if err := c.poll(wp8bKST(w2OfferDay, 10, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if len(w2SellPosts(v)) != 0 {
		t.Fatal("setup: nothing is held yet")
	}
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	if err := c.poll(wp8bKST(w2OfferDay, 10, 2, 0)); err != nil {
		t.Fatal(err)
	}
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("a position filled after its offer turned pro rata must be sold at once, sells=%d exit=%s", got, c.runner.state.targetExit[w2TenderSym].ISO())
	}
}

func TestW2LiveWithdrawalSeenWithAnExtensionStillExitsTheHeldOffer(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
	c, _ := w2EnterAndHoldTender(t, v, f, offer, w2OfferDay)
	day := w2SessionsAfterOffer(2)
	amend := w2TenderFiling(t, v, day, 31, "[기재정정]공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(20), "정정대상 공시 접수번호 "+offer.RceptNo+" "))
	withdrawal := w2TenderFiling(t, v, day, 32, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(amend.RceptNo))
	v.setDartByRange([]opendart.ListItem{offer, amend, withdrawal})
	for _, at := range []time.Time{wp8bKST(day, 15, 40, 0), wp8bKST(day, 18, 30, 0)} {
		if err := c.poll(at); err != nil {
			t.Fatal(err)
		}
	}
	if len(w2SellPosts(v)) != 0 {
		t.Fatal("setup: the withdrawal is seen outside the order window")
	}
	if got := c.runner.state.targetExit[w2TenderSym]; got != day {
		t.Fatalf("an extension filed before the withdrawal must not postpone the withdrawal exit: %s", got.ISO())
	}
	if err := c.poll(wp8bKST(w2SessionsAfterOffer(3), 9, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("withdrawn offer must be sold at the next open, sells=%d", got)
	}
}

func TestW2LiveWithdrawalSeenBeforeALateFillIsNotUndoneByAnExtension(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
	c, qty := w2EnterTender(t, v, f, offer, w2OfferDay)
	amend := w2TenderFiling(t, v, w2OfferDay, 31, "[기재정정]공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(20), "정정대상 공시 접수번호 "+offer.RceptNo+" "))
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 32, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(amend.RceptNo))
	v.setDartByRange([]opendart.ListItem{offer, amend, withdrawal})
	if err := c.poll(wp8bKST(w2OfferDay, 15, 40, 0)); err != nil {
		t.Fatal(err)
	}
	v.fillOrder("0000001", qty, qty*60_000, 60_000)
	if err := c.poll(wp8bKST(w2OfferDay, 15, 45, 0)); err != nil {
		t.Fatal(err)
	}
	if err := c.poll(wp8bKST(w2SessionsAfterOffer(1), 9, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("shares filled after the withdrawal must be sold at the next open, sells=%d exit=%s", got, c.runner.state.targetExit[w2TenderSym].ISO())
	}
}

func TestW2LiveWithdrawalExitIsNotPostponedByALaterAmendment(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(8), ""))
	c, _ := w2EnterAndHoldTender(t, v, f, offer, w2OfferDay)
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 32, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(offer.RceptNo))
	v.setDartByRange([]opendart.ListItem{offer, withdrawal})
	if err := c.poll(wp8bKST(w2OfferDay, 15, 40, 0)); err != nil {
		t.Fatal(err)
	}
	late := w2TenderFiling(t, v, w2OfferDay, 33, "[기재정정]공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(20), "정정대상 공시 접수번호 "+offer.RceptNo+" "))
	v.setDartByRange([]opendart.ListItem{offer, withdrawal, late})
	if err := c.poll(wp8bKST(w2OfferDay, 18, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if st := c.runner.state; st.lineageRoot(late.RceptNo) != offer.RceptNo {
		t.Fatalf("setup: the later amendment is linked to %q", st.lineageRoot(late.RceptNo))
	}
	if err := c.poll(wp8bKST(w2SessionsAfterOffer(1), 9, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("a withdrawn offer must be sold at the next open, sells=%d exit=%s", got, c.runner.state.targetExit[w2TenderSym].ISO())
	}
}

type w2RivalOffers struct {
	held, rival, withdrawal opendart.ListItem
	end                     timeline.Date
}

func w2AddRivalOffers(t *testing.T, v *wp8bVenue, withdrawn timeline.Date) w2RivalOffers {
	t.Helper()
	end := w2SessionsAfterOffer(12)
	held := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, end, ""))
	rival := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수신고서", "을파트너스", wp8bOfferXML(67_000, w2OfferDay, w2SessionsAfterOffer(14), "대항공개매수 "))
	return w2RivalOffers{held: held, rival: rival, withdrawal: w2TenderFiling(t, v, withdrawn, 23, "공개매수철회신고서", "을파트너스", w2WithdrawalXML(rival.RceptNo)), end: end}
}

func TestW2LiveRivalWithdrawalKeepsTheHeldOfferOnItsOwnSchedule(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	withdrawn := w2SessionsAfterOffer(2)
	offers := w2AddRivalOffers(t, v, withdrawn)
	c, _ := w2EnterAndHoldTender(t, v, f, offers.held, w2OfferDay)
	v.setDartByRange([]opendart.ListItem{offers.held, offers.rival, offers.withdrawal})
	if err := c.poll(wp8bKST(w2OfferDay, 10, 2, 0)); err != nil {
		t.Fatal(err)
	}
	live := w2PollUntilSell(t, c, v, withdrawn, offers.end)
	if parent := c.runner.state.filings[offers.withdrawal.RceptNo].parent; parent != offers.rival.RceptNo {
		t.Fatalf("setup: withdrawal linked to %q", parent)
	}
	court := w2CourtTenderSell(t, w2SessionsAfterOffer(-1), w2SessionsAfterOffer(20), func(seq uint64) []timeline.Fact {
		return []timeline.Fact{
			wp8bCourtDisclosureFact(t, seq, offers.held, v.zipBytes(offers.held.RceptNo), tender.Parser{}, ""),
			wp8bCourtDisclosureFact(t, seq+1, offers.rival, v.zipBytes(offers.rival.RceptNo), tender.Parser{}, ""),
			wp8bCourtDisclosureFact(t, seq+2, offers.withdrawal, v.zipBytes(offers.withdrawal.RceptNo), tender.Parser{}, offers.rival.RceptNo),
		}
	})
	if live != court {
		t.Fatalf("live sold on %s, court decided to sell on %s", live.ISO(), court.ISO())
	}
	st := c.runner.state
	if !st.isConsumed(offers.rival.RceptNo) || st.filings[offers.withdrawal.RceptNo].status != liveFilingDone {
		t.Fatalf("the withdrawn rival lineage must be consumed and its withdrawal settled: consumed=%v status=%s", st.isConsumed(offers.rival.RceptNo), st.filings[offers.withdrawal.RceptNo].status)
	}
}

func TestW2LiveWithdrawalCancelsOnlyWorkingBuysOfItsOwnLineage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withdraw   func(o w2RivalOffers, v *wp8bVenue, t *testing.T) opendart.ListItem
		wantCancel int
	}{
		{"rival_offer_withdrawn", func(o w2RivalOffers, _ *wp8bVenue, _ *testing.T) opendart.ListItem { return o.withdrawal }, 0},
		{"entered_offer_withdrawn", func(o w2RivalOffers, v *wp8bVenue, t *testing.T) opendart.ListItem {
			return w2TenderFiling(t, v, w2OfferDay, 24, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(o.held.RceptNo))
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			offers := w2AddRivalOffers(t, v, w2OfferDay)
			c, _ := w2EnterTender(t, v, f, offers.held, w2OfferDay)
			v.setDartByRange([]opendart.ListItem{offers.held, offers.rival})
			if err := c.poll(wp8bKST(w2OfferDay, 10, 1, 0)); err != nil {
				t.Fatal(err)
			}
			withdrawal := tc.withdraw(offers, v, t)
			v.setDartByRange([]opendart.ListItem{offers.held, offers.rival, withdrawal})
			if err := c.poll(wp8bKST(w2OfferDay, 10, 2, 0)); err != nil {
				t.Fatal(err)
			}
			v.mu.Lock()
			cancels := v.cancelPost
			v.mu.Unlock()
			if cancels != tc.wantCancel {
				t.Fatalf("cancel requests=%d, want %d", cancels, tc.wantCancel)
			}
			wantPending, wantConsumed := offers.held.RceptNo, false
			if tc.wantCancel == 1 {
				wantPending, wantConsumed = "", true
			}
			st := c.runner.state
			if st.pendingRcept[w2TenderSym] != wantPending || st.isConsumed(offers.held.RceptNo) != wantConsumed {
				t.Fatalf("entry lineage after the withdrawal: pending=%q consumed=%v, want %q %v", st.pendingRcept[w2TenderSym], st.isConsumed(offers.held.RceptNo), wantPending, wantConsumed)
			}
			if strings.Contains(c.runner.state.targetExit[w2TenderSym].ISO(), w2OfferDay.ISO()) {
				t.Fatalf("no position is held, exit must not be scheduled for today")
			}
		})
	}
}
