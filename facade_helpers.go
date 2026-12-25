package parangsae

import (
	"bytes"
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type rebalanceInstrumentMeta struct {
	lotStep    fixed.Int128
	reserveBps fixed.Bps
	defaultTIF string
}

type rebalanceMetaView interface {
	rebalanceMeta(id InstrumentID) (rebalanceInstrumentMeta, bool)
}

// RebalanceWeights computes sell-first market intents to reach target portfolio weights.
func RebalanceWeights(view PortfolioView, realm Realm, quoteAsset string, weights map[InstrumentID]float64) ([]Intent, error) {
	if view == nil || strings.TrimSpace(quoteAsset) == "" {
		return nil, errors.New("parangsae: portfolio view and quote asset required")
	}
	if _, err := toSpecRealm(realm); err != nil {
		return nil, err
	}
	if err := validateTargetWeights(weights); err != nil {
		return nil, err
	}
	eqStr, err1 := view.Equity(realm, quoteAsset)
	eq, err2 := fixed.ParseInt128(eqStr)
	remCash, err3 := fixed.ParseInt128(view.Cash(realm, quoteAsset))
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	return buildRebalanceIntents(rebalanceCtx{view, realm, eq, remCash, weights})
}

type rebalanceCtx struct {
	view            PortfolioView
	realm           Realm
	equity, remCash fixed.Int128
	weights         map[InstrumentID]float64
}

type rebalanceStep struct {
	id                InstrumentID
	weight            float64
	targetQty, curQty fixed.Int128
	markPx            fixed.Int128
	meta              rebalanceInstrumentMeta
}

func buildRebalanceIntents(ctx rebalanceCtx) ([]Intent, error) {
	seen := map[InstrumentID]bool{}
	for id := range ctx.weights {
		seen[id] = true
	}
	for _, id := range ctx.view.HeldInstruments(ctx.realm) {
		seen[id] = true
	}
	var ids []InstrumentID
	for id := range seen {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b InstrumentID) int { return strings.Compare(toSpecID(a).String(), toSpecID(b).String()) })
	var sells, buys []Intent
	for _, id := range ids {
		in, nextCash, err := stepRebalanceInstrument(&ctx, id)
		if err != nil {
			return nil, err
		}
		ctx.remCash = nextCash
		if in != nil && in.Side == "sell" {
			sells = append(sells, *in)
		} else if in != nil {
			buys = append(buys, *in)
		}
	}
	return append(sells, buys...), nil
}

func stepRebalanceInstrument(ctx *rebalanceCtx, id InstrumentID) (*Intent, fixed.Int128, error) {
	markStr, hasMark := ctx.view.MarkPrice(id)
	markPx, err := fixed.ParseInt128(markStr)
	if !hasMark || err != nil || markPx.Sign() <= 0 {
		return nil, ctx.remCash, nil
	}
	curQty, _ := fixed.ParseInt128(ctx.view.PositionQty(ctx.realm, id))
	meta := rebalanceInstrumentMeta{fixed.ScaleInt128, fixed.MustBps(100), "day"}
	if mv, ok := ctx.view.(rebalanceMetaView); ok {
		if found, okMeta := mv.rebalanceMeta(id); okMeta {
			meta = found
		}
	}
	targetQty, err := computeTargetQty(ctx.equity, markPx, ctx.weights[id], meta.lotStep)
	if err != nil {
		return nil, ctx.remCash, err
	}
	step := rebalanceStep{id, ctx.weights[id], targetQty, curQty, markPx, meta}
	if targetQty.Cmp(curQty) < 0 {
		return buildRebalanceSell(ctx.realm, step), ctx.remCash, nil
	}
	if targetQty.Cmp(curQty) > 0 && ctx.remCash.Sign() > 0 {
		in, nextCash := buildRebalanceBuy(ctx.realm, ctx.remCash, step)
		return in, nextCash, nil
	}
	return nil, ctx.remCash, nil
}

func buildRebalanceSell(realm Realm, s rebalanceStep) *Intent {
	sellQty, _ := s.curQty.Sub(s.targetQty)
	if sellQty = floorLotStep(sellQty, s.meta.lotStep); sellQty.Sign() > 0 {
		return &Intent{Action: "submit", Realm: realm, InstrumentID: s.id, Side: "sell", OrderType: "market", TIF: s.meta.defaultTIF, Qty: sellQty.String()}
	}
	return nil
}

func buildRebalanceBuy(realm Realm, remCash fixed.Int128, s rebalanceStep) (*Intent, fixed.Int128) {
	rawBuy, _ := s.targetQty.Sub(s.curQty)
	buyQty := floorLotStep(rawBuy, s.meta.lotStep)
	unitRes, _ := s.markPx.FeeCeil(s.meta.reserveBps)
	unitCost, _ := s.markPx.Add(unitRes)
	if buyQty.Sign() <= 0 || unitCost.Sign() <= 0 {
		return nil, remCash
	}
	maxAfford, _ := remCash.MulDivFloor(fixed.ScaleInt128, unitCost)
	if clamped := floorLotStep(maxAfford, s.meta.lotStep); clamped.Cmp(buyQty) < 0 {
		buyQty = clamped
	}
	if buyQty.Sign() <= 0 {
		return nil, remCash
	}
	spent, _ := buyQty.MulDivCeil(unitCost, fixed.ScaleInt128)
	nextCash, _ := remCash.Sub(spent)
	if nextCash.Sign() < 0 {
		nextCash = fixed.Int128{}
	}
	return &Intent{Action: "submit", Realm: realm, InstrumentID: s.id, Side: "buy", OrderType: "market", TIF: s.meta.defaultTIF, Qty: buyQty.String()}, nextCash
}

// LoadOHLCVCSV parses UTF-8 OHLCV CSV rows into canonically sorted FactBar values.
func LoadOHLCVCSV(r io.Reader, id InstrumentID, specDir string) ([]Fact, error) {
	if r == nil || id.VenueID == "" || !spec.MarketType(id.MarketType).Valid() || (id.NativeSymbol != "" && toSpecID(id).Validate() != nil) {
		return nil, errors.New("parangsae: valid reader, VenueID, and MarketType required")
	}
	reg, err := loadRegistry(specDir)
	if err != nil {
		return nil, err
	}
	v, err := reg.Venue(spec.VenueID(id.VenueID))
	if err != nil {
		return nil, err
	}
	cal, err := spec.CalendarByName(v.ExecutionCalendar)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(raw) {
		return nil, errors.New("parangsae: csv input must be valid UTF-8")
	}
	return parseAndSortCSVBars(bytes.NewReader(raw), id, cal)
}

func parseAndSortCSVBars(r io.Reader, baseID InstrumentID, cal spec.Calendar) ([]Fact, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	hdr, err := cr.Read()
	if err != nil {
		return nil, err
	}
	cols := make(map[string]int, len(hdr))
	for i, h := range hdr {
		cols[strings.ToLower(strings.TrimSpace(h))] = i
	}
	for _, req := range []string{"date", "open", "high", "low", "close", "volume"} {
		if _, ok := cols[req]; !ok {
			return nil, fmt.Errorf("parangsae: csv missing column %q", req)
		}
	}
	if _, ok := cols["symbol"]; baseID.NativeSymbol == "" && !ok {
		return nil, errors.New("parangsae: csv missing symbol column")
	}
	return readCSVBarRecords(cr, cols, baseID, cal)
}

type csvParsedRow struct {
	fact Fact
	id   string
	av   int64
}

func readCSVBarRecords(cr *csv.Reader, cols map[string]int, baseID InstrumentID, cal spec.Calendar) ([]Fact, error) {
	var rows []csvParsedRow
	for rec, err := cr.Read(); err != io.EOF; rec, err = cr.Read() {
		if err != nil {
			return nil, err
		}
		if len(strings.TrimSpace(strings.Join(rec, ""))) == 0 {
			continue
		}
		f, keep, rowErr := parseCSVBarRow(rec, cols, baseID, cal)
		if rowErr != nil {
			return nil, rowErr
		}
		if keep {
			rows = append(rows, csvParsedRow{f, toSpecID(f.id).String(), f.raw.TS.SourceAvailable})
		}
	}
	return finalizeCSVParsedRows(rows)
}

func finalizeCSVParsedRows(rows []csvParsedRow) ([]Fact, error) {
	if len(rows) == 0 {
		return nil, errors.New("parangsae: csv contains no matching OHLCV rows")
	}
	slices.SortFunc(rows, func(a, b csvParsedRow) int { return cmp.Or(cmp.Compare(a.av, b.av), strings.Compare(a.id, b.id)) })
	out, prevByID := make([]Fact, len(rows)), map[string]string{}
	for i, r := range rows {
		if i > 0 && rows[i-1].av == r.av && rows[i-1].id == r.id {
			return nil, fmt.Errorf("parangsae: duplicate csv row for %s at %d", r.id, r.av)
		}
		out[i], prevByID[r.id] = fillRowPrevClose(r, prevByID[r.id])
	}
	return out, nil
}

func fillRowPrevClose(r csvParsedRow, prev string) (Fact, string) {
	b, _ := r.fact.Bar()
	if (b.PrevClose == "" || b.PrevClose == "0") && prev != "" {
		f, _ := NewBarFact(BarInput{r.av, r.fact.id, b.Open, b.High, b.Low, b.Close, b.Volume, prev, true})
		return f, b.Close
	}
	return r.fact, b.Close
}

func parseCSVBarRow(rec []string, cols map[string]int, baseID InstrumentID, cal spec.Calendar) (Fact, bool, error) {
	for _, idx := range cols {
		if idx >= len(rec) {
			return Fact{}, false, errors.New("parangsae: short csv row")
		}
	}
	sym := baseID.NativeSymbol
	if sc, ok := cols["symbol"]; ok {
		if cell := strings.TrimSpace(rec[sc]); sym == "" {
			sym = cell
		} else if cell != "" && cell != sym {
			return Fact{}, false, nil
		}
	}
	availUs, err := parseCSVTimestamp(rec[cols["date"]], cal)
	if err != nil {
		return Fact{}, false, err
	}
	prev := ""
	if pc, ok := cols["prev_close"]; ok {
		prev = strings.TrimSpace(rec[pc])
	}
	f, err := NewBarFact(BarInput{
		AvailUs: availUs, ID: InstrumentID{baseID.VenueID, baseID.MarketType, sym},
		Open: strings.TrimSpace(rec[cols["open"]]), High: strings.TrimSpace(rec[cols["high"]]),
		Low: strings.TrimSpace(rec[cols["low"]]), Close: strings.TrimSpace(rec[cols["close"]]),
		Volume: strings.TrimSpace(rec[cols["volume"]]), PrevClose: prev, VerifiedRaw: true,
	})
	return f, err == nil, err
}

func parseCSVTimestamp(raw string, cal spec.Calendar) (int64, error) {
	s := strings.TrimSpace(raw)
	if d, err := timeline.ParseDate(s); err == nil {
		if us := cal.SessionCloseMicros(d); us > 0 {
			return us, nil
		}
		return 0, timeline.ErrInvalidDate
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, fmt.Errorf("parangsae: invalid csv date %q: %w", raw, err)
	}
	return t.UTC().UnixMicro(), nil
}
