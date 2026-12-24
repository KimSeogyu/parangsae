package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var errEventSelectedUniverse = errors.New("cross-sectional strategy refuses an event-selected stream")

type courtStreams struct {
	dev        *timeline.Stream
	devSHA     string
	holdout    *timeline.Stream
	holdoutSHA string
}

func loadCourtStreams(cf courtFlags, logger *slog.Logger) (courtStreams, error) {
	var s courtStreams
	var err error
	s.dev, s.devSHA, err = loadReportedStream(cf.streamPath, logger)
	if err != nil {
		return courtStreams{}, fmt.Errorf("load --stream: %w", err)
	}
	if strings.TrimSpace(cf.holdoutPath) == "" {
		return s, nil
	}
	s.holdout, s.holdoutSHA, err = loadReportedStream(cf.holdoutPath, logger)
	if err != nil {
		return courtStreams{}, fmt.Errorf("load --holdout-stream: %w", err)
	}
	return s, nil
}

func firstFilingSymbol(s *timeline.Stream) (string, bool) {
	if s == nil {
		return "", false
	}
	last, ok := s.LastAvailable()
	if !ok {
		return "", false
	}
	cur := s.Cursor()
	end := timeline.NewDecisionTime(last.Micros())
	for {
		cf, more := cur.NextAt(end)
		if !more {
			return "", false
		}
		if f := cf.Value(); f.Kind == timeline.FactDisclosure {
			return f.Symbol, true
		}
	}
}

func requirePinnedHoldoutUniverse(strategyKey string, holdout *timeline.Stream) error {
	factory, err := resolveStrategyFactory(strategyKey)
	if err != nil {
		return err
	}
	strat, pinned := factory().(*monthlyETFStrat)
	if !pinned || holdout == nil {
		return nil
	}
	cur := holdout.Cursor()
	opened := false
	for _, step := range holdout.DecisionTimes() {
		session, err := ingestPinnedStep(strat, &cur, step)
		if err != nil {
			return err
		}
		if opened || session.IsZero() {
			continue
		}
		opened = true
		if err := strat.universe.requireSeen(strat.seen, lastCompletedMonth(session)); err != nil {
			return err
		}
	}
	return nil
}

func ingestPinnedStep(strat *monthlyETFStrat, cur *timeline.StreamCursor, step timeline.DecisionTime) (timeline.Date, error) {
	var session timeline.Date
	for cf, more := cur.NextAt(step); more; cf, more = cur.NextAt(step) {
		var err error
		switch p := cf.Value().Payload.(type) {
		case pit.MarketBar:
			session = p.Date
			err = strat.ingestBar(p)
		case ledger.CorpAction:
			err = strat.ingestCorpAction(p)
		}
		if err != nil {
			return timeline.Date{}, err
		}
	}
	return session, nil
}

func refuseEventSelectedUniverse(strategyKey string, s courtStreams) error {
	if err := requirePinnedHoldoutUniverse(strategyKey, s.holdout); err != nil {
		return fmt.Errorf("--holdout-stream: %w", err)
	}
	if !ranksWholeStream(strategyKey) {
		return nil
	}
	for _, in := range [...]struct {
		flag   string
		stream *timeline.Stream
	}{{"--stream", s.dev}, {"--holdout-stream", s.holdout}} {
		if sym, found := firstFilingSymbol(in.stream); found {
			return fmt.Errorf("%w: %s carries a filing for %s, so its bar symbols were assembled around events; build the universe from a preregistered symbol list", errEventSelectedUniverse, in.flag, sym)
		}
	}
	return nil
}
