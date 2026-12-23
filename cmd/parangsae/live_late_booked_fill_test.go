package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const lateFillFundingSym = "000660"

func lateFillSells(t *testing.T, v *wp8bVenue, sym string) []int64 {
	t.Helper()
	var out []int64
	for _, p := range w2SellPosts(v) {
		if p["PDNO"] == sym {
			out = append(out, w2OrdQty(t, p))
		}
	}
	return out
}

func lateFillPollMustFail(t *testing.T, c *wp8bClockedRunner, day timeline.Date, minute int) {
	t.Helper()
	if err := c.poll(wp8bKST(day, 10, minute, 0)); err == nil {
		t.Fatalf("setup: the poll at %s 10:%02d must fail while the entry fill is missing from the ledger", day.ISO(), minute)
	}
}

func seedHoldingSoldNextSession(t *testing.T, f wp8bLiveFiles, qty int64) {
	t.Helper()
	led := w2SettledLedger(50_000_000 + qty*60_000)
	bought := w2SessionsAfterOffer(-5)
	w2ApplyFill(t, led, ledger.SideBuy, lateFillFundingSym, qty, 60_000, bought, bought)
	st := newLiveRuntimeState()
	st.targetExit[lateFillFundingSym] = w2SessionsAfterOffer(1)
	st.symbolMarket[lateFillFundingSym] = instrument.MarketKRXKOSPI
	w2SaveLedger(t, f, led, st)
}

func TestLiveEntryFillBookedLateIsStillSoldOnSchedule(t *testing.T) {
	t.Parallel()
	const fundingQty, fillWon = 400, 360_000
	for _, tc := range []struct {
		name      string
		withdrawn bool
		sellDay   timeline.Date
	}{
		{"on_the_planned_day", false, w2SessionsAfterOffer(9)},
		{"at_once_when_the_offer_was_withdrawn_meanwhile", true, w2SessionsAfterOffer(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bProductionSessionWindows
			seedHoldingSoldNextSession(t, f, fundingQty)
			offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
			c, qty := w2EnterTender(t, v, f, offer, w2OfferDay)
			v.fillOrder("0000001", qty, qty*fillWon, fillWon)
			lateFillPollMustFail(t, c, w2OfferDay, 1)
			if tc.withdrawn {
				withdrawal := w2TenderFiling(t, v, w2OfferDay, 32, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(offer.RceptNo))
				v.setDartByRange([]opendart.ListItem{offer, withdrawal})
			}
			lateFillPollMustFail(t, c, w2OfferDay, 2)

			funded := w2SessionsAfterOffer(1)
			lateFillPollMustFail(t, c, funded, 0)
			v.fillOrder("0000002", fundingQty, fundingQty*60_000, 60_000)
			if err := c.poll(wp8bKST(funded, 10, 1, 0)); err != nil {
				t.Fatalf("the sale proceeds cover the entry fill, so it must be booked now: %v", err)
			}
			if got := livePosQty(c.runner.led, w2TenderSym).WholeInt(); got != qty {
				t.Fatalf("setup: held %d shares after the late booking, want %d", got, qty)
			}
			for d := instrument.AddKRXTradingDays(funded, 1); !d.After(tc.sellDay); d = instrument.AddKRXTradingDays(d, 1) {
				if got := lateFillSells(t, v, w2TenderSym); len(got) != 0 {
					t.Fatalf("sold %v before %s, planned exit %s", got, d.ISO(), tc.sellDay.ISO())
				}
				if err := c.poll(wp8bKST(d, 10, 0, 0)); err != nil {
					t.Fatalf("poll on %s: %v", d.ISO(), err)
				}
			}
			if got := lateFillSells(t, v, w2TenderSym); len(got) != 1 || got[0] != qty {
				t.Fatalf("sell orders by %s: %v, want one for all %d shares", tc.sellDay.ISO(), got, qty)
			}
		})
	}
}

func TestLiveSharesBookedAfterTheRestWereSoldAreSoldToo(t *testing.T) {
	t.Parallel()
	const firstQty, restWon = 100, 730_000
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	c, qty := w2EnterTender(t, v, f, offer, w2OfferDay)
	v.fillOrder("0000001", firstQty, firstQty*60_000, 60_000)
	if err := c.poll(wp8bKST(w2OfferDay, 10, 1, 0)); err != nil {
		t.Fatalf("first slice: %v", err)
	}
	rest := qty - firstQty
	total := firstQty*60_000 + rest*restWon
	v.fillOrder("0000001", qty, total, total/qty)
	lateFillPollMustFail(t, c, w2OfferDay, 2)

	exitDay := w2SessionsAfterOffer(9)
	lateFillPollMustFail(t, c, exitDay, 0)
	if got := lateFillSells(t, v, w2TenderSym); len(got) != 1 || got[0] != firstQty {
		t.Fatalf("setup: sell orders %v, want one for the %d booked shares", got, firstQty)
	}
	v.fillOrder("0000002", firstQty, firstQty*60_000, 60_000)
	if err := c.poll(wp8bKST(exitDay, 10, 1, 0)); err != nil {
		t.Fatalf("the sale proceeds cover the rest of the entry fill, so it must be booked now: %v", err)
	}
	if got := lateFillSells(t, v, w2TenderSym); len(got) != 2 || got[1] != rest {
		t.Fatalf("sell orders %v, want a second one for the %d shares booked late", got, rest)
	}
}
