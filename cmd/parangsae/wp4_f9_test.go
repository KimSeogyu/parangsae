package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp4ParsedDisclosure(d timeline.Date, symbol string, fam event.Family, rceptNo, supersedes string) event.ParsedDisclosure {
	ts := int64(d.KSTMarketCloseMicros())
	return event.ParsedDisclosure{
		Family:      fam,
		RceptNo:     rceptNo,
		Supersedes:  supersedes,
		StockCode:   symbol,
		EventDate:   d,
		AvailableTs: ts,
	}
}

func TestWP4SupersedesChainDeterministicallyRejectsInvalidLinks(t *testing.T) {
	t.Parallel()
	parentDay := timeline.MakeDate(2024, time.May, 2)
	childDay := timeline.MakeDate(2024, time.May, 3)
	cases := []struct {
		name         string
		parentSymbol string
		parentFamily event.Family
		wantSubstr   []string
	}{
		{
			name:         "cross_symbol",
			parentSymbol: "000660",
			parentFamily: event.FamilyTender,
			wantSubstr:   []string{"cross-symbol", "005930", "000660", "20240502000001"},
		},
		{
			name:         "cross_family",
			parentSymbol: "005930",
			parentFamily: event.FamilyBuyback,
			wantSubstr:   []string{"cross-family", "tender", "buyback", "20240502000001"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docs := []event.ParsedDisclosure{
				wp4ParsedDisclosure(childDay, "005930", event.FamilyTender, "20240503000009", "20240502000001"),
				wp4ParsedDisclosure(childDay, "005930", event.FamilyTender, "20240503000002", "20240502000001"),
				wp4ParsedDisclosure(parentDay, tc.parentSymbol, tc.parentFamily, "20240502000001", ""),
			}
			var first string
			for i := 0; i < 64; i++ {
				err := codec.ValidateSupersedesChain(docs)
				if !errors.Is(err, codec.ErrInvalidSupersedesChain) {
					t.Fatalf("iteration %d: expected ErrInvalidSupersedesChain, got %v", i, err)
				}
				if i == 0 {
					first = err.Error()
					for _, sub := range tc.wantSubstr {
						if !strings.Contains(first, sub) {
							t.Fatalf("expected %q in error %q", sub, first)
						}
					}
				} else if err.Error() != first {
					t.Fatalf("iteration %d: non-deterministic error %q vs %q", i, err.Error(), first)
				}
			}
		})
	}
}

func wp4SupersedesPairsDocs(pairs int) []event.ParsedDisclosure {
	day := timeline.MakeDate(2024, time.May, 2)
	docs := make([]event.ParsedDisclosure, 0, pairs*2)
	for i := 0; i < pairs; i++ {
		parent := fmt.Sprintf("20240502%06d", 2*i+1)
		child := fmt.Sprintf("20240502%06d", 2*i+2)
		sym := fmt.Sprintf("%06d", 100000+i)
		docs = append(docs,
			wp4ParsedDisclosure(day, sym, event.FamilyTender, parent, ""),
			wp4ParsedDisclosure(day, sym, event.FamilyTender, child, parent),
		)
	}
	return docs
}

func BenchmarkWP4ValidateSupersedes5000Disclosures(b *testing.B) {
	docs := wp4SupersedesPairsDocs(2500)
	b.ResetTimer()
	for b.Loop() {
		if err := codec.ValidateSupersedesChain(docs); err != nil {
			b.Fatal(err)
		}
	}
}
