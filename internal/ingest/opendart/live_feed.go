package opendart

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	defaultLivePollInterval = 15 * time.Second
	defaultLiveBackfillDays = 7
	maxLiveCachedDocs       = 4096
)

type LiveFeedConfig struct {
	Client       *Client
	CacheDir     string
	DetailTypes  []string
	Symbols      []string
	Boards       map[string]spec.Board
	PollInterval time.Duration
	BackfillDays int
	CorpActions  bool
	NowFn        func() time.Time
}

type LiveFeed struct {
	client       *Client
	cacheDir     string
	detailTypes  []string
	symSet       map[string]bool
	explicitSyms []string
	pollInterval time.Duration
	backfillDays int
	corpActions  bool
	nowFn        func() time.Time
	cal          spec.Calendar

	mu             sync.Mutex
	boardBySym     map[string]spec.Board
	corpBySym      map[string]string
	corpCodesReady bool
	plainByRcept   map[string]string
	rawByRcept     map[string]RawDisclosure
	firstSeenUs    map[string]int64
	emittedRcepts  map[string]bool
	emittedActions map[string]bool
	seq            uint64
}

func NewLiveFeed(cfg LiveFeedConfig) (*LiveFeed, error) {
	if cfg.Client == nil {
		return nil, errors.New("opendart: nil Client for LiveFeed")
	}
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return nil, err
	}
	symSet, syms, err := normalizeSymbolFilter(cfg.Symbols)
	if err != nil {
		return nil, err
	}
	boards, err := normalizeBoardMap(cfg.Boards)
	if err != nil {
		return nil, err
	}
	pollIv := cfg.PollInterval
	if pollIv <= 0 {
		pollIv = defaultLivePollInterval
	}
	backfillDays := cfg.BackfillDays
	if backfillDays <= 0 {
		backfillDays = defaultLiveBackfillDays
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	return &LiveFeed{
		client:         cfg.Client,
		cacheDir:       strings.TrimSpace(cfg.CacheDir),
		detailTypes:    normalizeDetailTypes(cfg.DetailTypes),
		symSet:         symSet,
		explicitSyms:   syms,
		pollInterval:   pollIv,
		backfillDays:   backfillDays,
		corpActions:    cfg.CorpActions,
		nowFn:          nowFn,
		cal:            cal,
		boardBySym:     boards,
		corpBySym:      make(map[string]string),
		plainByRcept:   make(map[string]string),
		rawByRcept:     make(map[string]RawDisclosure),
		firstSeenUs:    make(map[string]int64),
		emittedRcepts:  make(map[string]bool),
		emittedActions: make(map[string]bool),
	}, nil
}

func normalizeDetailTypes(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, dt := range raw {
		s := strings.TrimSpace(dt)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func normalizeSymbolFilter(symbols []string) (map[string]bool, []string, error) {
	if len(symbols) == 0 {
		return nil, nil, nil
	}
	set := make(map[string]bool, len(symbols))
	out := make([]string, 0, len(symbols))
	for _, raw := range symbols {
		sym := strings.TrimSpace(raw)
		if err := ValidateKRXSymbol(sym); err != nil {
			return nil, nil, err
		}
		if set[sym] {
			continue
		}
		set[sym] = true
		out = append(out, sym)
	}
	slices.Sort(out)
	return set, out, nil
}

func normalizeBoardMap(src map[string]spec.Board) (map[string]spec.Board, error) {
	out := make(map[string]spec.Board, len(src))
	for rawSym, b := range src {
		sym := strings.TrimSpace(rawSym)
		if err := ValidateKRXSymbol(sym); err != nil {
			return nil, err
		}
		if b != spec.BoardKOSPI && b != spec.BoardKOSDAQ && b != spec.BoardETF {
			return nil, fmt.Errorf("opendart: unsupported KRX board %q for %s", b, sym)
		}
		out[sym] = b
	}
	return out, nil
}

func (f *LiveFeed) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	if toUs <= 0 {
		toUs = f.nowFn().UTC().UnixMicro()
	}
	fromUs := f.resolveBackfillStartUs(fromByInstrumentKind, toUs)
	fromDate := f.cal.TradingDateAt(fromUs)
	toDate := f.cal.TradingDateAt(toUs)
	if fromDate.After(toDate) {
		fromDate = toDate
	}
	items, err := f.fetchWindowList(ctx, fromDate, toDate)
	if err != nil {
		return nil, err
	}
	evs, nonFatal, err := f.processItems(ctx, items, toUs, true)
	if err != nil {
		return nil, err
	}
	if len(nonFatal) > 0 {
		return nil, errors.Join(nonFatal...)
	}
	caEvs, err := f.collectCorpActionEvents(ctx, fromDate, toDate, toUs)
	if err != nil {
		return nil, err
	}
	evs = filterBackfillEvents(append(evs, caEvs...), fromByInstrumentKind, toUs)
	sortFeedEvents(evs)
	return evs, nil
}

func (f *LiveFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	evCh := make(chan execution.FeedEvent, 64)
	errCh := make(chan error, 16)
	go f.streamLoop(ctx, evCh, errCh)
	return evCh, errCh
}

func (f *LiveFeed) streamLoop(ctx context.Context, evCh chan<- execution.FeedEvent, errCh chan<- error) {
	defer close(evCh)
	defer close(errCh)
	f.pollOnce(ctx, evCh, errCh)
	ticker := time.NewTicker(f.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.pollOnce(ctx, evCh, errCh)
		}
	}
}

func (f *LiveFeed) pollOnce(ctx context.Context, evCh chan<- execution.FeedEvent, errCh chan<- error) {
	nowUs := f.nowFn().UTC().UnixMicro()
	toDate := f.cal.TradingDateAt(nowUs)
	fromDate := toDate.AddDays(-f.backfillDays)
	items, err := f.fetchWindowList(ctx, fromDate, toDate)
	if err != nil {
		sendErrNonBlocking(ctx, errCh, err)
		return
	}
	evs, nonFatal, err := f.processItems(ctx, items, nowUs, false)
	for _, nf := range nonFatal {
		sendErrNonBlocking(ctx, errCh, nf)
	}
	if err != nil {
		sendErrNonBlocking(ctx, errCh, err)
		return
	}
	caEvs, caErr := f.collectCorpActionEvents(ctx, fromDate, toDate, nowUs)
	if caErr != nil {
		sendErrNonBlocking(ctx, errCh, caErr)
	} else {
		evs = append(evs, caEvs...)
	}
	sortFeedEvents(evs)
	for _, ev := range evs {
		select {
		case evCh <- ev:
		case <-ctx.Done():
			return
		}
	}
}

func sendErrNonBlocking(ctx context.Context, errCh chan<- error, err error) {
	if err == nil {
		return
	}
	select {
	case errCh <- err:
	case <-ctx.Done():
	default:
	}
}

func (f *LiveFeed) fetchWindowList(ctx context.Context, fromDate, toDate timeline.Date) ([]ListItem, error) {
	var all []ListItem
	seen := make(map[string]bool)
	for _, dtTy := range f.detailTypes {
		items, err := f.client.FetchListRange(ctx, fromDate, toDate, dtTy)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			rcept := strings.TrimSpace(it.RceptNo)
			if rcept != "" && seen[rcept] {
				continue
			}
			if rcept != "" {
				seen[rcept] = true
			}
			all = append(all, it)
		}
	}
	return all, nil
}

func (f *LiveFeed) nextSeqLocked() uint64 {
	f.seq++
	return f.seq
}
