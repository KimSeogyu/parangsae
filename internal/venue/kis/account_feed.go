package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func classifyVenueBoard(id spec.InstrumentID, rawMarket string, isDelisted bool) (spec.Board, error) {
	mktName := strings.TrimSpace(rawMarket)
	mktUpper := strings.ToUpper(mktName)
	if strings.Contains(mktUpper, "KONEX") || strings.Contains(mktName, "코넥스") ||
		strings.Contains(mktUpper, "ETN") || strings.Contains(mktUpper, "ELW") {
		return "", fmt.Errorf("kis venue meta %s: unsupported market %q", id, mktName)
	}
	if id.MarketType == spec.MarketETF {
		if strings.Contains(mktUpper, "KOSDAQ") || strings.Contains(mktName, "코스닥") {
			return "", fmt.Errorf("kis venue meta %s: ETF on unexpected KOSDAQ market %q", id, mktName)
		}
		if strings.Contains(mktUpper, "ETF") || strings.HasPrefix(mktUpper, "KOSPI") || strings.Contains(mktName, "유가증권") || isDelisted {
			return spec.BoardETF, nil
		}
		return "", fmt.Errorf("kis venue meta %s: unknown ETF market %q", id, mktName)
	}
	if strings.Contains(mktUpper, "ETF") {
		return "", fmt.Errorf("kis venue meta %s: equity symbol returned ETF market %q", id, mktName)
	}
	return classifySymbolMarket(id.NativeSymbol, mktName, isDelisted)
}

func krxTickTable(board spec.Board, dt timeline.Date) []spec.TickBand {
	band := func(minWon, stepWon int64) spec.TickBand {
		minPx, _ := fixed.Int128FromInt(minWon)
		stepPx, _ := fixed.Int128FromInt(stepWon)
		return spec.TickBand{MinPrice: minPx, TickSize: stepPx}
	}
	if board == spec.BoardETF {
		if dt.Before(timeline.MakeDate(2023, time.December, 11)) {
			return []spec.TickBand{band(0, 5)}
		}
		return []spec.TickBand{band(0, 1), band(2_000, 5)}
	}
	if !dt.Before(timeline.MakeDate(2023, time.January, 25)) {
		return []spec.TickBand{
			band(0, 1), band(2_000, 5), band(5_000, 10),
			band(20_000, 50), band(50_000, 100), band(200_000, 500), band(500_000, 1_000),
		}
	}
	if board == spec.BoardKOSDAQ {
		return []spec.TickBand{band(0, 1), band(1_000, 5), band(5_000, 10), band(10_000, 50), band(50_000, 100)}
	}
	return []spec.TickBand{
		band(0, 1), band(1_000, 5), band(5_000, 10),
		band(10_000, 50), band(50_000, 100), band(100_000, 500), band(500_000, 1_000),
	}
}

func (c *Client) FetchVenueMeta(ctx context.Context, ids []spec.InstrumentID) (execution.VenueMetaSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	snap := execution.VenueMetaSnapshot{
		Listings: make(map[spec.InstrumentID]spec.ListingSpec, len(ids)),
		Tradable: make(map[spec.InstrumentID]bool, len(ids)),
	}
	today := currentKSTDate()
	for _, id := range ids {
		if id.VenueID != spec.VenueIDKRX || (id.MarketType != spec.MarketEquity && id.MarketType != spec.MarketETF) {
			return execution.VenueMetaSnapshot{}, fmt.Errorf("kis venue meta: unsupported instrument %s", id)
		}
		listing, tradable, err := c.fetchOneVenueMeta(ctx, id, today)
		if err != nil {
			return execution.VenueMetaSnapshot{}, err
		}
		snap.Listings[id] = listing
		snap.Tradable[id] = tradable
	}
	return snap, nil
}

func (c *Client) fetchOneVenueMeta(ctx context.Context, id spec.InstrumentID, today timeline.Date) (spec.ListingSpec, bool, error) {
	res, err := c.fetchInquirePrice(ctx, id.NativeSymbol, "venue_meta")
	if err != nil {
		return spec.ListingSpec{}, false, err
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			RprsMrktKorName string `json:"rprs_mrkt_kor_name"`
			IscdStatClsCode string `json:"iscd_stat_cls_code"`
		} `json:"output"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return spec.ListingSpec{}, false, err
	}
	if out.RtCd != "0" {
		return spec.ListingSpec{}, false, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	statusStr := strings.TrimSpace(out.Output.IscdStatClsCode)
	isDelisted := statusStr == statusNotTradable
	board, err := classifyVenueBoard(id, out.Output.RprsMrktKorName, isDelisted)
	if err != nil {
		return spec.ListingSpec{}, false, err
	}
	return spec.ListingSpec{
		InstrumentID: id,
		Board:        board,
		TickTable:    krxTickTable(board, today),
		LotStep:      fixed.ScaleInt128,
		QuoteAsset:   spec.AssetKRW,
		MarginAsset:  spec.AssetKRW,
		MarginMode:   spec.MarginCashOnly,
	}, !isDelisted, nil
}

type backfillReq struct {
	cal    spec.Calendar
	id     spec.InstrumentID
	fromUs int64
	toDate timeline.Date
	toUs   int64
}

func (c *Client) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return nil, err
	}
	toDate := cal.TradingDateAt(toUs)
	if toDate.IsZero() {
		toDate = currentKSTDate()
	}
	var events []execution.FeedEvent
	for id, byKind := range fromByInstrumentKind {
		if id.VenueID != spec.VenueIDKRX {
			continue
		}
		evs, err := c.backfillInstrumentBars(ctx, backfillReq{
			cal: cal, id: id, fromUs: byKind[timeline.FactBar], toDate: toDate, toUs: toUs,
		})
		if err != nil {
			return nil, err
		}
		events = append(events, evs...)
	}
	return events, nil
}

func (c *Client) backfillInstrumentBars(ctx context.Context, r backfillReq) ([]execution.FeedEvent, error) {
	fromDate := r.cal.AddTradingDays(r.toDate, -5)
	if r.fromUs > 0 {
		fromDate = r.cal.TradingDateAt(r.fromUs)
	}
	if fromDate.IsZero() || fromDate.After(r.toDate) {
		return nil, nil
	}
	board := c.cfg.boards[r.id]
	if board == "" {
		board = spec.BoardKOSPI
		if r.id.MarketType == spec.MarketETF {
			board = spec.BoardETF
		}
	}
	bars, err := c.fetchDailyDualOHLCV(ctx, DualOHLCVRequest{
		Symbol: r.id.NativeSymbol, Board: board, FromDate: fromDate, ToDate: r.toDate,
	})
	if err != nil {
		return nil, err
	}
	var out []execution.FeedEvent
	for _, b := range bars {
		availUs := r.cal.SessionCloseMicros(b.Bar.Date)
		if availUs <= r.fromUs || (r.toUs > 0 && availUs > r.toUs) {
			continue
		}
		ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: r.toUs}
		out = append(out, execution.FeedEvent{
			InstrumentID: r.id, Board: board, Fact: timeline.NewBarFact(ts, 0, b.Bar),
		})
	}
	return out, nil
}

func (c *Client) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	if ctx == nil {
		ctx = context.Background()
	}
	feedCh := make(chan execution.FeedEvent, max(1, len(c.cfg.universe)*2+1))
	errCh := make(chan error, 4)
	go c.runPollStream(ctx, feedCh, errCh)
	return feedCh, errCh
}

func (c *Client) runPollStream(ctx context.Context, feedCh chan<- execution.FeedEvent, errCh chan<- error) {
	defer close(feedCh)
	defer close(errCh)
	c.pollQuotesOnce(ctx, feedCh, errCh)
	if c.cfg.once {
		return
	}
	ticker := time.NewTicker(c.cfg.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.pollQuotesOnce(ctx, feedCh, errCh)
		}
	}
}

func (c *Client) pollQuotesOnce(ctx context.Context, feedCh chan<- execution.FeedEvent, errCh chan<- error) {
	for _, id := range c.cfg.universe {
		if id.VenueID != spec.VenueIDKRX {
			continue
		}
		if !c.pollOneSymbolQuote(ctx, id, feedCh, errCh) {
			return
		}
	}
	nowUs := time.Now().UTC().UnixMicro()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	_ = emitFeedEvent(ctx, feedCh, execution.FeedEvent{
		Fact: timeline.NewHorizonWatermarkFact(ts, 0, true),
	})
}

func (c *Client) pollOneSymbolQuote(ctx context.Context, id spec.InstrumentID, feedCh chan<- execution.FeedEvent, errCh chan<- error) bool {
	sq, err := c.FetchSessionQuote(ctx, id.NativeSymbol)
	if err != nil {
		if ctx.Err() == nil {
			select {
			case errCh <- err:
			default:
			}
		}
		return false
	}
	nowUs := time.Now().UTC().UnixMicro()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	board := c.cfg.boards[id]
	if halted, _ := sq.IsHalted(); halted {
		if !emitFeedEvent(ctx, feedCh, execution.FeedEvent{
			InstrumentID: id, Board: board, Fact: timeline.NewUniverseStatusFact(ts, 0, timeline.UniverseHalted),
		}) {
			return false
		}
	}
	qFact := timeline.NewQuoteL1Fact(ts, 0, timeline.QuoteL1Payload{
		BidPrice: sq.Price, BidQty: sq.Volume, AskPrice: sq.Price, AskQty: sq.Volume,
	})
	return emitFeedEvent(ctx, feedCh, execution.FeedEvent{InstrumentID: id, Board: board, Fact: qFact})
}

func emitFeedEvent(ctx context.Context, ch chan<- execution.FeedEvent, ev execution.FeedEvent) bool {
	select {
	case <-ctx.Done():
		return false
	case ch <- ev:
		return true
	}
}
