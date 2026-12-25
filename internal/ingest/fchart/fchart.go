package fchart

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const MaxXMLResponseBytes int64 = 16 << 20

var (
	ErrInvalidFChartXML        = errors.New("fchart: missing <chartdata> root")
	ErrMalformedItem           = errors.New("fchart: malformed <item> row")
	ErrResponseTooLarge        = errors.New("fchart: response exceeds size limit")
	ErrConflictingDuplicateBar = errors.New("fchart: conflicting duplicate bar")
	ErrRedirectRefused         = errors.New("fchart: redirect refused")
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
		http: &http.Client{
			Timeout:       20 * time.Second,
			CheckRedirect: venuehttp.RefuseRedirects(ErrRedirectRefused),
		},
	}
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: invalid base URL", venuehttp.ErrInsecureScheme)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if !venuehttp.IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("%w: non-loopback http host %s", venuehttp.ErrInsecureScheme, u.Hostname())
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported scheme %q", venuehttp.ErrInsecureScheme, u.Scheme)
	}
}

func parseNonNegWholeInt128(raw string) (fixed.Int128, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Int128{}, err
	}
	if v < 0 {
		return fixed.Int128{}, fixed.ErrNegative
	}
	return fixed.Int128FromInt(v)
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
	Board  spec.Board
	Count  int
	Window DateWindow
}

func (c *Client) FetchDailyAdjustedReport(ctx context.Context, in DailyFetchRequest) ([]timeline.BarPayload, []NormalizedRow, error) {
	symbol := in.Symbol
	count := in.Count
	if err := opendart.ValidateKRXSymbol(symbol); err != nil {
		return nil, nil, err
	}
	if err := validateBaseURL(c.baseURL); err != nil {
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
	body, err := venuehttp.ReadBounded(resp.Body, MaxXMLResponseBytes, ErrResponseTooLarge)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("fchart status=%d symbol=%s", resp.StatusCode, symbol)
	}
	return ParseFChartXMLReport(string(body), symbol, in.Board, in.Window)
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

func parseItemOHLCV(parts []string, dt timeline.Date) (timeline.BarPayload, error) {
	po, err := parseNonNegWholeInt128(parts[1])
	if err != nil {
		return timeline.BarPayload{}, fmt.Errorf("%w: open %q: %w", ErrMalformedItem, parts[1], err)
	}
	ph, err := parseNonNegWholeInt128(parts[2])
	if err != nil {
		return timeline.BarPayload{}, fmt.Errorf("%w: high %q: %w", ErrMalformedItem, parts[2], err)
	}
	pl, err := parseNonNegWholeInt128(parts[3])
	if err != nil {
		return timeline.BarPayload{}, fmt.Errorf("%w: low %q: %w", ErrMalformedItem, parts[3], err)
	}
	pc, err := parseNonNegWholeInt128(parts[4])
	if err != nil {
		return timeline.BarPayload{}, fmt.Errorf("%w: close %q: %w", ErrMalformedItem, parts[4], err)
	}
	qv, err := parseNonNegWholeInt128(parts[5])
	if err != nil {
		return timeline.BarPayload{}, fmt.Errorf("%w: volume %q: %w", ErrMalformedItem, parts[5], err)
	}
	var flags uint16
	if po.IsZero() || qv.IsZero() {
		flags |= timeline.FactFlagBarHalted
	}
	return timeline.BarPayload{
		Date:   dt,
		Open:   po,
		High:   ph,
		Low:    pl,
		Close:  pc,
		Volume: qv,
		Flags:  flags,
	}, nil
}

func parseItemTag(tag, symbol string) (timeline.BarPayload, error) {
	dm := reItemData.FindStringSubmatch(tag)
	if len(dm) != 2 {
		return timeline.BarPayload{}, fmt.Errorf("%w: missing data attribute in %q", ErrMalformedItem, tag)
	}
	parts := strings.Split(dm[1], "|")
	if len(parts) != 6 {
		return timeline.BarPayload{}, fmt.Errorf("%w: expected 6 fields, got %d in %q", ErrMalformedItem, len(parts), dm[1])
	}
	dt, err := timeline.ParseDate(parts[0])
	if err != nil {
		return timeline.BarPayload{}, fmt.Errorf("%w: %w", ErrMalformedItem, err)
	}
	bar, err := parseItemOHLCV(parts, dt)
	if err != nil {
		return timeline.BarPayload{}, err
	}
	bar.Symbol = symbol
	return bar, nil
}

func sameOHLCV(a, b timeline.BarPayload) bool {
	return a.Open == b.Open &&
		a.High == b.High &&
		a.Low == b.Low &&
		a.Close == b.Close &&
		a.Volume == b.Volume
}

func setPrevCloses(bars []timeline.BarPayload) {
	var prevClose fixed.Int128
	for i := range bars {
		bars[i].PrevClose = prevClose
		if !bars[i].Close.IsZero() {
			prevClose = bars[i].Close
		}
	}
}

func recordUniqueBar(seen map[int]timeline.BarPayload, bar timeline.BarPayload) (bool, error) {
	if prev, dup := seen[bar.Date.Int()]; dup {
		if sameOHLCV(prev, bar) {
			return false, nil
		}
		return false, fmt.Errorf("%w on %s", ErrConflictingDuplicateBar, bar.Date.ISO())
	}
	seen[bar.Date.Int()] = bar
	return true, nil
}

func keepLatestBaseline(baseline []timeline.BarPayload, bar timeline.BarPayload) []timeline.BarPayload {
	switch {
	case bar.Close.IsZero():
		return baseline
	case len(baseline) == 0 || bar.Date.After(baseline[0].Date):
		return []timeline.BarPayload{bar}
	case bar.Date == baseline[0].Date:
		return append(baseline, bar)
	default:
		return baseline
	}
}

func parseWindowRows(xmlBody, symbol string, window DateWindow) ([]timeline.BarPayload, error) {
	cleaned, err := stripFChartCommentsAndCDATA(xmlBody)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(strings.ToLower(cleaned), "<chartdata") {
		return nil, ErrInvalidFChartXML
	}
	tags := reItemTag.FindAllString(cleaned, -1)
	rows := make([]timeline.BarPayload, 0, len(tags))
	var baseline []timeline.BarPayload
	for _, tag := range tags {
		bar, err := parseItemTag(tag, symbol)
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

func ParseFChartXMLReport(xmlBody, symbol string, board spec.Board, window DateWindow) ([]timeline.BarPayload, []NormalizedRow, error) {
	parsed, err := parseWindowRows(xmlBody, symbol, window)
	if err != nil {
		return nil, nil, err
	}
	bars := make([]timeline.BarPayload, 0, len(parsed))
	var normalized []NormalizedRow
	seenDates := make(map[int]timeline.BarPayload, len(parsed))
	for _, row := range parsed {
		bar, rows, err := normalizeBarBounds(row, board)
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
