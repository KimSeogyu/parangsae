package main

import (
	"context"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type muxFeedSource struct {
	primary   execution.FeedEventSource
	secondary execution.FeedEventSource
	once      bool
}

func (m *muxFeedSource) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	pEvs, err := m.primary.BackfillRange(ctx, fromByInstrumentKind, toUs)
	if err != nil {
		return nil, err
	}
	sEvs, err := m.secondary.BackfillRange(ctx, fromByInstrumentKind, toUs)
	if err != nil {
		return nil, err
	}
	return append(pEvs, sEvs...), nil
}

func (m *muxFeedSource) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	outCh := make(chan execution.FeedEvent, 128)
	errCh := make(chan error, 16)
	pEvCh, pErrCh := m.primary.Stream(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		forwardFeedStream(ctx, feedForwardPair{inEv: pEvCh, inErr: pErrCh, outEv: outCh, outErr: errCh})
	}()
	go func() {
		defer wg.Done()
		if m.once {
			m.runSecondaryOnce(ctx, outCh, errCh)
			return
		}
		sEvCh, sErrCh := m.secondary.Stream(ctx)
		forwardFeedStream(ctx, feedForwardPair{inEv: sEvCh, inErr: sErrCh, outEv: outCh, outErr: errCh})
	}()
	go func() {
		wg.Wait()
		close(outCh)
		close(errCh)
	}()
	return outCh, errCh
}

func (m *muxFeedSource) runSecondaryOnce(ctx context.Context, outCh chan<- execution.FeedEvent, errCh chan<- error) {
	evs, err := m.secondary.BackfillRange(ctx, nil, time.Now().UTC().UnixMicro())
	if err != nil {
		sendFeedErr(ctx, errCh, err)
		return
	}
	for _, ev := range evs {
		select {
		case outCh <- ev:
		case <-ctx.Done():
			return
		}
	}
}

type feedForwardPair struct {
	inEv   <-chan execution.FeedEvent
	inErr  <-chan error
	outEv  chan<- execution.FeedEvent
	outErr chan<- error
}

func forwardFeedStream(ctx context.Context, p feedForwardPair) {
	for p.inEv != nil || p.inErr != nil {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-p.inEv:
			if !ok {
				p.inEv = nil
				continue
			}
			select {
			case p.outEv <- ev:
			case <-ctx.Done():
				return
			}
		case err, ok := <-p.inErr:
			if !ok {
				p.inErr = nil
				continue
			}
			sendFeedErr(ctx, p.outErr, err)
		}
	}
}

type onceFeedSource struct {
	inner execution.FeedEventSource
}

func (o *onceFeedSource) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	return o.inner.BackfillRange(ctx, fromByInstrumentKind, toUs)
}

func (o *onceFeedSource) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	outCh := make(chan execution.FeedEvent, 64)
	errCh := make(chan error, 4)
	go func() {
		defer close(outCh)
		defer close(errCh)
		nowUs := time.Now().UTC().UnixMicro()
		evs, err := o.inner.BackfillRange(ctx, nil, nowUs)
		if err != nil {
			sendFeedErr(ctx, errCh, err)
			return
		}
		for _, ev := range evs {
			select {
			case outCh <- ev:
			case <-ctx.Done():
				return
			}
		}
		ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
		select {
		case outCh <- execution.FeedEvent{Fact: timeline.NewHorizonWatermarkFact(ts, 0, true)}:
		case <-ctx.Done():
		}
	}()
	return outCh, errCh
}

func sendFeedErr(ctx context.Context, errCh chan<- error, err error) {
	if err == nil {
		return
	}
	select {
	case errCh <- err:
	case <-ctx.Done():
	default:
	}
}
