package sim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestAnAmountThatKISRevisesAfterTheBookingStopsTheAccount(t *testing.T) {
	for later, shown := range map[int64]string{
		600: "a distribution of 600 KRW", 476: "a distribution of 476 KRW", 303: "a distribution of 303 KRW",
		297: "a distribution of 297 KRW", 100: "a distribution of 100 KRW", 0: "no distribution",
	} {
		t.Run(fmt.Sprint(later), func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.publish(etf, 10_000, 23, map[int]int64{23: 300})
			v.now = kst(23, 18, 0, 0)
			v.wantBooked(paid(etf, 23, 300, 100))
			before, err := os.ReadFile(v.path)
			if err != nil {
				t.Fatal(err)
			}
			v.reopen()
			v.publish(etf, 10_000, 24, map[int]int64{23: later, 24: 200})
			v.now = kst(24, 18, 0, 0)
			_, err = v.broker.VerifyHoldings(context.Background())
			if !errors.Is(err, ErrMarketData) {
				t.Fatalf("300 KRW are booked and KIS shows %d: want ErrMarketData, got %v", later, err)
			}
			for _, part := range []string{etf, "2026-12-23", shown, "300 KRW per share"} {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("the error does not name %q: %v", part, err)
				}
			}
			v.wantAccountError(ErrMarketData)
			if after, err := os.ReadFile(v.path); err != nil || !slices.Equal(before, after) {
				t.Fatalf("a refused check changed the account file: %v", err)
			}
			v.publish(etf, 10_000, 24, map[int]int64{23: 300, 24: 200})
			v.wantBooked(paid(etf, 23, 300, 100), paid(etf, 24, 200, 100))
		})
	}
}

func TestABookedDistributionMayDisappearInWonRoundingAfterALaterSplit(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 24, map[int]int64{23: 3})
	v.now = kst(23, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 3, 100))
	v.trade("exit", 24, 10, 0, ledger.SideSell, 100)
	v.now = kst(24, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 3, 100))
	v.replaceRows(etf, flatRow(21, 10_000, 4_999), flatRow(22, 10_000, 4_999), flatRow(23, 9_997, 4_999), flatRow(24, 9_997, 4_999))
	v.now = kst(28, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 3, 100))
}

func TestABookedDistributionCannotBeCheckedWithoutTheRowBeforeIt(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 24, map[int]int64{23: 300})
	v.now = kst(23, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 300, 100))
	complete := v.quotes.rows[etf]
	v.quotes.rows[etf] = slices.Delete(slices.Clone(complete), 1, 2)
	v.now = kst(24, 18, 0, 0)
	v.wantVerifyError(ErrMarketData)
	v.quotes.rows[etf] = complete
	v.wantBooked(paid(etf, 23, 300, 100))
}
