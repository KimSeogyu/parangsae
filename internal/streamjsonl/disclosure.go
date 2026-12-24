package streamjsonl

import (
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var disclosureParsers = []event.Parser{
	tender.Parser{},
	rights.Parser{},
	buyback.Parser{},
	contract.Parser{},
	ownership.Parser{},
	mezzanine.Parser{},
	governance.Parser{},
}

type disclosureOwner struct {
	symbol string
	family event.Family
}

type factBuilder struct {
	discIdx      *pit.DisclosureIndex
	discOwners   map[string]disclosureOwner
	discChildren map[string][]string
	fundIdx      *pit.FundamentalIndex
	seriesIdx    *pit.SeriesIndex
}

func newFactBuilder() *factBuilder {
	return &factBuilder{
		discIdx:      pit.NewDisclosureIndex(),
		discOwners:   make(map[string]disclosureOwner),
		discChildren: make(map[string][]string),
		fundIdx:      pit.NewFundamentalIndex(),
		seriesIdx:    pit.NewSeriesIndex(),
	}
}

func (b *factBuilder) commit(it *item, seq uint64) (timeline.Fact, error) {
	if it.err != nil {
		return timeline.Fact{}, it.err
	}
	if err := b.index(it); err != nil {
		return timeline.Fact{}, err
	}
	fact := it.fact
	fact.Seq = seq
	return fact, nil
}

func (b *factBuilder) commitWindow(facts []timeline.Fact, window []item) ([]timeline.Fact, error) {
	facts = slices.Grow(facts, len(window))
	for i := range window {
		fact, err := b.commit(&window[i], uint64(len(facts)+1))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", window[i].line, err)
		}
		facts = append(facts, fact)
	}
	return facts, nil
}

func (b *factBuilder) index(it *item) error {
	switch payload := it.fact.Payload.(type) {
	case pit.DisclosureRecord:
		return b.addDisclosure(payload, it.rec.Disclosure.Family)
	case pit.FundamentalRecord:
		return b.fundIdx.Add(payload)
	case pit.SeriesRecord:
		return b.seriesIdx.Add(payload)
	default:
		return nil
	}
}

func (b *factBuilder) addDisclosure(rec pit.DisclosureRecord, family event.Family) error {
	self := disclosureOwner{symbol: rec.StockCode, family: family}
	if parent, exists := b.discOwners[rec.Supersedes]; rec.Supersedes != "" && exists {
		if err := checkOwnerMatch(rec.RceptNo, self, rec.Supersedes, parent); err != nil {
			return err
		}
	}
	for _, childRcept := range b.discChildren[rec.RceptNo] {
		if err := checkOwnerMatch(childRcept, b.discOwners[childRcept], rec.RceptNo, self); err != nil {
			return err
		}
	}
	if err := b.discIdx.Add(rec); err != nil {
		return err
	}
	b.discOwners[rec.RceptNo] = self
	if rec.Supersedes != "" {
		b.discChildren[rec.Supersedes] = append(b.discChildren[rec.Supersedes], rec.RceptNo)
	}
	return nil
}

func validateSupersedesRef(rceptNo, supersedes string) error {
	if supersedes == "" {
		return nil
	}
	if err := opendart.ValidateRceptNo(supersedes); err != nil {
		return err
	}
	if supersedes == rceptNo {
		return fmt.Errorf("%w: self-reference %s", pit.ErrSupersedesCycle, rceptNo)
	}
	if supersedes > rceptNo {
		return fmt.Errorf("disclosure %s supersedes newer rcept_no %s", rceptNo, supersedes)
	}
	return nil
}

func checkOwnerMatch(childRcept string, child disclosureOwner, parentRcept string, parent disclosureOwner) error {
	if child.symbol != parent.symbol {
		return fmt.Errorf("disclosure %s (%s) cannot supersede cross-symbol %s (%s)", childRcept, child.symbol, parentRcept, parent.symbol)
	}
	if child.family != parent.family {
		return fmt.Errorf("disclosure %s (%s) cannot supersede cross-family %s (%s)", childRcept, child.family, parentRcept, parent.family)
	}
	return nil
}

func validateDisclosureTimestamps(rec Record) error {
	d := rec.Disclosure
	if timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
		return fmt.Errorf("disclosure %s event_ts (%d) mismatches date %s", d.RceptNo, rec.EventTs.Micros(), rec.Date.ISO())
	}
	if len(d.RceptNo) != 14 || rec.Date.Compact() != d.RceptNo[:8] {
		return fmt.Errorf("disclosure %s date %s mismatches rcept_no prefix", d.RceptNo, rec.Date.ISO())
	}
	if rec.AvailableTs.Micros() < rec.Date.KSTDayStartMicros() {
		return fmt.Errorf("disclosure %s available_ts (%d) precedes date %s", d.RceptNo, rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	return nil
}

func validateDisclosureHeader(rec Record) error {
	d := rec.Disclosure
	if d == nil || rec.payloadCount() != 1 {
		return fmt.Errorf("kind \"disclosure\" requires only disclosure payload")
	}
	if rec.Market != "" {
		if _, err := instrument.ParseMarket(rec.Market); err != nil {
			return err
		}
	}
	if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
		return err
	}
	if err := opendart.ValidateRceptNo(d.RceptNo); err != nil {
		return err
	}
	if err := validateDisclosureTimestamps(rec); err != nil {
		return err
	}
	if d.CorpCode != "" {
		if err := opendart.ValidateCorpCode(d.CorpCode); err != nil {
			return err
		}
	}
	if err := validateSupersedesRef(d.RceptNo, d.Supersedes); err != nil {
		return err
	}
	if strings.TrimSpace(d.ReportName) == "" {
		return fmt.Errorf("disclosure %s: empty report_name", d.RceptNo)
	}
	if strings.TrimSpace(d.PlainText) == "" {
		return fmt.Errorf("disclosure %s: empty plain_text", d.RceptNo)
	}
	return nil
}

func findDisclosureParser(family event.Family) event.Parser {
	for _, p := range disclosureParsers {
		if p.Family() == family {
			return p
		}
	}
	return nil
}

func checkDisclosureRecord(rec Record) (event.Parser, error) {
	if err := validateDisclosureHeader(rec); err != nil {
		return nil, err
	}
	d := rec.Disclosure
	parser := findDisclosureParser(d.Family)
	if parser == nil {
		return nil, fmt.Errorf("disclosure %s: unsupported family %q", d.RceptNo, d.Family)
	}
	if !parser.Matches(d.ReportName) {
		return nil, fmt.Errorf("disclosure %s: report_name %q does not match %s family", d.RceptNo, d.ReportName, d.Family)
	}
	return parser, nil
}

func parseDisclosure(rec Record, parser event.Parser) (timeline.Fact, error) {
	d := rec.Disclosure
	parsed, err := parser.Parse(event.DisclosureInput{
		RceptNo: d.RceptNo, RceptDt: rec.Date.ISO(), StockCode: rec.Symbol,
		CorpName: d.CorpName, ReportName: d.ReportName, PlainText: d.PlainText,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := rejectMalformedTender(parsed.Detail); err != nil {
		return timeline.Fact{}, err
	}
	effSupersedes := d.Supersedes
	if effSupersedes == "" && parsed.Supersedes != "" {
		if err := validateSupersedesRef(d.RceptNo, parsed.Supersedes); err != nil {
			return timeline.Fact{}, err
		}
		effSupersedes = parsed.Supersedes
	}
	discRec := pit.DisclosureRecord{
		RceptNo: d.RceptNo, Supersedes: effSupersedes, StockCode: rec.Symbol,
		ReportName: d.ReportName, EventTs: rec.EventTs, AvailableTs: rec.AvailableTs, Payload: parsed.StreamPayload(),
	}
	return timeline.Fact{TS: rec.timestamps(), Symbol: rec.Symbol, Kind: timeline.FactDisclosure, Payload: discRec}, nil
}

func isMalformedTenderOffer(doc tender.OfferDoc) bool {
	return !doc.IsShareSwap && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.StartDate.IsZero() && doc.Condition == tender.ConditionUnknown
}

func isMalformedTenderResult(doc tender.ResultDoc) bool {
	return !doc.WasCancelled && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.TenderedShares.IsZero() && doc.BoughtShares.IsZero()
}

func rejectMalformedTender(detail any) error {
	switch doc := detail.(type) {
	case tender.OfferDoc:
		if isMalformedTenderOffer(doc) {
			return fmt.Errorf("malformed tender offer disclosure %s", doc.RceptNo)
		}
	case tender.ResultDoc:
		if isMalformedTenderResult(doc) {
			return fmt.Errorf("malformed tender result disclosure %s", doc.RceptNo)
		}
	}
	return nil
}

func DisclosureFamily(reportName string) (event.Family, bool) {
	for _, p := range disclosureParsers {
		if p.Matches(reportName) {
			return p.Family(), true
		}
	}
	return "", false
}
