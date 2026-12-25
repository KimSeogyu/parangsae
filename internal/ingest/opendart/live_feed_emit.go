package opendart

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type filteredFiling struct {
	item  ListItem
	board spec.Board
	dt    timeline.Date
}

func (f *LiveFeed) filterRelevantFilings(items []ListItem, maxUs int64) []filteredFiling {
	var out []filteredFiling
	for _, it := range items {
		ff, ok := f.classifyListItem(it, maxUs)
		if ok {
			out = append(out, ff)
		}
	}
	return out
}

func (f *LiveFeed) classifyListItem(it ListItem, maxUs int64) (filteredFiling, bool) {
	sym := strings.TrimSpace(it.StockCode)
	rceptNo := strings.TrimSpace(it.RceptNo)
	if ValidateKRXSymbol(sym) != nil || ValidateRceptNo(rceptNo) != nil {
		return filteredFiling{}, false
	}
	if strings.TrimSpace(it.CorpCls) == "N" || strings.Contains(it.Rm, "넥") {
		return filteredFiling{}, false
	}
	if f.symSet != nil && !f.symSet[sym] {
		return filteredFiling{}, false
	}
	board, ok := ResolveMarketFromFiling(it.CorpCls, it.Rm)
	if !ok {
		f.mu.Lock()
		board, ok = f.boardBySym[sym]
		f.mu.Unlock()
		if !ok {
			return filteredFiling{}, false
		}
	}
	dt, err := parseRceptDate(rceptNo, it.RceptDt)
	if err != nil || f.cal.DayStartMicros(dt) > maxUs {
		return filteredFiling{}, false
	}
	f.recordFilingMetadata(sym, board, strings.TrimSpace(it.CorpCode))
	if _, matched := codec.DisclosureFamily(it.ReportNm); !matched {
		return filteredFiling{}, false
	}
	it.StockCode = sym
	it.RceptNo = rceptNo
	it.CorpCode = strings.TrimSpace(it.CorpCode)
	it.CorpName = strings.TrimSpace(it.CorpName)
	return filteredFiling{item: it, board: board, dt: dt}, true
}

func (f *LiveFeed) recordFilingMetadata(sym string, board spec.Board, corpCode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.boardBySym[sym]; !exists {
		f.boardBySym[sym] = board
	}
	if ValidateCorpCode(corpCode) == nil {
		f.corpBySym[sym] = corpCode
	}
}

func (f *LiveFeed) fetchPlainTextForFiling(ctx context.Context, rceptNo string) (string, error) {
	f.mu.Lock()
	cached, ok := f.plainByRcept[rceptNo]
	f.mu.Unlock()
	if ok {
		return cached, nil
	}
	var txt string
	var err error
	if f.cacheDir != "" {
		var zipPath string
		zipPath, err = f.client.FetchDocumentZipCached(ctx, rceptNo, f.cacheDir)
		if err == nil {
			txt, err = ReadZipPlainText(zipPath)
		}
	} else {
		txt, err = f.client.fetchDocumentPlainText(ctx, rceptNo)
	}
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	if len(f.plainByRcept) >= maxLiveCachedDocs {
		clear(f.plainByRcept)
	}
	f.plainByRcept[rceptNo] = txt
	f.mu.Unlock()
	return txt, nil
}

func (f *LiveFeed) resolveFilingAvailUs(rceptNo string, dt timeline.Date, nowUs int64, backfill bool) int64 {
	if backfill {
		closeUs := f.cal.SessionCloseMicros(dt)
		if closeUs > 0 && closeUs <= nowUs {
			return closeUs
		}
		dayStart := f.cal.DayStartMicros(dt)
		return max(dayStart, nowUs)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if prev, ok := f.firstSeenUs[rceptNo]; ok {
		return prev
	}
	availUs := max(nowUs, f.cal.DayStartMicros(dt))
	f.firstSeenUs[rceptNo] = availUs
	return availUs
}

func (f *LiveFeed) processItems(ctx context.Context, items []ListItem, nowUs int64, backfill bool) ([]execution.FeedEvent, []error, error) {
	filings := f.filterRelevantFilings(items, nowUs)
	if len(filings) == 0 {
		return nil, nil, nil
	}
	var nonFatal []error
	boardByRcept := make(map[string]spec.Board, len(filings))
	batch := make([]RawDisclosure, 0, len(filings))
	for _, ff := range filings {
		plain, err := f.fetchPlainTextForFiling(ctx, ff.item.RceptNo)
		if err != nil {
			nonFatal = append(nonFatal, fmt.Errorf("opendart live_feed doc %s: %w", ff.item.RceptNo, err))
			continue
		}
		availUs := f.resolveFilingAvailUs(ff.item.RceptNo, ff.dt, nowUs, backfill)
		raw := RawDisclosure{
			Item:        ff.item,
			PlainText:   plain,
			AvailableTs: availUs,
			TimeSource:  TimeSourceObservedLive,
		}
		f.mu.Lock()
		f.rawByRcept[ff.item.RceptNo] = raw
		f.mu.Unlock()
		boardByRcept[ff.item.RceptNo] = ff.board
		batch = append(batch, raw)
	}
	linked, err := f.linkWithHistory(batch)
	if err != nil {
		return nil, nonFatal, err
	}
	return f.emitDisclosureEvents(linked, emitOpts{boardByRcept: boardByRcept, nowUs: nowUs, backfill: backfill}, nonFatal)
}

type emitOpts struct {
	boardByRcept map[string]spec.Board
	nowUs        int64
	backfill     bool
}

func (f *LiveFeed) linkWithHistory(batch []RawDisclosure) ([]RawDisclosure, error) {
	if len(batch) == 0 {
		return nil, nil
	}
	f.mu.Lock()
	merged := make([]RawDisclosure, 0, len(f.rawByRcept))
	for _, r := range f.rawByRcept {
		merged = append(merged, r)
	}
	f.mu.Unlock()
	return LinkAmendmentChains(merged)
}

func (f *LiveFeed) emitDisclosureEvents(linked []RawDisclosure, opts emitOpts, nonFatal []error) ([]execution.FeedEvent, []error, error) {
	var evs []execution.FeedEvent
	perSymCount := make(map[string]int64)
	for _, ld := range linked {
		board, inBatch := opts.boardByRcept[ld.Item.RceptNo]
		if !inBatch {
			continue
		}
		f.mu.Lock()
		already := f.emittedRcepts[ld.Item.RceptNo]
		f.mu.Unlock()
		if already {
			continue
		}
		ev, err := f.buildDisclosureFeedEvent(ld, board, opts, perSymCount)
		if err != nil {
			if !errors.Is(err, codec.ErrUnsupportedDisclosureFamily) {
				nonFatal = append(nonFatal, fmt.Errorf("opendart live_feed decode %s: %w", ld.Item.RceptNo, err))
			}
			continue
		}
		f.mu.Lock()
		f.emittedRcepts[ld.Item.RceptNo] = true
		f.mu.Unlock()
		evs = append(evs, ev)
	}
	return evs, nonFatal, nil
}

func (f *LiveFeed) buildDisclosureFeedEvent(ld RawDisclosure, board spec.Board, opts emitOpts, perSymCount map[string]int64) (execution.FeedEvent, error) {
	sym := ld.Item.StockCode
	in := event.DisclosureInput{
		RceptNo: ld.Item.RceptNo, RceptDt: ld.Item.RceptDt, StockCode: sym,
		CorpName: ld.Item.CorpName, ReportName: ld.Item.ReportNm, PlainText: ld.PlainText,
	}
	parsed, err := codec.ParseDisclosure(in)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	parsed.Supersedes = ld.Supersedes
	parsed.AvailableTs = ld.AvailableTs
	if opts.backfill {
		n := perSymCount[sym]
		perSymCount[sym] = n + 1
		if parsed.AvailableTs+n <= opts.nowUs {
			parsed.AvailableTs += n
		}
	}
	if parsed.EventDate.IsZero() {
		if parsed.EventDate, err = parseRceptDate(ld.Item.RceptNo, ld.Item.RceptDt); err != nil {
			return execution.FeedEvent{}, err
		}
	}
	f.mu.Lock()
	seq := f.nextSeqLocked()
	f.mu.Unlock()
	fact, err := codec.ToDisclosureFact(parsed, 0, f.cal, seq)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	return execution.FeedEvent{InstrumentID: krxBoardInstrumentID(board, sym), Board: board, Fact: fact}, nil
}

func minBoundedTs(cur, cand int64) int64 {
	if cur == 0 || cand < cur {
		return cand
	}
	return cur
}

func (f *LiveFeed) resolveBackfillStartUs(fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) int64 {
	var minSpecial, minAny int64
	for _, byKind := range fromByInstrumentKind {
		for k, ts := range byKind {
			if ts <= 0 || ts > toUs {
				continue
			}
			minAny = minBoundedTs(minAny, ts)
			if k == timeline.FactDisclosure || k == timeline.FactCorpAction {
				minSpecial = minBoundedTs(minSpecial, ts)
			}
		}
	}
	if minSpecial > 0 {
		return minSpecial
	}
	if minAny > 0 {
		return minAny
	}
	return toUs - int64(f.backfillDays)*86_400*1_000_000
}

func filterBackfillEvents(evs []execution.FeedEvent, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) []execution.FeedEvent {
	out := make([]execution.FeedEvent, 0, len(evs))
	for _, ev := range evs {
		avail := ev.Fact.TS.SourceAvailable
		if avail <= 0 || avail > toUs {
			continue
		}
		if byKind := fromByInstrumentKind[ev.InstrumentID]; byKind != nil {
			if wm := byKind[ev.Fact.Kind]; wm > 0 && avail <= wm {
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

func sortFeedEvents(evs []execution.FeedEvent) {
	slices.SortStableFunc(evs, func(a, b execution.FeedEvent) int {
		return cmp.Or(
			cmp.Compare(a.Fact.TS.SourceAvailable, b.Fact.TS.SourceAvailable),
			cmp.Compare(timeline.FactKindPriority(a.Fact.Kind), timeline.FactKindPriority(b.Fact.Kind)),
			cmp.Compare(a.Fact.TS.SourceEvent, b.Fact.TS.SourceEvent),
			strings.Compare(a.InstrumentID.String(), b.InstrumentID.String()),
			strings.Compare(timeline.FactDiscriminator(a.Fact), timeline.FactDiscriminator(b.Fact)),
			cmp.Compare(a.Fact.TS.IngestSeq, b.Fact.TS.IngestSeq),
		)
	})
}
