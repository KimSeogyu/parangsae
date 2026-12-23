package engine

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveReplayState struct {
	bars      map[string]pit.MarketBar
	barAv     map[string]timeline.UtcMicros
	marks     map[string]fixed.Price
	discIdx   *pit.DisclosureIndex
	fundIdx   *pit.FundamentalIndex
	seriesIdx *pit.SeriesIndex
}

func validateLiveFact(f timeline.Fact) error {
	if _, err := timeline.NewStream([]timeline.Fact{f}); err != nil {
		return err
	}
	switch f.Kind {
	case timeline.FactBar:
		return validateBarLiveFact(f)
	case timeline.FactDisclosure:
		return validateDisclosureLiveFact(f)
	case timeline.FactFundamental:
		return validateFundamentalLiveFact(f)
	case timeline.FactSeries:
		return validateSeriesLiveFact(f)
	}
	return nil
}

func validateBarLiveFact(f timeline.Fact) error {
	bar, ok := f.Payload.(pit.MarketBar)
	if !ok {
		return fmt.Errorf("%w: FactBar got %T", ErrInvalidFactPayload, f.Payload)
	}
	if bar.Symbol == "" || bar.Symbol != f.Symbol {
		return fmt.Errorf("%w: FactBar symbol mismatch for %s", ErrInvalidFactPayload, f.Symbol)
	}
	return nil
}

func validateDisclosureLiveFact(f timeline.Fact) error {
	disc, ok := f.Payload.(pit.DisclosureRecord)
	if !ok {
		return fmt.Errorf("%w: FactDisclosure got %T", ErrInvalidFactPayload, f.Payload)
	}
	if strings.TrimSpace(disc.RceptNo) == "" {
		return pit.ErrEmptyRceptNo
	}
	return nil
}

func validateFundamentalLiveFact(f timeline.Fact) error {
	rec, ok := f.Payload.(pit.FundamentalRecord)
	if !ok {
		return fmt.Errorf("%w: FactFundamental got %T", ErrInvalidFactPayload, f.Payload)
	}
	if f.Symbol == "" || rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
		return fmt.Errorf("%w: FactFundamental metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
	}
	_, err := pit.ValidateFundamentalRecord(rec)
	return err
}

func validateSeriesLiveFact(f timeline.Fact) error {
	rec, ok := f.Payload.(pit.SeriesRecord)
	if !ok {
		return fmt.Errorf("%w: FactSeries got %T", ErrInvalidFactPayload, f.Payload)
	}
	if rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
		return fmt.Errorf("%w: FactSeries metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
	}
	_, err := pit.ValidateSeriesRecord(rec)
	return err
}

func (rs *liveReplayState) applyBar(f timeline.Fact) {
	bar := f.Payload.(pit.MarketBar)
	rs.bars[bar.Symbol] = bar
	rs.barAv[bar.Symbol] = f.TS.Available.Micros()
	if isValidVerifiedCloseMark(bar) {
		rs.marks[bar.Symbol] = bar.RawClose
		return
	}
	_, hasMark := rs.marks[bar.Symbol]
	if !hasMark && bar.RawClose.Ticks() > 0 && !bar.IsHalted && !bar.IsDelisted && !bar.IsVITriggered {
		rs.marks[bar.Symbol] = bar.RawClose
	}
}

func (rs *liveReplayState) applyFact(f timeline.Fact) error {
	switch f.Kind {
	case timeline.FactBar:
		rs.applyBar(f)
	case timeline.FactDisclosure:
		return rs.discIdx.Add(f.Payload.(pit.DisclosureRecord))
	case timeline.FactFundamental:
		return rs.fundIdx.Add(f.Payload.(pit.FundamentalRecord))
	case timeline.FactSeries:
		return rs.seriesIdx.Add(f.Payload.(pit.SeriesRecord))
	}
	return nil
}

func replayLiveFacts(facts []timeline.Fact) (*liveReplayState, error) {
	stream, err := timeline.NewStream(facts)
	if err != nil {
		return nil, err
	}
	rs := &liveReplayState{
		bars:      make(map[string]pit.MarketBar),
		barAv:     make(map[string]timeline.UtcMicros),
		marks:     make(map[string]fixed.Price),
		discIdx:   pit.NewDisclosureIndex(),
		fundIdx:   pit.NewFundamentalIndex(),
		seriesIdx: pit.NewSeriesIndex(),
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return rs, nil
	}
	cur := stream.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			return rs, nil
		}
		if err := rs.applyFact(cf.Value()); err != nil {
			return nil, err
		}
	}
}
