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

	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const (
	MaxXMLResponseBytes int64 = 16 << 20
	maxAdjOHLCDriftBps  int64 = 50
)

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

func (c *Client) FetchDailyAdjusted(ctx context.Context, symbol string, market instrument.Market, count int, maxDate timeline.Date) ([]pit.MarketBar, error) {
	if err := opendart.ValidateKRXSymbol(symbol); err != nil {
		return nil, err
	}
	if count <= 0 {
		count = 4000
	}
	u := fmt.Sprintf("%s/sise.nhn?symbol=%s&timeframe=day&count=%d&requestType=0", c.baseURL, url.QueryEscape(symbol), count)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readBounded(resp.Body, MaxXMLResponseBytes)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fchart status=%d symbol=%s", resp.StatusCode, symbol)
	}
	return ParseFChartXML(string(body), symbol, market, maxDate)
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

func normalizeAdjustedOHLC(po, ph, pl, pc fixed.Price) (fixed.Price, fixed.Price, bool) {
	if po.IsZero() || ph.IsZero() || pl.IsZero() || pc.IsZero() || pl.Ticks() > ph.Ticks() {
		return ph, pl, false
	}
	maxOC := po
	if pc.Ticks() > maxOC.Ticks() {
		maxOC = pc
	}
	minOC := po
	if pc.Ticks() < minOC.Ticks() {
		minOC = pc
	}
	if ph.Ticks() < maxOC.Ticks() {
		diff := maxOC.Ticks() - ph.Ticks()
		bps, err := fixed.MulDivCeil(diff, fixed.BpsDenom, maxOC.Ticks())
		if err != nil || bps > maxAdjOHLCDriftBps {
			return ph, pl, false
		}
		ph = maxOC
	}
	if pl.Ticks() > minOC.Ticks() {
		diff := pl.Ticks() - minOC.Ticks()
		bps, err := fixed.MulDivCeil(diff, fixed.BpsDenom, minOC.Ticks())
		if err != nil || bps > maxAdjOHLCDriftBps {
			return ph, pl, false
		}
		pl = minOC
	}
	return ph, pl, true
}

func ParseFChartXML(xmlBody, symbol string, market instrument.Market, maxDate timeline.Date) ([]pit.MarketBar, error) {
	cleaned, err := stripFChartCommentsAndCDATA(xmlBody)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(cleaned, "<chartdata") && !strings.Contains(strings.ToLower(cleaned), "<chartdata") {
		return nil, ErrInvalidFChartXML
	}
	type seenFChartRow struct {
		open  fixed.Price
		high  fixed.Price
		low   fixed.Price
		close fixed.Price
		vol   fixed.Qty
	}
	tags := reItemTag.FindAllString(cleaned, -1)
	bars := make([]pit.MarketBar, 0, len(tags))
	seenDates := make(map[int]seenFChartRow, len(tags))
	for _, tag := range tags {
		dm := reItemData.FindStringSubmatch(tag)
		if len(dm) != 2 {
			return nil, fmt.Errorf("%w: missing data attribute in %q", ErrMalformedItem, tag)
		}
		parts := strings.Split(dm[1], "|")
		if len(parts) != 6 {
			return nil, fmt.Errorf("%w: expected 6 fields, got %d in %q", ErrMalformedItem, len(parts), dm[1])
		}
		dt, err := timeline.ParseDate(parts[0])
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrMalformedItem, err)
		}
		po, err := parseFixedPrice(parts[1])
		if err != nil {
			return nil, fmt.Errorf("%w: open %q: %v", ErrMalformedItem, parts[1], err)
		}
		ph, err := parseFixedPrice(parts[2])
		if err != nil {
			return nil, fmt.Errorf("%w: high %q: %v", ErrMalformedItem, parts[2], err)
		}
		pl, err := parseFixedPrice(parts[3])
		if err != nil {
			return nil, fmt.Errorf("%w: low %q: %v", ErrMalformedItem, parts[3], err)
		}
		pc, err := parseFixedPrice(parts[4])
		if err != nil {
			return nil, fmt.Errorf("%w: close %q: %v", ErrMalformedItem, parts[4], err)
		}
		qv, err := parseFixedQty(parts[5])
		if err != nil {
			return nil, fmt.Errorf("%w: volume %q: %v", ErrMalformedItem, parts[5], err)
		}
		if !maxDate.IsZero() && dt.After(maxDate) {
			continue
		}
		isHalted := po.IsZero() || qv.IsZero()
		if !isHalted {
			normH, normL, ok := normalizeAdjustedOHLC(po, ph, pl, pc)
			if !ok {
				return nil, fmt.Errorf("%w: invalid OHLC bounds on %s", ErrMalformedItem, dt.ISO())
			}
			ph, pl = normH, normL
		} else {
			allZeroOHL := po.IsZero() && ph.IsZero() && pl.IsZero()
			if !allZeroOHL {
				normH, normL, ok := normalizeAdjustedOHLC(po, ph, pl, pc)
				if !ok {
					return nil, fmt.Errorf("%w: invalid halted OHLC bounds on %s", ErrMalformedItem, dt.ISO())
				}
				ph, pl = normH, normL
			}
		}
		if prev, dup := seenDates[dt.Int()]; dup {
			if prev.open == po && prev.high == ph && prev.low == pl && prev.close == pc && prev.vol == qv {
				continue
			}
			return nil, fmt.Errorf("%w on %s", ErrConflictingDuplicateBar, dt.ISO())
		}
		seenDates[dt.Int()] = seenFChartRow{
			open:  po,
			high:  ph,
			low:   pl,
			close: pc,
			vol:   qv,
		}
		bars = append(bars, pit.MarketBar{
			Date:        dt,
			Symbol:      symbol,
			Market:      market,
			RawOpen:     po,
			RawHigh:     ph,
			RawLow:      pl,
			RawClose:    pc,
			Volume:      qv,
			IsHalted:    isHalted,
			VerifiedRaw: false,
		})
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].Date.Int() < bars[j].Date.Int() })
	var prevClose fixed.Price
	for i := range bars {
		bars[i].PrevClose = prevClose
		if !bars[i].RawClose.IsZero() {
			prevClose = bars[i].RawClose
		}
	}
	return bars, nil
}
