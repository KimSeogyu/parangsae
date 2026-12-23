package fchart

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const MaxXMLResponseBytes int64 = 16 << 20

var (
	ErrInvalidFChartXML        = errors.New("fchart: missing <chartdata> root")
	ErrMalformedItem           = errors.New("fchart: malformed <item> row")
	ErrResponseTooLarge        = errors.New("fchart: response exceeds size limit")
	ErrConflictingDuplicateBar = errors.New("fchart: conflicting duplicate bar")
)

var (
	reItemTag  = regexp.MustCompile(`<item\b[^>]*>`)
	reItemData = regexp.MustCompile(`\bdata="([^"]*)"`)
)

type Client struct {
	baseURL string
	http    *http.Client
}

func New(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "https://fchart.stock.naver.com"
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	lr := io.LimitReader(r, maxBytes+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}

func parseFixedPrice(raw string) (fixed.Price, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.PriceFromInt(v)
}

func parseFixedQty(raw string) (fixed.Qty, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Qty{}, err
	}
	return fixed.QtyFromInt(v)
}

type DateWindow struct {
	From    timeline.Date
	Through timeline.Date
}

func (w DateWindow) isAfter(d timeline.Date) bool {
	return !w.Through.IsZero() && d.After(w.Through)
}

type DailyFetchRequest struct {
	Symbol string
	Market instrument.Market
	Count  int
	Window DateWindow
}

func (c *Client) FetchDailyAdjustedReport(ctx context.Context, in DailyFetchRequest) ([]pit.MarketBar, []NormalizedRow, error) {
	symbol := in.Symbol
	count := in.Count
	if err := opendart.ValidateKRXSymbol(symbol); err != nil {
		return nil, nil, err
	}
	if count <= 0 {
		count = 4000
	}
	u := fmt.Sprintf("%s/sise.nhn?symbol=%s&timeframe=day&count=%d&requestType=0", c.baseURL, url.QueryEscape(symbol), count)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readBounded(resp.Body, MaxXMLResponseBytes)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("fchart status=%d symbol=%s", resp.StatusCode, symbol)
	}
	return ParseFChartXMLReport(string(body), symbol, in.Market, in.Window)
}

func stripFChartCommentsAndCDATA(xmlBody string) (string, error) {
	var sb strings.Builder
	sb.Grow(len(xmlBody))
	for i := 0; i < len(xmlBody); {
		if strings.HasPrefix(xmlBody[i:], "<!--") {
			end := strings.Index(xmlBody[i+4:], "-->")
			if end < 0 {
				return "", ErrInvalidFChartXML
			}
			i += 4 + end + 3
			continue
		}
		if strings.HasPrefix(xmlBody[i:], "<![CDATA[") {
			end := strings.Index(xmlBody[i+9:], "]]>")
			if end < 0 {
				return "", ErrInvalidFChartXML
			}
			i += 9 + end + 3
			continue
		}
		sb.WriteByte(xmlBody[i])
		i++
	}
	return sb.String(), nil
}

func parseItemOHLCV(parts []string, dt timeline.Date) (pit.MarketBar, error) {
	po, err := parseFixedPrice(parts[1])
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: open %q: %w", ErrMalformedItem, parts[1], err)
	}
	ph, err := parseFixedPrice(parts[2])
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: high %q: %w", ErrMalformedItem, parts[2], err)
	}
	pl, err := parseFixedPrice(parts[3])
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: low %q: %w", ErrMalformedItem, parts[3], err)
	}
	pc, err := parseFixedPrice(parts[4])
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: close %q: %w", ErrMalformedItem, parts[4], err)
	}
	qv, err := parseFixedQty(parts[5])
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: volume %q: %w", ErrMalformedItem, parts[5], err)
	}
	return pit.MarketBar{
		Date:     dt,
		RawOpen:  po,
		RawHigh:  ph,
		RawLow:   pl,
		RawClose: pc,
		Volume:   qv,
		IsHalted: po.IsZero() || qv.IsZero(),
	}, nil
}

func parseItemTag(tag, symbol string, market instrument.Market) (pit.MarketBar, error) {
	dm := reItemData.FindStringSubmatch(tag)
	if len(dm) != 2 {
		return pit.MarketBar{}, fmt.Errorf("%w: missing data attribute in %q", ErrMalformedItem, tag)
	}
	parts := strings.Split(dm[1], "|")
	if len(parts) != 6 {
		return pit.MarketBar{}, fmt.Errorf("%w: expected 6 fields, got %d in %q", ErrMalformedItem, len(parts), dm[1])
	}
	dt, err := timeline.ParseDate(parts[0])
	if err != nil {
		return pit.MarketBar{}, fmt.Errorf("%w: %w", ErrMalformedItem, err)
	}
	bar, err := parseItemOHLCV(parts, dt)
	if err != nil {
		return pit.MarketBar{}, err
	}
	bar.Symbol = symbol
	bar.Market = market
	return bar, nil
}

func sameOHLCV(a, b pit.MarketBar) bool {
	return a.RawOpen == b.RawOpen &&
		a.RawHigh == b.RawHigh &&
		a.RawLow == b.RawLow &&
		a.RawClose == b.RawClose &&
		a.Volume == b.Volume
}

func setPrevCloses(bars []pit.MarketBar) {
	var prevClose fixed.Price
	for i := range bars {
		bars[i].PrevClose = prevClose
		if !bars[i].RawClose.IsZero() {
			prevClose = bars[i].RawClose
		}
	}
}

func recordUniqueBar(seen map[int]pit.MarketBar, bar pit.MarketBar) (bool, error) {
	if prev, dup := seen[bar.Date.Int()]; dup {
		if sameOHLCV(prev, bar) {
			return false, nil
		}
		return false, fmt.Errorf("%w on %s", ErrConflictingDuplicateBar, bar.Date.ISO())
	}
	seen[bar.Date.Int()] = bar
	return true, nil
}

func keepLatestBaseline(baseline []pit.MarketBar, bar pit.MarketBar) []pit.MarketBar {
	switch {
	case bar.RawClose.IsZero():
		return baseline
	case len(baseline) == 0 || bar.Date.After(baseline[0].Date):
		return []pit.MarketBar{bar}
	case bar.Date == baseline[0].Date:
		return append(baseline, bar)
	default:
		return baseline
	}
}

func parseWindowRows(xmlBody, symbol string, market instrument.Market, window DateWindow) ([]pit.MarketBar, error) {
	cleaned, err := stripFChartCommentsAndCDATA(xmlBody)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(strings.ToLower(cleaned), "<chartdata") {
		return nil, ErrInvalidFChartXML
	}
	tags := reItemTag.FindAllString(cleaned, -1)
	rows := make([]pit.MarketBar, 0, len(tags))
	var baseline []pit.MarketBar
	for _, tag := range tags {
		bar, err := parseItemTag(tag, symbol, market)
		if err != nil {
			return nil, err
		}
		switch {
		case window.isAfter(bar.Date):
		case bar.Date.Before(window.From):
			baseline = keepLatestBaseline(baseline, bar)
		default:
			rows = append(rows, bar)
		}
	}
	return append(baseline, rows...), nil
}

func ParseFChartXMLReport(xmlBody, symbol string, market instrument.Market, window DateWindow) ([]pit.MarketBar, []NormalizedRow, error) {
	parsed, err := parseWindowRows(xmlBody, symbol, market, window)
	if err != nil {
		return nil, nil, err
	}
	bars := make([]pit.MarketBar, 0, len(parsed))
	var normalized []NormalizedRow
	seenDates := make(map[int]pit.MarketBar, len(parsed))
	for _, row := range parsed {
		bar, rows, err := normalizeBarBounds(row)
		if err != nil {
			return nil, nil, err
		}
		added, err := recordUniqueBar(seenDates, bar)
		if err != nil {
			return nil, nil, err
		}
		if added {
			bars = append(bars, bar)
			normalized = append(normalized, rows...)
		}
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].Date.Int() < bars[j].Date.Int() })
	sort.SliceStable(normalized, func(i, j int) bool { return normalized[i].Date.Int() < normalized[j].Date.Int() })
	setPrevCloses(bars)
	return bars, normalized, nil
}
