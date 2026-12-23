package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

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

func refuseEventSelectedUniverse(strategyKey string, s courtStreams) error {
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
