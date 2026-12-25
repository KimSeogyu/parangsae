package codec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	SubKindTenderOffer  uint16 = 1
	SubKindRights       uint16 = 2
	SubKindBuyback      uint16 = 3
	SubKindMezzanine    uint16 = 4
	SubKindOwnership    uint16 = 5
	SubKindContract     uint16 = 6
	SubKindGovernance   uint16 = 7
	SubKindAdmin        uint16 = 8
	SubKindTenderResult uint16 = 9
	SubKindQuarantined  uint16 = 10
)

var (
	ErrUnsupportedDisclosureFamily = errors.New("codec: unsupported disclosure family")
	ErrInvalidDisclosure           = errors.New("codec: invalid disclosure")
	ErrInvalidSupersedesChain      = errors.New("codec: invalid supersedes chain")
)

func disclosureParsers() []event.Parser {
	return []event.Parser{
		tender.Parser{},
		rights.Parser{},
		buyback.Parser{},
		contract.Parser{},
		ownership.Parser{},
		mezzanine.Parser{},
		governance.Parser{},
	}
}

func DisclosureFamily(reportName string) (event.Family, bool) {
	for _, p := range disclosureParsers() {
		if p.Matches(reportName) {
			return p.Family(), true
		}
	}
	return "", false
}

func ParseDisclosure(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	for _, p := range disclosureParsers() {
		if !p.Matches(in.ReportName) {
			continue
		}
		parsed, err := p.Parse(in)
		if err != nil {
			return event.ParsedDisclosure{}, err
		}
		if err := rejectMalformedTender(parsed.Detail); err != nil {
			return event.ParsedDisclosure{}, err
		}
		return parsed, nil
	}
	return event.ParsedDisclosure{}, fmt.Errorf("%w: %q", ErrUnsupportedDisclosureFamily, in.ReportName)
}

func isMalformedTenderOffer(doc tender.OfferDoc) bool {
	return !doc.IsShareSwap && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.StartDate.IsZero() && doc.Condition == tender.ConditionUnknown
}

func isMalformedTenderResult(doc tender.ResultDoc) bool {
	return !doc.WasCancelled && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.TenderedShares.IsZero() && doc.BoughtShares.IsZero()
}

func rejectMalformedTender(detail event.DisclosureDetail) error {
	switch doc := detail.(type) {
	case tender.OfferDoc:
		if isMalformedTenderOffer(doc) {
			return fmt.Errorf("%w: malformed tender offer disclosure %s", ErrInvalidDisclosure, doc.RceptNo)
		}
	case tender.ResultDoc:
		if isMalformedTenderResult(doc) {
			return fmt.Errorf("%w: malformed tender result disclosure %s", ErrInvalidDisclosure, doc.RceptNo)
		}
	}
	return nil
}

func ToDisclosureFact(d event.ParsedDisclosure, key uint32, cal spec.Calendar, seq uint64) (timeline.Fact, error) {
	if cal == nil || d.EventDate.IsZero() || strings.TrimSpace(d.RceptNo) == "" || d.AvailableTs < 0 {
		return timeline.Fact{}, fmt.Errorf("%w: invalid disclosure metadata", ErrInvalidDisclosure)
	}
	closeUs := cal.SessionCloseMicros(d.EventDate)
	if closeUs <= 0 {
		return timeline.Fact{}, fmt.Errorf("%w: non-positive session close", ErrInvalidDisclosure)
	}
	avTs := d.AvailableTs
	if avTs == 0 {
		avTs = closeUs
	}
	evTs := min(closeUs, avTs)
	subKind, rawJSON, err := EncodeDisclosure(d.StreamPayload())
	if err != nil {
		return timeline.Fact{}, err
	}
	ts := timeline.Timestamps{SourceEvent: evTs, SourceAvailable: avTs, LocalReceived: avTs, IngestSeq: seq}
	meta := timeline.DisclosureMeta{RceptNo: d.RceptNo, Supersedes: d.Supersedes, SubKind: subKind}
	return timeline.NewDisclosureFact(ts, key, meta, rawJSON), nil
}

func ValidateSupersedesChain(docs []event.ParsedDisclosure) error {
	byRcept := make(map[string]event.ParsedDisclosure, len(docs))
	for _, d := range docs {
		rceptNo := strings.TrimSpace(d.RceptNo)
		if rceptNo == "" {
			return fmt.Errorf("%w: empty rcept_no", ErrInvalidSupersedesChain)
		}
		if _, dup := byRcept[rceptNo]; dup {
			return fmt.Errorf("%w: duplicate rcept_no %s", ErrInvalidSupersedesChain, rceptNo)
		}
		if err := validateSupersedesOrder(rceptNo, strings.TrimSpace(d.Supersedes)); err != nil {
			return err
		}
		byRcept[rceptNo] = d
	}
	for _, d := range docs {
		if err := validateDocAncestors(d, byRcept); err != nil {
			return err
		}
	}
	return nil
}

func validateSupersedesOrder(rceptNo, sup string) error {
	if sup == "" {
		return nil
	}
	if sup == rceptNo {
		return fmt.Errorf("%w: self-reference %s", ErrInvalidSupersedesChain, rceptNo)
	}
	if sup > rceptNo {
		return fmt.Errorf("%w: %s supersedes newer %s", ErrInvalidSupersedesChain, rceptNo, sup)
	}
	return nil
}

func validateDocAncestors(d event.ParsedDisclosure, byRcept map[string]event.ParsedDisclosure) error {
	cur := strings.TrimSpace(d.Supersedes)
	if cur == "" {
		return nil
	}
	visited := make(map[string]bool)
	child := d
	for cur != "" {
		if cur == strings.TrimSpace(d.RceptNo) || visited[cur] {
			return fmt.Errorf("%w: cycle at %s", ErrInvalidSupersedesChain, d.RceptNo)
		}
		visited[cur] = true
		parent, ok := byRcept[cur]
		if !ok {
			break
		}
		if err := validateParentCompat(child, parent); err != nil {
			return err
		}
		child = parent
		cur = strings.TrimSpace(parent.Supersedes)
	}
	return nil
}

func validateParentCompat(child, parent event.ParsedDisclosure) error {
	if child.StockCode != "" && parent.StockCode != "" && child.StockCode != parent.StockCode {
		return fmt.Errorf("%w: cross-symbol %s (%s) -> %s (%s)", ErrInvalidSupersedesChain, child.RceptNo, child.StockCode, parent.RceptNo, parent.StockCode)
	}
	if child.Family != "" && parent.Family != "" && child.Family != parent.Family {
		return fmt.Errorf("%w: cross-family %s (%s) -> %s (%s)", ErrInvalidSupersedesChain, child.RceptNo, child.Family, parent.RceptNo, parent.Family)
	}
	if child.AvailableTs > 0 && parent.AvailableTs > 0 && child.AvailableTs < parent.AvailableTs {
		return fmt.Errorf("%w: acausal timestamp %s -> %s", ErrInvalidSupersedesChain, child.RceptNo, parent.RceptNo)
	}
	if child.AvailableTs == 0 && parent.AvailableTs == 0 && !child.EventDate.IsZero() && !parent.EventDate.IsZero() && child.EventDate.Before(parent.EventDate) {
		return fmt.Errorf("%w: acausal event date %s -> %s", ErrInvalidSupersedesChain, child.RceptNo, parent.RceptNo)
	}
	return nil
}

func EncodeDisclosure(detail event.DisclosureDetail) (uint16, []byte, error) {
	if detail == nil {
		return 0, nil, fmt.Errorf("%w: nil detail", ErrUnsupportedDisclosureFamily)
	}
	subKind, err := subKindForDetail(detail)
	if err != nil {
		return 0, nil, err
	}
	if detail.DisclosureFamily() == event.FamilyAdmin {
		return 0, nil, fmt.Errorf("%w: admin", ErrUnsupportedDisclosureFamily)
	}
	rawJSON, err := json.Marshal(detail)
	if err != nil {
		return 0, nil, err
	}
	return subKind, rawJSON, nil
}

func subKindForDetail(detail event.DisclosureDetail) (uint16, error) {
	if subKind, ok := subKindPrimary(detail); ok {
		return subKind, nil
	}
	if subKind, ok := subKindSecondary(detail); ok {
		return subKind, nil
	}
	return 0, fmt.Errorf("%w: %T", ErrUnsupportedDisclosureFamily, detail)
}

func subKindPrimary(detail event.DisclosureDetail) (uint16, bool) {
	switch d := detail.(type) {
	case tender.OfferDoc:
		return SubKindTenderOffer, true
	case *tender.OfferDoc:
		return SubKindTenderOffer, d != nil
	case tender.ResultDoc:
		return SubKindTenderResult, true
	case *tender.ResultDoc:
		return SubKindTenderResult, d != nil
	case rights.RightsOfferingDoc:
		return SubKindRights, true
	case *rights.RightsOfferingDoc:
		return SubKindRights, d != nil
	case buyback.Doc:
		return SubKindBuyback, true
	case *buyback.Doc:
		return SubKindBuyback, d != nil
	default:
		return 0, false
	}
}

func subKindSecondary(detail event.DisclosureDetail) (uint16, bool) {
	switch d := detail.(type) {
	case mezzanine.Doc:
		return SubKindMezzanine, true
	case *mezzanine.Doc:
		return SubKindMezzanine, d != nil
	case ownership.Doc:
		return SubKindOwnership, true
	case *ownership.Doc:
		return SubKindOwnership, d != nil
	case contract.Doc:
		return SubKindContract, true
	case *contract.Doc:
		return SubKindContract, d != nil
	case governance.Doc:
		return SubKindGovernance, true
	case *governance.Doc:
		return SubKindGovernance, d != nil
	case event.QuarantinedDisclosure:
		return SubKindQuarantined, true
	case *event.QuarantinedDisclosure:
		return SubKindQuarantined, d != nil
	default:
		return 0, false
	}
}

func DecodeDisclosure(meta timeline.DisclosureMeta, rawJSON []byte) (event.DisclosureDetail, error) {
	decoders := [SubKindQuarantined + 1]func([]byte) (event.DisclosureDetail, error){
		SubKindTenderOffer:  decodeStrictDetail[tender.OfferDoc],
		SubKindRights:       decodeStrictDetail[rights.RightsOfferingDoc],
		SubKindBuyback:      decodeStrictDetail[buyback.Doc],
		SubKindMezzanine:    decodeStrictDetail[mezzanine.Doc],
		SubKindOwnership:    decodeStrictDetail[ownership.Doc],
		SubKindContract:     decodeStrictDetail[contract.Doc],
		SubKindGovernance:   decodeStrictDetail[governance.Doc],
		SubKindTenderResult: decodeStrictDetail[tender.ResultDoc],
		SubKindQuarantined:  decodeStrictDetail[event.QuarantinedDisclosure],
	}
	if int(meta.SubKind) >= len(decoders) || decoders[meta.SubKind] == nil {
		return nil, fmt.Errorf("%w: sub_kind %d", ErrUnsupportedDisclosureFamily, meta.SubKind)
	}
	return decoders[meta.SubKind](rawJSON)
}

func decodeStrictDetail[T event.DisclosureDetail](rawJSON []byte) (event.DisclosureDetail, error) {
	var doc T
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing JSON data", ErrInvalidDisclosure)
	}
	return doc, nil
}
