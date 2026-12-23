package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type liveDistributionBook struct {
	OpeningCashTicks *int64                   `json:"opening_cash_ticks"`
	Booked           []liveBookedDistribution `json:"booked"`
}

func (b *liveDistributionBook) UnmarshalJSON(raw []byte) error {
	type fields liveDistributionBook
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f fields
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("distributions: %w", err)
	}
	if f.OpeningCashTicks == nil || f.Booked == nil {
		return errors.New("distributions need both opening_cash_ticks and booked")
	}
	*b = liveDistributionBook(f)
	return nil
}

func distributionTotals(booked []liveBookedDistribution) (openingCash, earned int64, err error) {
	for _, d := range booked {
		total := &earned
		if d.InOpeningCash {
			total = &openingCash
		}
		if *total, err = fixed.CheckedAdd(*total, d.CashTicks); err != nil {
			return 0, 0, err
		}
	}
	return openingCash, earned, nil
}

func encodeDistributions(st *liveRuntimeState) (liveDistributionBook, error) {
	if st.venue != liveVenueSim {
		if len(st.distributions) > 0 {
			return liveDistributionBook{}, errors.New("live: only the simulated venue books distributions")
		}
		return liveDistributionBook{}, nil
	}
	openingCash, _, err := distributionTotals(st.distributions)
	if err != nil {
		return liveDistributionBook{}, err
	}
	return liveDistributionBook{OpeningCashTicks: &openingCash, Booked: append([]liveBookedDistribution{}, st.distributions...)}, nil
}

func decodeDistributions(snap liveLedgerSnapshot) ([]liveBookedDistribution, error) {
	book := snap.Distributions
	if snap.StrategyState.Venue != string(liveVenueSim) {
		if book.Booked != nil {
			return nil, errors.New("decode ledger snapshot: distributions belong to the simulated venue only")
		}
		return nil, nil
	}
	if book.Booked == nil {
		return nil, errors.New("decode ledger snapshot: missing distributions of the simulated venue")
	}
	for i, d := range book.Booked {
		if err := d.Verify(); err != nil {
			return nil, fmt.Errorf("decode ledger snapshot: %w", err)
		}
		if slices.ContainsFunc(book.Booked[:i], func(e liveBookedDistribution) bool { return e.Symbol == d.Symbol && e.ExDate == d.ExDate }) {
			return nil, fmt.Errorf("decode ledger snapshot: distribution of %s on %s appears twice", d.Symbol, d.ExDate.ISO())
		}
	}
	openingCash, earned, err := distributionTotals(book.Booked)
	if err != nil {
		return nil, err
	}
	if earned != snap.DividendsEarnedTicks {
		return nil, fmt.Errorf("decode ledger snapshot: distributions add up to %d ticks but dividends_earned_ticks is %d", earned, snap.DividendsEarnedTicks)
	}
	if openingCash != *book.OpeningCashTicks {
		return nil, fmt.Errorf("decode ledger snapshot: distributions in the opening cash add up to %d ticks but opening_cash_ticks is %d", openingCash, *book.OpeningCashTicks)
	}
	return book.Booked, nil
}
