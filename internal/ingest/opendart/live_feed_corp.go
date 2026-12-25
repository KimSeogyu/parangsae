package opendart

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func krxBoardInstrumentID(board spec.Board, sym string) spec.InstrumentID {
	mt := spec.MarketEquity
	if board == spec.BoardETF {
		mt = spec.MarketETF
	}
	return spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mt, NativeSymbol: sym}
}

func (f *LiveFeed) targetCorpActionSymbols() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.explicitSyms) > 0 {
		return slices.Clone(f.explicitSyms)
	}
	seen := make(map[string]bool, len(f.boardBySym))
	for sym := range f.boardBySym {
		seen[sym] = true
	}
	out := make([]string, 0, len(seen))
	for sym := range seen {
		out = append(out, sym)
	}
	slices.Sort(out)
	return out
}

func (f *LiveFeed) snapshotKnownBoardsAndCorps() (map[string]spec.Board, map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.boardBySym), maps.Clone(f.corpBySym)
}

func (f *LiveFeed) ensureCorpCode(ctx context.Context, sym string, corps map[string]string) (string, bool, error) {
	if code := corps[sym]; ValidateCorpCode(code) == nil {
		return code, true, nil
	}
	f.mu.Lock()
	ready := f.corpCodesReady
	f.mu.Unlock()
	if ready {
		return "", false, nil
	}
	table, err := f.client.FetchCorpCodesCached(ctx, f.cacheDir)
	if err != nil {
		return "", false, err
	}
	f.mu.Lock()
	for s, entry := range table {
		if _, ok := f.corpBySym[s]; !ok {
			f.corpBySym[s] = entry.CorpCode
		}
	}
	f.corpCodesReady = true
	code := f.corpBySym[sym]
	f.mu.Unlock()
	return code, ValidateCorpCode(code) == nil, nil
}

func (f *LiveFeed) collectCorpActionEvents(ctx context.Context, fromDate, toDate timeline.Date, maxUs int64) ([]execution.FeedEvent, error) {
	if !f.corpActions {
		return nil, nil
	}
	syms := f.targetCorpActionSymbols()
	if len(syms) == 0 {
		return nil, nil
	}
	boards, corps := f.snapshotKnownBoardsAndCorps()
	var out []execution.FeedEvent
	for _, sym := range syms {
		board, ok := boards[sym]
		if !ok {
			continue
		}
		corpCode, hasCorp, err := f.ensureCorpCode(ctx, sym, corps)
		if err != nil {
			return nil, err
		}
		if !hasCorp {
			continue
		}
		actions, err := f.client.FetchCorpActions(ctx, CorpActionsRequest{
			CorpCode: corpCode, StockCode: sym, FromDate: fromDate, ToDate: toDate,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, f.buildCorpActionFeedEvents(sym, board, actions, corpActionBounds{from: fromDate, to: toDate, maxUs: maxUs})...)
	}
	return out, nil
}

type corpActionBounds struct {
	from, to timeline.Date
	maxUs    int64
}

func (f *LiveFeed) buildCorpActionFeedEvents(sym string, board spec.Board, actions []CorpActionEvent, b corpActionBounds) []execution.FeedEvent {
	var out []execution.FeedEvent
	id := krxBoardInstrumentID(board, sym)
	for _, act := range actions {
		if act.EffectiveDate.IsZero() || act.EffectiveDate.Before(b.from) || act.EffectiveDate.After(b.to) {
			continue
		}
		availUs := f.cal.SessionOpenMicros(act.EffectiveDate)
		if availUs <= 0 || availUs > b.maxUs {
			continue
		}
		payload, ok := toTimelineCorpActionPayload(id, sym, act)
		if !ok {
			continue
		}
		dedupKey := fmt.Sprintf("%s:%s:%d:%s", sym, act.EffectiveDate.ISO(), payload.Kind, act.RceptNo)
		f.mu.Lock()
		already := f.emittedActions[dedupKey]
		if !already {
			f.emittedActions[dedupKey] = true
		}
		seq := f.nextSeqLocked()
		f.mu.Unlock()
		if already {
			continue
		}
		ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: seq}
		out = append(out, execution.FeedEvent{InstrumentID: id, Board: board, Fact: timeline.NewCorpActionFact(ts, 0, payload)})
	}
	return out
}

func toTimelineCorpActionPayload(id spec.InstrumentID, sym string, act CorpActionEvent) (timeline.CorpActionPayload, bool) {
	switch act.Kind {
	case ActionSplit:
		if act.Num <= 0 || act.Den <= 0 {
			return timeline.CorpActionPayload{}, false
		}
		return timeline.CorpActionPayload{
			Kind: timeline.CorpActionSplit, Num: act.Num, Den: act.Den, CashPerShare: act.CashPerShare,
		}, true
	case ActionRightsIssue:
		if act.Num <= 0 || act.Den <= 0 {
			return timeline.CorpActionPayload{}, false
		}
		entID := spec.InstrumentID{VenueID: id.VenueID, MarketType: id.MarketType, NativeSymbol: sym + ".RT"}.String()
		return timeline.CorpActionPayload{
			Kind: timeline.CorpActionRightsEntitlement, EntitlementInstrumentID: entID,
			Num: act.Num, Den: act.Den, CashPerShare: act.CashPerShare,
		}, true
	case ActionDelist:
		return timeline.CorpActionPayload{Kind: timeline.CorpActionDelist, CashPerShare: act.CashPerShare}, true
	default:
		return timeline.CorpActionPayload{}, false
	}
}
