package court

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"parangsae/internal/engine"
	"parangsae/internal/eval"
	"parangsae/internal/event"
	"parangsae/internal/event/buyback"
	"parangsae/internal/event/contract"
	"parangsae/internal/event/governance"
	"parangsae/internal/event/mezzanine"
	"parangsae/internal/event/ownership"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type Status string

const (
	StatusProvenValid Status = "PROVEN_VALID"
	StatusRefuted     Status = "REFUTED"
)

const MinDeflatedSharpeProb = 0.95

var (
	ErrMissingHoldoutStart = errors.New("court: HoldoutStart date required")
	ErrNonFiniteMetric     = errors.New("court: non-finite float in verdict appendix")
	ErrMissingTrialLog     = errors.New("court: TrialLogPath required to unlock holdout")
	ErrMissingHypothesis   = errors.New("court: HypothesisID required when TrialLogPath is set")
	ErrMissingStream       = errors.New("court: Stream required")
	ErrMissingStrategy     = errors.New("court: StrategyFactory required")
)

type Proposition struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample,omitempty"`
}

type HoldoutMetrics struct {
	Evaluated        bool               `json:"evaluated"`
	NetExcessTicks   int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks int64              `json:"final_equity_ticks"`
	Appendix         eval.AppendixStats `json:"appendix"`
}

type Verdict struct {
	Status            Status             `json:"status"`
	StrategyName      string             `json:"strategy_name"`
	HypothesisID      string             `json:"hypothesis_id"`
	PreregSHA256      string             `json:"prereg_sha256"`
	CumulativeTrialsM int                `json:"cumulative_trials_m"`
	Propositions      [4]Proposition     `json:"propositions"`
	NetExcessTicks    int64              `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64              `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64              `json:"final_equity_ticks"`
	Appendix          eval.AppendixStats `json:"appendix"`
	Holdout           *HoldoutMetrics    `json:"holdout,omitempty"`
}

type TrialRequest struct {
	HypothesisID      string
	PreregSHA256      string
	DataSHA256        string
	HoldoutSHA256     string
	CumulativeTrialsM int
	MaxTrialsM        int
	TrialLogPath      string
	Date              string
	Stream            *timeline.Stream
	StrategyFactory   func() engine.Strategy
	Config            engine.RunConfig
	UnlockHoldout     bool
	HoldoutStream     *timeline.Stream
}

func isFiniteFloat(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}

func appendixFinite(a eval.AppendixStats) bool {
	return isFiniteFloat(a.WinRate) &&
		isFiniteFloat(a.AnnualSharpe) &&
		isFiniteFloat(a.MaxDrawdown) &&
		isFiniteFloat(a.DSR) &&
		isFiniteFloat(a.PnLHHI)
}

func MarshalVerdictJSON(v Verdict) ([]byte, error) {
	if !appendixFinite(v.Appendix) {
		return nil, ErrNonFiniteMetric
	}
	if v.Holdout != nil && !appendixFinite(v.Holdout.Appendix) {
		return nil, ErrNonFiniteMetric
	}
	return json.MarshalIndent(v, "", "  ")
}

type holdoutPrecheck struct {
	ok             bool
	summary        string
	counterexample string
}

func extractFactDocIDs(f timeline.Fact) []string {
	var ids []string
	addID := func(s string) {
		if t := strings.TrimSpace(s); t != "" {
			ids = append(ids, t)
		}
	}
	switch p := f.Payload.(type) {
	case pit.DisclosureRecord:
		addID(p.RceptNo)
		addID(p.Supersedes)
		if pd, ok := p.Payload.(event.ParsedDisclosure); ok {
			addID(pd.RceptNo)
			addID(pd.Supersedes)
		} else if pd, ok := p.Payload.(*event.ParsedDisclosure); ok && pd != nil {
			addID(pd.RceptNo)
			addID(pd.Supersedes)
		}
	case *pit.DisclosureRecord:
		if p != nil {
			fCopy := f
			fCopy.Payload = *p
			return extractFactDocIDs(fCopy)
		}
	case event.ParsedDisclosure:
		addID(p.RceptNo)
		addID(p.Supersedes)
	case *event.ParsedDisclosure:
		if p != nil {
			addID(p.RceptNo)
			addID(p.Supersedes)
		}
	case pit.FundamentalRecord:
		addID(p.FilingID)
	case *pit.FundamentalRecord:
		if p != nil {
			addID(p.FilingID)
		}
	}
	return ids
}

func collectDisclosureRcepts(s *timeline.Stream) map[string]bool {
	if s == nil || s.Len() == 0 {
		return nil
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return nil
	}
	out := make(map[string]bool)
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if f.Kind == timeline.FactDisclosure || f.Kind == timeline.FactFundamental {
			for _, id := range extractFactDocIDs(f) {
				out[id] = true
			}
		}
	}
	return out
}

func firstOverlappingDisclosureRcept(s *timeline.Stream, seen map[string]bool) string {
	if s == nil || s.Len() == 0 || len(seen) == 0 {
		return ""
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return ""
	}
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if f.Kind == timeline.FactDisclosure || f.Kind == timeline.FactFundamental {
			for _, id := range extractFactDocIDs(f) {
				if seen[id] {
					return id
				}
			}
		}
	}
	return ""
}

func prevalidateHoldout(req TrialRequest, devStream *timeline.Stream) holdoutPrecheck {
	if req.Config.HoldoutStart.IsZero() {
		return holdoutPrecheck{
			summary:        "HoldoutStart date required",
			counterexample: "HoldoutStart is zero",
		}
	}
	if strings.TrimSpace(req.PreregSHA256) == "" {
		return holdoutPrecheck{
			summary:        "missing preregistration sha256",
			counterexample: "prereg_sha256 is empty",
		}
	}
	if strings.TrimSpace(req.HypothesisID) == "" {
		return holdoutPrecheck{
			summary:        "missing hypothesis id",
			counterexample: "hypothesis_id is empty",
		}
	}
	if req.HoldoutStream == nil {
		return holdoutPrecheck{
			summary:        "missing holdout stream",
			counterexample: "holdout_stream is nil",
		}
	}
	lastAv, ok := req.HoldoutStream.LastAvailable()
	if !ok || req.HoldoutStream.Len() == 0 {
		return holdoutPrecheck{
			summary:        "holdout stream empty or contains pre-holdout facts < HoldoutStart 00:00 KST",
			counterexample: "holdout stream has 0 facts",
		}
	}
	cur := req.HoldoutStream.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		if valid, reason := engine.IsValidHoldoutFact(cf.Value(), req.Config.HoldoutStart); !valid {
			return holdoutPrecheck{
				summary:        "holdout stream empty or contains pre-holdout facts < HoldoutStart 00:00 KST",
				counterexample: reason,
			}
		}
	}
	devRcepts := collectDisclosureRcepts(devStream)
	if dup := firstOverlappingDisclosureRcept(req.HoldoutStream, devRcepts); dup != "" {
		return holdoutPrecheck{
			summary:        "holdout stream shares disclosure RceptNo with dev window",
			counterexample: fmt.Sprintf("overlapping rcept_no=%s across dev and holdout", dup),
		}
	}
	return holdoutPrecheck{ok: true}
}

const streamDigestNotePrefix = "stream_sha256="

func hashUint64(h hash.Hash, v uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	_, _ = h.Write(b[:])
}

func hashInt64(h hash.Hash, v int64) {
	hashUint64(h, uint64(v))
}

func hashBool(h hash.Hash, v bool) {
	if v {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}
}

func hashStr(h hash.Hash, s string) {
	hashUint64(h, uint64(len(s)))
	_, _ = h.Write([]byte(s))
}

func hashFactPayload(h hash.Hash, payload any) {
	switch p := payload.(type) {
	case nil:
		hashStr(h, "nil")
	case pit.MarketBar:
		hashStr(h, "bar")
		hashStr(h, p.Date.ISO())
		hashStr(h, p.Symbol)
		hashInt64(h, int64(p.Market))
		hashInt64(h, p.RawOpen.Ticks())
		hashInt64(h, p.RawHigh.Ticks())
		hashInt64(h, p.RawLow.Ticks())
		hashInt64(h, p.RawClose.Ticks())
		hashInt64(h, p.PrevClose.Ticks())
		hashInt64(h, p.Volume.Ticks())
		hashBool(h, p.IsHalted)
		hashBool(h, p.IsDelisted)
		hashBool(h, p.VerifiedRaw)
		hashInt64(h, int64(p.Interval))
		hashInt64(h, int64(p.Session))
		hashInt64(h, int64(p.BarStartUs))
		hashBool(h, p.IsVITriggered)
	case ledger.CorpAction:
		hashStr(h, "corp_action")
		hashStr(h, p.Date.ISO())
		hashStr(h, p.Symbol)
		hashInt64(h, int64(p.Kind))
		hashInt64(h, p.Num)
		hashInt64(h, p.Den)
		hashInt64(h, p.CashPerShare.Ticks())
		hashStr(h, p.EntitlementSymbol)
		hashInt64(h, int64(p.Market))
		hashInt64(h, p.TaxBps.Int64())
	case pit.DisclosureRecord:
		hashStr(h, "disclosure_record")
		hashStr(h, p.RceptNo)
		hashStr(h, p.Supersedes)
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashInt64(h, int64(p.EventTs.Micros()))
		hashInt64(h, int64(p.AvailableTs.Micros()))
		hashFactPayload(h, p.Payload)
	case event.ParsedDisclosure:
		hashStr(h, "parsed_disclosure")
		hashStr(h, string(p.Family))
		hashStr(h, p.RceptNo)
		hashStr(h, p.Supersedes)
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashStr(h, p.EventDate.ISO())
		hashInt64(h, int64(p.AvailableTs.Micros()))
		hashFactPayload(h, p.Detail)
	case tender.OfferDoc:
		hashStr(h, "tender_offer")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.CorpName)
		hashStr(h, p.ReportName)
		hashBool(h, p.IsCash)
		hashBool(h, p.IsShareSwap)
		hashBool(h, p.IsPreferred)
		hashInt64(h, p.OfferPrice.Ticks())
		hashInt64(h, p.TargetShares.Ticks())
		hashInt64(h, p.TargetPctBps.Int64())
		hashStr(h, string(p.Condition))
		hashStr(h, p.StartDate.ISO())
		hashStr(h, p.EndDate.ISO())
		hashStr(h, p.SettleDate.ISO())
		hashBool(h, p.IsAmendment)
	case tender.ResultDoc:
		hashStr(h, "tender_result")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.CorpName)
		hashStr(h, p.ReportName)
		hashInt64(h, p.OfferPrice.Ticks())
		hashInt64(h, p.TargetShares.Ticks())
		hashInt64(h, p.TenderedShares.Ticks())
		hashInt64(h, p.BoughtShares.Ticks())
		hashBool(h, p.WasCancelled)
		hashBool(h, p.IsAmendment)
	case rights.RightsOfferingDoc:
		hashStr(h, "rights_offering")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.CorpName)
		hashStr(h, p.ReportName)
		hashStr(h, string(p.Method))
		hashInt64(h, p.NewShares.Ticks())
		hashInt64(h, p.IssuePrice.Ticks())
		hashStr(h, p.RecordDate.ISO())
		hashStr(h, p.ExRightsDate.ISO())
		hashInt64(h, p.AllotRatioTicks)
		hashInt64(h, p.DiscountBps.Int64())
		hashBool(h, p.IsPreferred)
		hashBool(h, p.IsAmendment)
		hashBool(h, p.IsWithdrawn)
	case *pit.MarketBar:
		if p == nil {
			hashStr(h, "nil_bar")
			return
		}
		hashFactPayload(h, *p)
	case *ledger.CorpAction:
		if p == nil {
			hashStr(h, "nil_corp_action")
			return
		}
		hashFactPayload(h, *p)
	case *pit.DisclosureRecord:
		if p == nil {
			hashStr(h, "nil_disclosure_record")
			return
		}
		hashFactPayload(h, *p)
	case *event.ParsedDisclosure:
		if p == nil {
			hashStr(h, "nil_parsed_disclosure")
			return
		}
		hashFactPayload(h, *p)
	case *tender.OfferDoc:
		if p == nil {
			hashStr(h, "nil_tender_offer")
			return
		}
		hashFactPayload(h, *p)
	case *tender.ResultDoc:
		if p == nil {
			hashStr(h, "nil_tender_result")
			return
		}
		hashFactPayload(h, *p)
	case *rights.RightsOfferingDoc:
		if p == nil {
			hashStr(h, "nil_rights_offering")
			return
		}
		hashFactPayload(h, *p)
	case pit.FundamentalRecord:
		hashStr(h, "fundamental_record")
		hashStr(h, p.Symbol)
		hashStr(h, p.Metric)
		hashStr(h, p.PeriodStart.ISO())
		hashStr(h, p.PeriodEnd.ISO())
		hashStr(h, p.ReportCode)
		hashStr(h, p.FilingID)
		hashStr(h, string(p.Unit))
		val, exp := p.Value, p.ScaleExp
		if cv, ce, err := pit.CanonicalMetricValue(p.Value, p.ScaleExp); err == nil {
			val, exp = cv, ce
		}
		hashInt64(h, val)
		hashInt64(h, int64(exp))
		hashInt64(h, int64(p.AvailableTs.Micros()))
	case *pit.FundamentalRecord:
		if p == nil {
			hashStr(h, "nil_fundamental_record")
			return
		}
		hashFactPayload(h, *p)
	case pit.SeriesRecord:
		hashStr(h, "series_record")
		hashStr(h, p.Date.ISO())
		hashStr(h, p.Series)
		hashStr(h, p.Symbol)
		hashStr(h, string(p.Unit))
		val, exp := p.Value, p.ScaleExp
		if cv, ce, err := pit.CanonicalMetricValue(p.Value, p.ScaleExp); err == nil {
			val, exp = cv, ce
		}
		hashInt64(h, val)
		hashInt64(h, int64(exp))
		hashStr(h, p.RevisionID)
		hashInt64(h, int64(p.AvailableTs.Micros()))
	case *pit.SeriesRecord:
		if p == nil {
			hashStr(h, "nil_series_record")
			return
		}
		hashFactPayload(h, *p)
	case buyback.Doc:
		hashStr(h, "buyback_doc")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashStr(h, string(p.Action))
		hashInt64(h, p.Shares)
		hashInt64(h, p.AmountKRW)
		hashStr(h, p.StartDate.ISO())
		hashStr(h, p.EndDate.ISO())
		hashStr(h, p.CancelDate.ISO())
		hashBool(h, p.IsThirdPartyOrEB)
		hashBool(h, p.IsAmendment)
	case *buyback.Doc:
		if p == nil {
			hashStr(h, "nil_buyback_doc")
			return
		}
		hashFactPayload(h, *p)
	case contract.Doc:
		hashStr(h, "contract_doc")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashInt64(h, p.ContractAmountKRW)
		hashInt64(h, p.PrevSalesKRW)
		hashBool(h, p.HasPrevSales)
		hashInt64(h, p.SalesRatioBps.Int64())
		hashStr(h, p.StartDate.ISO())
		hashStr(h, p.EndDate.ISO())
		hashBool(h, p.IsTerminated)
		hashBool(h, p.IsAmendment)
	case *contract.Doc:
		if p == nil {
			hashStr(h, "nil_contract_doc")
			return
		}
		hashFactPayload(h, *p)
	case ownership.Doc:
		hashStr(h, "ownership_doc")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashStr(h, string(p.Kind))
		hashStr(h, string(p.Purpose))
		hashStr(h, p.HolderName)
		hashInt64(h, p.PrevRatioBps.Int64())
		hashInt64(h, p.CurrRatioBps.Int64())
		hashInt64(h, p.DeltaShares)
		hashBool(h, p.IsOnMarketBuy)
		hashBool(h, p.IsAmendment)
	case *ownership.Doc:
		if p == nil {
			hashStr(h, "nil_ownership_doc")
			return
		}
		hashFactPayload(h, *p)
	case mezzanine.Doc:
		hashStr(h, "mezzanine_doc")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashStr(h, string(p.Bond))
		hashStr(h, string(p.Kind))
		hashInt64(h, p.PrincipalKRW)
		hashInt64(h, p.ConversionPrice)
		hashInt64(h, p.PrevPrice)
		hashInt64(h, p.FloorRefixBps.Int64())
		hashInt64(h, p.NewShares)
		hashStr(h, p.ListingDate.ISO())
		hashBool(h, p.IsUpwardRefix)
		hashBool(h, p.IsAmendment)
	case *mezzanine.Doc:
		if p == nil {
			hashStr(h, "nil_mezzanine_doc")
			return
		}
		hashFactPayload(h, *p)
	case governance.Doc:
		hashStr(h, "governance_doc")
		hashStr(h, p.RceptNo)
		hashStr(h, p.RceptDate.ISO())
		hashStr(h, p.StockCode)
		hashStr(h, p.ReportName)
		hashStr(h, string(p.Kind))
		hashStr(h, p.RecordDate.ISO())
		hashInt64(h, p.DPS)
		hashBool(h, p.HasCumulativeVoting)
		hashBool(h, p.HasShareholderProposal)
		hashStr(h, p.AuditOpinion)
		hashBool(h, p.IsAmendment)
	case *governance.Doc:
		if p == nil {
			hashStr(h, "nil_governance_doc")
			return
		}
		hashFactPayload(h, *p)
	case string:
		hashStr(h, "string")
		hashStr(h, p)
	case []byte:
		hashStr(h, "bytes")
		hashUint64(h, uint64(len(p)))
		_, _ = h.Write(p)
	case int:
		hashStr(h, "int")
		hashInt64(h, int64(p))
	case int64:
		hashStr(h, "int64")
		hashInt64(h, p)
	case uint64:
		hashStr(h, "uint64")
		hashUint64(h, p)
	case bool:
		hashStr(h, "bool")
		hashBool(h, p)
	default:
		hashStr(h, "other")
		hashStr(h, fmt.Sprintf("%T", p))
		if b, err := json.Marshal(p); err == nil {
			hashStr(h, string(b))
		}
		hashStr(h, fmt.Sprintf("%#v", p))
	}
}

func canonicalStreamSHA256(s *timeline.Stream) string {
	h := sha256.New()
	hashStr(h, "parangsae:canonical_stream:v2")
	if s == nil || s.Len() == 0 {
		hashUint64(h, 0)
		return hex.EncodeToString(h.Sum(nil))
	}
	hashUint64(h, uint64(s.Len()))
	lastAv, ok := s.LastAvailable()
	if !ok {
		return hex.EncodeToString(h.Sum(nil))
	}
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		f := cf.Value()
		hashUint64(h, uint64(f.Kind))
		hashStr(h, f.Symbol)
		hashInt64(h, int64(f.TS.Event.Micros()))
		hashInt64(h, int64(f.TS.Available.Micros()))
		hashFactPayload(h, f.Payload)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func extractStreamDigestFromNotes(notes string) string {
	for _, tok := range strings.Fields(notes) {
		if len(tok) >= len(streamDigestNotePrefix) && strings.EqualFold(tok[:len(streamDigestNotePrefix)], streamDigestNotePrefix) {
			v := strings.ToLower(strings.TrimSpace(tok[len(streamDigestNotePrefix):]))
			if v != "" {
				return v
			}
		}
	}
	return ""
}

func holdoutStreamDateBounds(s *timeline.Stream) (string, string) {
	if s == nil || s.Len() == 0 {
		return "", ""
	}
	lastAv, ok := s.LastAvailable()
	if !ok {
		return "", ""
	}
	var minDate, maxDate timeline.Date
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		f := cf.Value()
		d, hasDate, _ := engine.FactPayloadDateAndMarket(f)
		if !hasDate || d.IsZero() {
			d = timeline.DateFromKSTMicros(f.TS.Available.Micros())
		}
		if minDate.IsZero() || d.Before(minDate) {
			minDate = d
		}
		if maxDate.IsZero() || d.After(maxDate) {
			maxDate = d
		}
	}
	if minDate.IsZero() || maxDate.IsZero() {
		return "", ""
	}
	return minDate.ISO(), maxDate.ISO()
}

func holdoutDateRangesOverlap(aStart, aEnd, bStart, bEnd string) bool {
	if aStart == "" || aEnd == "" || bStart == "" || bEnd == "" {
		return false
	}
	return aStart <= bEnd && bStart <= aEnd
}

func isHoldoutAlreadyUnlocked(existing []forward.TrialRecord, hyp, prereg, holdoutSHA, streamDigest, holdoutStart, holdFirst, holdLast string) bool {
	hyp = strings.TrimSpace(hyp)
	prereg = strings.TrimSpace(prereg)
	holdoutSHA = strings.ToLower(strings.TrimSpace(holdoutSHA))
	streamDigest = strings.ToLower(strings.TrimSpace(streamDigest))
	holdoutStart = strings.TrimSpace(holdoutStart)
	holdFirst = strings.TrimSpace(holdFirst)
	holdLast = strings.TrimSpace(holdLast)
	for _, r := range existing {
		unlocked := r.HoldoutUnlocked || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(r.Status)), "HOLDOUT")
		if !unlocked {
			continue
		}
		sameHyp := hyp != "" && strings.EqualFold(strings.TrimSpace(r.HypothesisID), hyp)
		samePrereg := prereg != "" && strings.EqualFold(strings.TrimSpace(r.PreregSHA256), prereg)
		rHold := strings.ToLower(strings.TrimSpace(r.HoldoutSHA256))
		rStream := strings.ToLower(strings.TrimSpace(r.HoldoutStreamSHA256))
		rNoteStream := extractStreamDigestFromNotes(r.Notes)
		if rStream == "" {
			rStream = rNoteStream
		}
		sameHoldout := holdoutSHA != "" &&
			(rHold == holdoutSHA || rStream == holdoutSHA || rNoteStream == holdoutSHA)
		sameStream := streamDigest != "" &&
			(rHold == streamDigest || rStream == streamDigest || rNoteStream == streamDigest)
		rStart := strings.TrimSpace(r.HoldoutStart)
		rFirst := strings.TrimSpace(r.HoldoutFirstDate)
		rLast := strings.TrimSpace(r.HoldoutLastDate)
		sameWindow := holdoutDateRangesOverlap(rFirst, rLast, holdFirst, holdLast) ||
			(rStart != "" && holdoutStart != "" && rStart == holdoutStart && (rFirst == "" || holdFirst == ""))
		if sameHyp || samePrereg || sameHoldout || sameStream || sameWindow {
			return true
		}
	}
	return false
}

func checkDevP4Preconditions(req TrialRequest, effectiveM int, devAppendix eval.AppendixStats, pre holdoutPrecheck) (Proposition, bool) {
	prop := Proposition{
		Index: 4,
		Name:  "Unseen Proof (Prereg + Sealed Holdout)",
	}
	if req.Config.HoldoutStart.IsZero() {
		prop.Summary = "HoldoutStart date required"
		prop.Counterexample = "HoldoutStart is zero"
		return prop, false
	}
	prereg := strings.TrimSpace(req.PreregSHA256)
	hyp := strings.TrimSpace(req.HypothesisID)
	if prereg == "" {
		prop.Summary = "missing preregistration sha256"
		prop.Counterexample = "prereg_sha256 is empty"
		return prop, false
	}
	if hyp == "" {
		prop.Summary = "missing hypothesis id"
		prop.Counterexample = "hypothesis_id is empty"
		return prop, false
	}
	if effectiveM < 1 {
		prop.Summary = "trial counter M missing"
		prop.Counterexample = fmt.Sprintf("M=%d < 1", effectiveM)
		return prop, false
	}
	if req.MaxTrialsM < 0 {
		prop.Summary = "invalid negative max_trials_m"
		prop.Counterexample = fmt.Sprintf("max_trials_m=%d < 0", req.MaxTrialsM)
		return prop, false
	}
	if req.MaxTrialsM > 0 && effectiveM > req.MaxTrialsM {
		prop.Summary = "trial budget M exceeded prereg cap"
		prop.Counterexample = fmt.Sprintf("M=%d > max_trials_m=%d", effectiveM, req.MaxTrialsM)
		return prop, false
	}
	if req.UnlockHoldout && !pre.ok {
		prop.Summary = pre.summary
		prop.Counterexample = pre.counterexample
		return prop, false
	}
	if devAppendix.DSR < MinDeflatedSharpeProb {
		prop.Summary = fmt.Sprintf("deflated sharpe DSR=%.4f < %.2f at M=%d", devAppendix.DSR, MinDeflatedSharpeProb, effectiveM)
		prop.Counterexample = fmt.Sprintf("DSR=%.4f below threshold %.2f", devAppendix.DSR, MinDeflatedSharpeProb)
		return prop, false
	}
	return prop, true
}

func Judge(req TrialRequest) (Verdict, error) {
	if req.Config.HoldoutStart.IsZero() {
		return Verdict{}, ErrMissingHoldoutStart
	}
	if req.Stream == nil {
		return Verdict{}, ErrMissingStream
	}
	if req.StrategyFactory == nil {
		return Verdict{}, ErrMissingStrategy
	}
	baseStrat := req.StrategyFactory()
	if baseStrat == nil {
		return Verdict{}, ErrMissingStrategy
	}

	trialLogPath := strings.TrimSpace(req.TrialLogPath)
	hyp := strings.TrimSpace(req.HypothesisID)
	prereg := strings.TrimSpace(req.PreregSHA256)
	if req.UnlockHoldout && trialLogPath == "" {
		return Verdict{}, ErrMissingTrialLog
	}
	if trialLogPath != "" {
		if hyp == "" {
			return Verdict{}, ErrMissingHypothesis
		}
		if prereg == "" {
			return Verdict{}, forward.ErrMissingPrereg
		}
	}
	if err := req.Config.Costs.Validate(); err != nil {
		return Verdict{}, err
	}
	if req.Config.FillDelayBars < 1 {
		return Verdict{}, engine.ErrInvalidDelay
	}

	devStream := engine.FilterDevStream(req.Stream, req.Config.HoldoutStart)

	var pre holdoutPrecheck
	holdoutSHA := strings.TrimSpace(req.HoldoutSHA256)
	var streamDigest string
	var holdoutStartISO, holdFirstDate, holdLastDate string
	if !req.Config.HoldoutStart.IsZero() {
		holdoutStartISO = req.Config.HoldoutStart.ISO()
	}
	if req.HoldoutStream != nil {
		holdWin := req.HoldoutStream
		if !req.Config.HoldoutStart.IsZero() {
			holdWin = engine.FilterHoldoutStream(req.HoldoutStream, req.Config.HoldoutStart)
		}
		streamDigest = canonicalStreamSHA256(holdWin)
		holdFirstDate, holdLastDate = holdoutStreamDateBounds(holdWin)
	}
	if req.UnlockHoldout {
		if holdoutSHA == "" && streamDigest != "" {
			holdoutSHA = streamDigest
		}
		req.HoldoutSHA256 = holdoutSHA
		pre = prevalidateHoldout(req, devStream)
	}

	trialDate := strings.TrimSpace(req.Date)
	if trialDate == "" {
		trialDate = time.Now().UTC().Format("2006-01-02")
	}

	effectiveM := req.CumulativeTrialsM
	if trialLogPath != "" {
		existingTrials, err := forward.ReadTrials(trialLogPath)
		if err != nil {
			return Verdict{}, err
		}
		if req.UnlockHoldout {
			if isHoldoutAlreadyUnlocked(existingTrials, hyp, prereg, holdoutSHA, streamDigest, holdoutStartISO, holdFirstDate, holdLastDate) {
				return Verdict{}, forward.ErrHoldoutAlreadyUsed
			}
			effectiveM = len(existingTrials) + 1
		} else {
			m, err := forward.RecordTrial(trialLogPath, forward.TrialRecord{
				HypothesisID:    hyp,
				StrategyName:    baseStrat.Name(),
				PreregSHA256:    prereg,
				DataSHA256:      req.DataSHA256,
				HoldoutSHA256:   holdoutSHA,
				HoldoutUnlocked: false,
				Status:          "DEV",
				Date:            trialDate,
			})
			if err != nil {
				return Verdict{}, err
			}
			effectiveM = m
		}
	}

	v := Verdict{
		Status:            StatusRefuted,
		StrategyName:      baseStrat.Name(),
		HypothesisID:      req.HypothesisID,
		PreregSHA256:      req.PreregSHA256,
		CumulativeTrialsM: effectiveM,
	}

	devCfg := req.Config
	devCfg.SealHoldout()
	devCfg.StopAfterDecision = timeline.DecisionTime{}

	baseRes, err := engine.Run(devStream, baseStrat, devCfg)
	if err != nil {
		if trialLogPath != "" && req.UnlockHoldout {
			if m, recErr := forward.RecordTrial(trialLogPath, forward.TrialRecord{
				HypothesisID:    hyp,
				StrategyName:    baseStrat.Name(),
				PreregSHA256:    prereg,
				DataSHA256:      req.DataSHA256,
				HoldoutSHA256:   req.HoldoutSHA256,
				HoldoutUnlocked: false,
				Status:          "DEV_REFUTED",
				Date:            trialDate,
			}); recErr == nil {
				v.CumulativeTrialsM = m
			}
		}
		return v, err
	}

	devAppendix := buildAppendix(*baseRes, devCfg.IdleCashRateBps, effectiveM)
	p1 := judgeCausality(devStream, req.StrategyFactory, devCfg, baseRes)
	p2 := judgeAccountingAndFills(baseRes)
	p3, netExcess, rfEnd, finalEq := judgeRealEdgeAndFragility(devStream, req.StrategyFactory, devCfg, baseRes)

	var p4 Proposition
	var holdMetrics *HoldoutMetrics
	if req.UnlockHoldout && trialLogPath != "" {
		preProp, preOK := checkDevP4Preconditions(req, effectiveM, devAppendix, pre)
		devAllOK := p1.Passed && p2.Passed && p3.Passed && preOK && req.HoldoutStream != nil
		if !devAllOK {
			m, recErr := forward.RecordTrial(trialLogPath, forward.TrialRecord{
				HypothesisID:    hyp,
				StrategyName:    baseStrat.Name(),
				PreregSHA256:    prereg,
				DataSHA256:      req.DataSHA256,
				HoldoutSHA256:   req.HoldoutSHA256,
				HoldoutUnlocked: false,
				Status:          "DEV_REFUTED",
				Date:            trialDate,
			})
			if recErr != nil {
				return Verdict{}, recErr
			}
			effectiveM = m
			v.CumulativeTrialsM = m
			devAppendix = buildAppendix(*baseRes, devCfg.IdleCashRateBps, effectiveM)
			if !preOK {
				p4 = preProp
			} else if req.HoldoutStream == nil {
				p4 = Proposition{
					Index:          4,
					Name:           "Unseen Proof (Prereg + Sealed Holdout)",
					Summary:        "missing holdout stream",
					Counterexample: "holdout_stream is nil",
				}
			} else {
				p4 = Proposition{
					Index:          4,
					Name:           "Unseen Proof (Prereg + Sealed Holdout)",
					Summary:        "holdout remained sealed because development propositions failed",
					Counterexample: "dev refutation blocked holdout unlock",
				}
			}
		} else {
			var holdNotes string
			if streamDigest != "" {
				holdNotes = streamDigestNotePrefix + streamDigest
			}
			m, recErr := forward.RecordTrial(trialLogPath, forward.TrialRecord{
				HypothesisID:        hyp,
				StrategyName:        baseStrat.Name(),
				PreregSHA256:        prereg,
				DataSHA256:          req.DataSHA256,
				HoldoutSHA256:       holdoutSHA,
				HoldoutStreamSHA256: streamDigest,
				HoldoutStart:        holdoutStartISO,
				HoldoutFirstDate:    holdFirstDate,
				HoldoutLastDate:     holdLastDate,
				HoldoutUnlocked:     true,
				Status:              "HOLDOUT_UNLOCKED",
				Date:                trialDate,
				Notes:               holdNotes,
			})
			if recErr != nil {
				return Verdict{}, recErr
			}
			effectiveM = m
			v.CumulativeTrialsM = m
			devAppendix = buildAppendix(*baseRes, devCfg.IdleCashRateBps, effectiveM)
			p4, holdMetrics = judgeUnseenProof(req, effectiveM, devAppendix, pre)
		}
	} else {
		p4, holdMetrics = judgeUnseenProof(req, effectiveM, devAppendix, pre)
	}

	v.Propositions = [4]Proposition{p1, p2, p3, p4}
	v.NetExcessTicks = netExcess
	v.RiskFreeEndTicks = rfEnd
	v.FinalEquityTicks = finalEq
	v.Appendix = devAppendix
	v.Holdout = holdMetrics

	if p1.Passed && p2.Passed && p3.Passed && p4.Passed {
		v.Status = StatusProvenValid
	}
	return v, nil
}

func activeWindowStream(stream *timeline.Stream, cfg engine.RunConfig) *timeline.Stream {
	return activeWindowStreamForMode(stream, cfg, cfg.HoldoutAuthorized())
}

func activeWindowStreamForMode(stream *timeline.Stream, cfg engine.RunConfig, isHoldout bool) *timeline.Stream {
	if isHoldout || cfg.HoldoutAuthorized() {
		if !cfg.HoldoutStart.IsZero() {
			return engine.FilterHoldoutStream(stream, cfg.HoldoutStart)
		}
		return stream
	}
	if !cfg.HoldoutStart.IsZero() {
		return engine.FilterDevStream(stream, cfg.HoldoutStart)
	}
	return stream
}

func causalityCutoffIndices(n int) []int {
	if n < 2 {
		return nil
	}
	const maxCutoffs = 32
	if n-1 <= maxCutoffs {
		out := make([]int, n-1)
		for i := 0; i < n-1; i++ {
			out[i] = i
		}
		return out
	}
	seen := make(map[int]bool, maxCutoffs)
	add := func(idx int) {
		if idx < 0 {
			idx = 0
		}
		if idx > n-2 {
			idx = n - 2
		}
		seen[idx] = true
	}
	add(0)
	add(1)
	add(n - 3)
	add(n - 2)
	slots := maxCutoffs - len(seen)
	for i := 1; i <= slots; i++ {
		idx := (i * (n - 2)) / (slots + 1)
		add(idx)
	}
	out := make([]int, 0, len(seen))
	for idx := range seen {
		out = append(out, idx)
	}
	sort.Ints(out)
	return out
}

func mutateDisclosureDetail(detail any, fallback string) any {
	switch d := detail.(type) {
	case buyback.Doc:
		if d.AmountKRW > 0 {
			d.AmountKRW = -2
		} else {
			d.AmountKRW = 1
		}
		if d.Shares > 0 {
			d.Shares = 0
		} else {
			d.Shares = 1
		}
		if d.Action == buyback.ActionCancel {
			d.Action = buyback.ActionDispose
		} else {
			d.Action = buyback.ActionCancel
		}
		d.IsThirdPartyOrEB = !d.IsThirdPartyOrEB
		return d
	case *buyback.Doc:
		if d == nil {
			return fallback
		}
		cp := mutateDisclosureDetail(*d, fallback).(buyback.Doc)
		return &cp
	case contract.Doc:
		if d.ContractAmountKRW > 0 {
			d.ContractAmountKRW = -2
		} else {
			d.ContractAmountKRW = 1
		}
		d.IsTerminated = !d.IsTerminated
		d.SalesRatioBps = fixed.NewBps(-d.SalesRatioBps.Int64() - 1)
		return d
	case *contract.Doc:
		if d == nil {
			return fallback
		}
		cp := mutateDisclosureDetail(*d, fallback).(contract.Doc)
		return &cp
	case ownership.Doc:
		if d.DeltaShares > 0 {
			d.DeltaShares = -2
		} else {
			d.DeltaShares = 1
		}
		d.IsOnMarketBuy = !d.IsOnMarketBuy
		if d.Purpose == ownership.PurposeManagement {
			d.Purpose = ownership.PurposeSimple
		} else {
			d.Purpose = ownership.PurposeManagement
		}
		return d
	case *ownership.Doc:
		if d == nil {
			return fallback
		}
		cp := mutateDisclosureDetail(*d, fallback).(ownership.Doc)
		return &cp
	case mezzanine.Doc:
		if d.ConversionPrice > 0 {
			d.ConversionPrice = d.ConversionPrice + 100
		} else {
			d.ConversionPrice = 1000
		}
		d.IsUpwardRefix = !d.IsUpwardRefix
		d.NewShares = d.NewShares + 1
		return d
	case *mezzanine.Doc:
		if d == nil {
			return fallback
		}
		cp := mutateDisclosureDetail(*d, fallback).(mezzanine.Doc)
		return &cp
	case governance.Doc:
		if d.DPS > 0 {
			d.DPS = 0
		} else {
			d.DPS = 500
		}
		d.HasCumulativeVoting = !d.HasCumulativeVoting
		d.HasShareholderProposal = !d.HasShareholderProposal
		if d.AuditOpinion == "unqualified" {
			d.AuditOpinion = "disclaimer"
		} else {
			d.AuditOpinion = "unqualified"
		}
		return d
	case *governance.Doc:
		if d == nil {
			return fallback
		}
		cp := mutateDisclosureDetail(*d, fallback).(governance.Doc)
		return &cp
	default:
		if detail == fallback {
			return fallback + "_ALT"
		}
		return fallback
	}
}

func mutateDateValue(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.MakeDate(2099, time.January, 2)
	}
	return d.AddDays(1)
}

func mutateMarketValue(m instrument.Market) instrument.Market {
	if m == instrument.MarketKRXKOSPI {
		return instrument.MarketKRXKOSDAQ
	}
	return instrument.MarketKRXKOSPI
}

func mutateMarketBarValue(p pit.MarketBar) pit.MarketBar {
	mutOHLC, _ := fixed.PriceFromInt(1)
	for cand := int64(1); cand <= 5; cand++ {
		cp, _ := fixed.PriceFromInt(cand)
		if cp != p.RawOpen && cp != p.RawHigh && cp != p.RawLow && cp != p.RawClose {
			mutOHLC = cp
			break
		}
	}
	mutPrev, _ := fixed.PriceFromInt(1)
	if p.PrevClose == mutPrev {
		mutPrev, _ = fixed.PriceFromInt(2)
	}
	mutVol, _ := fixed.QtyFromInt(1)
	if p.Volume == mutVol {
		mutVol, _ = fixed.QtyFromInt(2)
	}
	p.Date = mutateDateValue(p.Date)
	p.Market = mutateMarketValue(p.Market)
	if p.Interval == instrument.Interval5M {
		p.Interval = instrument.Interval15M
	} else {
		p.Interval = instrument.Interval5M
	}
	if p.Session == instrument.SessionNXTPre {
		p.Session = instrument.SessionNXTAfter
	} else {
		p.Session = instrument.SessionNXTPre
	}
	p.BarStartUs = p.BarStartUs + 1_000_000
	p.RawOpen = mutOHLC
	p.RawHigh = mutOHLC
	p.RawLow = mutOHLC
	p.RawClose = mutOHLC
	p.PrevClose = mutPrev
	p.Volume = mutVol
	p.IsHalted = !p.IsHalted
	p.IsVITriggered = !p.IsVITriggered
	p.IsDelisted = !p.IsDelisted
	p.VerifiedRaw = !p.VerifiedRaw
	return p
}

func mutateDisclosureRecordValue(p pit.DisclosureRecord) pit.DisclosureRecord {
	if p.ReportName == "MUTATED_FUTURE_DISCLOSURE" {
		p.ReportName = "MUTATED_FUTURE_DISCLOSURE_ALT"
	} else {
		p.ReportName = "MUTATED_FUTURE_DISCLOSURE"
	}
	p.Supersedes = ""
	if pd, ok := p.Payload.(event.ParsedDisclosure); ok {
		pd.ReportName = p.ReportName
		pd.Supersedes = ""
		pd.Detail = mutateDisclosureDetail(pd.Detail, "MUTATED_DETAIL")
		p.Payload = pd
	} else if pd, ok := p.Payload.(*event.ParsedDisclosure); ok && pd != nil {
		cp := *pd
		cp.ReportName = p.ReportName
		cp.Supersedes = ""
		cp.Detail = mutateDisclosureDetail(cp.Detail, "MUTATED_DETAIL")
		p.Payload = &cp
	} else {
		p.Payload = mutateDisclosureDetail(p.Payload, "MUTATED_PAYLOAD")
	}
	return p
}

func mutateParsedDisclosureValue(p event.ParsedDisclosure) event.ParsedDisclosure {
	if p.ReportName == "MUTATED_FUTURE_DISCLOSURE" {
		p.ReportName = "MUTATED_FUTURE_DISCLOSURE_ALT"
	} else {
		p.ReportName = "MUTATED_FUTURE_DISCLOSURE"
	}
	p.Supersedes = ""
	p.EventDate = mutateDateValue(p.EventDate)
	p.Detail = mutateDisclosureDetail(p.Detail, "MUTATED_DETAIL")
	return p
}

func mutateCorpActionValue(p ledger.CorpAction, fallbackSym string) ledger.CorpAction {
	divPx, _ := fixed.PriceFromInt(1)
	if p.Kind == ledger.CorpCashDividend && p.CashPerShare == divPx {
		divPx, _ = fixed.PriceFromInt(2)
	}
	if p.Symbol == "" {
		p.Symbol = fallbackSym
	}
	p.Date = mutateDateValue(p.Date)
	p.Market = mutateMarketValue(p.Market)
	p.Kind = ledger.CorpCashDividend
	p.CashPerShare = divPx
	p.TaxBps = fixed.NewBps(0)
	p.Num = 1
	p.Den = 1
	p.EntitlementSymbol = ""
	return p
}

func mutateFundamentalRecordValue(p pit.FundamentalRecord) pit.FundamentalRecord {
	if p.Value > 0 {
		p.Value = -2
	} else {
		p.Value = 1
	}
	if p.ScaleExp == 0 {
		p.ScaleExp = -2
	} else {
		p.ScaleExp = 0
	}
	if p.ReportCode == "MUTATED_REPORT" {
		p.ReportCode = "MUTATED_REPORT_ALT"
	} else {
		p.ReportCode = "MUTATED_REPORT"
	}
	if p.FilingID == "MUTATED_FILING" {
		p.FilingID = "MUTATED_FILING_ALT"
	} else {
		p.FilingID = "MUTATED_FILING"
	}
	p.PeriodStart = mutateDateValue(p.PeriodStart)
	p.PeriodEnd = mutateDateValue(p.PeriodEnd)
	if p.PeriodEnd.Before(p.PeriodStart) {
		p.PeriodEnd = p.PeriodStart
	}
	if p.Unit == pit.UnitKRW {
		p.Unit = pit.UnitUSD
	} else {
		p.Unit = pit.UnitKRW
	}
	return p
}

func mutateSeriesRecordValue(p pit.SeriesRecord) pit.SeriesRecord {
	if p.Value > 0 {
		p.Value = -2
	} else {
		p.Value = 1
	}
	if p.ScaleExp == 0 {
		p.ScaleExp = -2
	} else {
		p.ScaleExp = 0
	}
	if p.RevisionID == "MUTATED_REV" {
		p.RevisionID = "MUTATED_REV_ALT"
	} else {
		p.RevisionID = "MUTATED_REV"
	}
	p.Date = mutateDateValue(p.Date)
	if p.Unit == pit.UnitIndex {
		p.Unit = pit.UnitBps
	} else {
		p.Unit = pit.UnitIndex
	}
	return p
}

func mutateFutureFact(f timeline.Fact) timeline.Fact {
	switch p := f.Payload.(type) {
	case pit.MarketBar:
		f.Payload = mutateMarketBarValue(p)
	case *pit.MarketBar:
		if p != nil {
			cp := mutateMarketBarValue(*p)
			f.Payload = &cp
		}
	case pit.DisclosureRecord:
		f.Payload = mutateDisclosureRecordValue(p)
	case *pit.DisclosureRecord:
		if p != nil {
			cp := mutateDisclosureRecordValue(*p)
			f.Payload = &cp
		}
	case event.ParsedDisclosure:
		f.Payload = mutateParsedDisclosureValue(p)
	case *event.ParsedDisclosure:
		if p != nil {
			cp := mutateParsedDisclosureValue(*p)
			f.Payload = &cp
		}
	case ledger.CorpAction:
		f.Payload = mutateCorpActionValue(p, f.Symbol)
	case *ledger.CorpAction:
		if p != nil {
			cp := mutateCorpActionValue(*p, f.Symbol)
			f.Payload = &cp
		}
	case pit.FundamentalRecord:
		f.Payload = mutateFundamentalRecordValue(p)
	case *pit.FundamentalRecord:
		if p != nil {
			cp := mutateFundamentalRecordValue(*p)
			f.Payload = &cp
		}
	case pit.SeriesRecord:
		f.Payload = mutateSeriesRecordValue(p)
	case *pit.SeriesRecord:
		if p != nil {
			cp := mutateSeriesRecordValue(*p)
			f.Payload = &cp
		}
	case string:
		if p == "MUTATED_STRING" {
			f.Payload = "MUTATED_STRING_ALT"
		} else {
			f.Payload = "MUTATED_STRING"
		}
	case int:
		f.Payload = p ^ 1
	case int64:
		f.Payload = p ^ 1
	case uint64:
		f.Payload = p ^ 1
	case bool:
		f.Payload = !p
	}
	return f
}

func openSingleUseHoldoutSession(prereg, hyp string) (*engine.HoldoutSession, error) {
	tok, err := engine.NewHoldoutUnlockToken(prereg, hyp)
	if err != nil {
		return nil, err
	}
	return tok.OpenSession(prereg, hyp)
}

func judgeCausality(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) Proposition {
	return judgeCausalityWithHoldout(stream, factory, cfg, baseRes, "", "")
}

func judgeCausalityWithHoldout(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult, holdoutPrereg, holdoutHyp string) Proposition {
	prop := Proposition{
		Index: 1,
		Name:  "Causality (No Lookahead)",
	}
	isHoldout := holdoutPrereg != "" && holdoutHyp != ""
	winStream := activeWindowStreamForMode(stream, cfg, isHoldout)
	times := winStream.DecisionTimes()
	cutIndices := causalityCutoffIndices(len(times))
	if len(cutIndices) == 0 {
		prop.Passed = true
		prop.Summary = "0 future cutoffs required (<2 timestamps)"
		return prop
	}

	type cutoffOutcome struct {
		cutoff timeline.DecisionTime
		mutErr error
		runErr error
		mutRes *engine.RunResult
	}
	outcomes := make([]cutoffOutcome, len(cutIndices))
	strats := make([]engine.Strategy, len(cutIndices))
	for i := range cutIndices {
		strats[i] = factory()
	}

	sem := make(chan struct{}, min(len(cutIndices), 8))
	var wg sync.WaitGroup
	for i, ci := range cutIndices {
		cutoff := times[ci]
		strat := strats[i]
		wg.Add(1)
		sem <- struct{}{}
		go func(slot int, cut timeline.DecisionTime, st engine.Strategy) {
			defer wg.Done()
			defer func() { <-sem }()
			mutStream, err := winStream.MutateAfter(cut, mutateFutureFact)
			if err != nil {
				outcomes[slot] = cutoffOutcome{cutoff: cut, mutErr: err}
				return
			}
			mutCfg := cfg
			mutCfg.StopAfterDecision = cut
			if isHoldout {
				sess, sErr := openSingleUseHoldoutSession(holdoutPrereg, holdoutHyp)
				if sErr != nil {
					outcomes[slot] = cutoffOutcome{cutoff: cut, runErr: sErr}
					return
				}
				defer sess.Close()
				mutCfg.AuthorizeHoldout(sess)
			}
			mutRes, err := engine.Run(mutStream, st, mutCfg)
			outcomes[slot] = cutoffOutcome{cutoff: cut, runErr: err, mutRes: mutRes}
		}(i, cutoff, strat)
	}
	wg.Wait()

	for _, out := range outcomes {
		if out.mutErr != nil {
			prop.Summary = "future mutation construction failed"
			prop.Counterexample = fmt.Sprintf("mutate after cutoff=%d failed: %v", out.cutoff.Micros(), out.mutErr)
			return prop
		}
		if out.runErr != nil {
			prop.Summary = "mutated future simulation failed"
			prop.Counterexample = fmt.Sprintf("mutated run failed at cutoff=%d: %v", out.cutoff.Micros(), out.runErr)
			return prop
		}
		if diff := firstPrefixDiff(baseRes, out.mutRes, out.cutoff); diff != "" {
			prop.Counterexample = diff
			prop.Summary = "prefix changed under future mutation"
			return prop
		}
	}
	prop.Passed = true
	prop.Summary = "0-tick prefix diff across future price, disclosure, corporate action, fundamental & series mutations"
	return prop
}

func compareFullOrderRequests(a, b execution.OrderRequest) int {
	if c := engine.CompareOrderRequests(a, b); c != 0 {
		return c
	}
	if a.Market != b.Market {
		if a.Market < b.Market {
			return -1
		}
		return 1
	}
	if a.ExpectedPrice.Ticks() != b.ExpectedPrice.Ticks() {
		if a.ExpectedPrice.Ticks() < b.ExpectedPrice.Ticks() {
			return -1
		}
		return 1
	}
	if a.ExpectedCost.Ticks() != b.ExpectedCost.Ticks() {
		if a.ExpectedCost.Ticks() < b.ExpectedCost.Ticks() {
			return -1
		}
		return 1
	}
	if c := a.Date.Compare(b.Date); c != 0 {
		return c
	}
	if a.ReduceOnly != b.ReduceOnly {
		if !a.ReduceOnly {
			return -1
		}
		return 1
	}
	return 0
}

func canonicalizeOrders(orders []execution.OrderRequest) []execution.OrderRequest {
	cp := make([]execution.OrderRequest, len(orders))
	copy(cp, orders)
	sort.SliceStable(cp, func(i, j int) bool {
		return compareFullOrderRequests(cp[i], cp[j]) < 0
	})
	return cp
}

func sameOrderRequestFields(a, b execution.OrderRequest) bool {
	return a.ClientOrderID == b.ClientOrderID &&
		a.Symbol == b.Symbol &&
		a.Market == b.Market &&
		a.Side == b.Side &&
		a.Type == b.Type &&
		a.TIF == b.TIF &&
		a.Qty.Ticks() == b.Qty.Ticks() &&
		a.LimitPrice.Ticks() == b.LimitPrice.Ticks() &&
		a.StopPrice.Ticks() == b.StopPrice.Ticks() &&
		a.ExpectedPrice.Ticks() == b.ExpectedPrice.Ticks() &&
		a.ExpectedCost.Ticks() == b.ExpectedCost.Ticks() &&
		a.Date == b.Date &&
		a.ReduceOnly == b.ReduceOnly &&
		a.LocateID == b.LocateID
}

func firstPrefixDiff(a, b *engine.RunResult, cutoff timeline.DecisionTime) string {
	var aEq, bEq []engine.EquityPoint
	for _, pt := range a.EquityCurve {
		if pt.DecisionTime.Micros() <= cutoff.Micros() {
			aEq = append(aEq, pt)
		}
	}
	for _, pt := range b.EquityCurve {
		if pt.DecisionTime.Micros() <= cutoff.Micros() {
			bEq = append(bEq, pt)
		}
	}
	if len(aEq) != len(bEq) {
		return fmt.Sprintf("cutoff=%d equity count %d != %d", cutoff.Micros(), len(aEq), len(bEq))
	}
	for i := range aEq {
		if aEq[i].Date != bEq[i].Date ||
			aEq[i].DecisionTime.Micros() != bEq[i].DecisionTime.Micros() ||
			aEq[i].Equity.Ticks() != bEq[i].Equity.Ticks() ||
			aEq[i].Cash.Ticks() != bEq[i].Cash.Ticks() ||
			aEq[i].PendingCash.Ticks() != bEq[i].PendingCash.Ticks() {
			return fmt.Sprintf("cutoff=%d date=%s equity point[%d] differs", cutoff.Micros(), aEq[i].Date.ISO(), i)
		}
	}

	var aDec, bDec []engine.DecisionRecord
	for _, d := range a.Decisions {
		if d.DecisionTime.Micros() <= cutoff.Micros() {
			aDec = append(aDec, d)
		}
	}
	for _, d := range b.Decisions {
		if d.DecisionTime.Micros() <= cutoff.Micros() {
			bDec = append(bDec, d)
		}
	}
	if len(aDec) != len(bDec) {
		return fmt.Sprintf("cutoff=%d decision count %d != %d", cutoff.Micros(), len(aDec), len(bDec))
	}
	for i := range aDec {
		if aDec[i].DecisionTime.Micros() != bDec[i].DecisionTime.Micros() {
			return fmt.Sprintf("cutoff=%d decision[%d] time %d != %d", cutoff.Micros(), i, aDec[i].DecisionTime.Micros(), bDec[i].DecisionTime.Micros())
		}
		if len(aDec[i].Orders) != len(bDec[i].Orders) {
			return fmt.Sprintf("cutoff=%d orders count at %d: %d != %d", cutoff.Micros(), aDec[i].DecisionTime.Micros(), len(aDec[i].Orders), len(bDec[i].Orders))
		}
		oa := canonicalizeOrders(aDec[i].Orders)
		ob := canonicalizeOrders(bDec[i].Orders)
		for j := range oa {
			if !sameOrderRequestFields(oa[j], ob[j]) {
				return fmt.Sprintf("cutoff=%d order[%d] differs at %d", cutoff.Micros(), j, aDec[i].DecisionTime.Micros())
			}
		}
	}

	if len(a.Fills) != len(a.FillDecisionTimes) || len(b.Fills) != len(b.FillDecisionTimes) {
		return fmt.Sprintf("cutoff=%d fill decision timestamp length mismatch", cutoff.Micros())
	}
	type timedFill struct {
		dt timeline.DecisionTime
		ev ledger.FillEvent
	}
	var aFills, bFills []timedFill
	for i, ev := range a.Fills {
		if a.FillDecisionTimes[i].Micros() <= cutoff.Micros() {
			aFills = append(aFills, timedFill{dt: a.FillDecisionTimes[i], ev: ev})
		}
	}
	for i, ev := range b.Fills {
		if b.FillDecisionTimes[i].Micros() <= cutoff.Micros() {
			bFills = append(bFills, timedFill{dt: b.FillDecisionTimes[i], ev: ev})
		}
	}
	if len(aFills) != len(bFills) {
		return fmt.Sprintf("cutoff=%d fill count %d != %d", cutoff.Micros(), len(aFills), len(bFills))
	}
	for i := range aFills {
		fa, fb := aFills[i].ev, bFills[i].ev
		if aFills[i].dt.Micros() != bFills[i].dt.Micros() ||
			fa.Date != fb.Date ||
			fa.SettleDate != fb.SettleDate ||
			fa.Symbol != fb.Symbol ||
			fa.Side != fb.Side ||
			fa.Qty.Ticks() != fb.Qty.Ticks() ||
			fa.Price.Ticks() != fb.Price.Ticks() ||
			fa.Fee.Ticks() != fb.Fee.Ticks() ||
			fa.Tax.Ticks() != fb.Tax.Ticks() ||
			fa.LocateID != fb.LocateID {
			return fmt.Sprintf("cutoff=%d fill[%d] differs at %d", cutoff.Micros(), i, aFills[i].dt.Micros())
		}
	}

	var aRej, bRej []engine.RejectedOrder
	for _, r := range a.RejectedOrders {
		if r.DecisionTime.Micros() <= cutoff.Micros() {
			aRej = append(aRej, r)
		}
	}
	for _, r := range b.RejectedOrders {
		if r.DecisionTime.Micros() <= cutoff.Micros() {
			bRej = append(bRej, r)
		}
	}
	if len(aRej) != len(bRej) {
		return fmt.Sprintf("cutoff=%d rejected order count %d != %d", cutoff.Micros(), len(aRej), len(bRej))
	}
	for i := range aRej {
		ra, rb := aRej[i], bRej[i]
		if ra.DecisionTime.Micros() != rb.DecisionTime.Micros() ||
			ra.Date != rb.Date ||
			ra.ClientOrderID != rb.ClientOrderID ||
			ra.Symbol != rb.Symbol ||
			ra.Side != rb.Side ||
			ra.Reason != rb.Reason {
			return fmt.Sprintf("cutoff=%d rejected_order[%d] differs at %d", cutoff.Micros(), i, ra.DecisionTime.Micros())
		}
	}
	return ""
}

func judgeAccountingAndFills(res *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 2,
		Name:  "Real Fills & Exact Conservation",
	}
	if res == nil || res.FinalLedger == nil {
		prop.Summary = "nil run result or final ledger"
		prop.Counterexample = "missing FinalLedger"
		return prop
	}
	if res.ConservationErr != nil {
		prop.Counterexample = res.ConservationErr.Error()
		prop.Summary = "ledger conservation violated"
		return prop
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		prop.Counterexample = err.Error()
		prop.Summary = "final big.Rat conservation check failed"
		return prop
	}
	if len(res.Fills) != len(res.FillDecisionTimes) {
		prop.Summary = "fill decision timestamp count mismatch"
		prop.Counterexample = fmt.Sprintf("fills=%d != fill_decision_times=%d", len(res.Fills), len(res.FillDecisionTimes))
		return prop
	}
	if !res.AllFillsVerifiedRaw {
		prop.Summary = "unverified raw price used in fill"
		prop.Counterexample = "AllFillsVerifiedRaw is false"
		return prop
	}
	if len(res.FinalLedger.Positions) > 0 {
		syms := make([]string, 0, len(res.FinalLedger.Positions))
		for sym, pos := range res.FinalLedger.Positions {
			if pos != nil && !pos.Qty.IsZero() {
				syms = append(syms, sym)
			}
		}
		sort.Strings(syms)
		for _, sym := range syms {
			pos := res.FinalLedger.Positions[sym]
			mark, hasMark := res.Marks[sym]
			verified := hasMark && res.VerifiedMarks[sym]
			zeroBasisEnt := hasMark && res.ZeroBasisEntitlements[sym] && pos.CostBasisTicks == 0 && mark.IsZero()
			if !verified && !zeroBasisEnt {
				prop.Summary = "unverified terminal mark on open position"
				prop.Counterexample = fmt.Sprintf("symbol=%s qty=%s lacks verified raw mark", sym, fixed.FormatDecimal(pos.Qty.Ticks()))
				return prop
			}
		}
	}
	if len(res.FinalLedger.ShortPositions) > 0 {
		shortSyms := make([]string, 0, len(res.FinalLedger.ShortPositions))
		for sym, sp := range res.FinalLedger.ShortPositions {
			if sp != nil && !sp.Qty.IsZero() {
				shortSyms = append(shortSyms, sym)
			}
		}
		sort.Strings(shortSyms)
		for _, sym := range shortSyms {
			sp := res.FinalLedger.ShortPositions[sym]
			_, hasMark := res.Marks[sym]
			if !hasMark || !res.VerifiedMarks[sym] {
				prop.Summary = "unverified terminal mark on open short position"
				prop.Counterexample = fmt.Sprintf("symbol=%s short_qty=%s lacks verified raw mark", sym, fixed.FormatDecimal(sp.Qty.Ticks()))
				return prop
			}
		}
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("0-tick conservation & verified raw marks across %d fills (%d unfillable orders rejected)", len(res.Fills), len(res.RejectedOrders))
	return prop
}

func computeRiskFreeEnd(cfg engine.RunConfig, curve []engine.EquityPoint) int64 {
	if len(curve) < 2 {
		return cfg.InitialCash.Ticks()
	}
	rfLed := ledger.New(cfg.InitialCash, ledger.AccountingFIFO)
	for i := 1; i < len(curve); i++ {
		days := curve[i].Date.DaysSince(curve[i-1].Date)
		if days > 0 {
			_ = rfLed.AccrueIdleCashInterest(cfg.IdleCashRateBps, days)
		}
	}
	return rfLed.Cash.Ticks()
}

func finalEquityTicksOf(cfg engine.RunConfig, curve []engine.EquityPoint) int64 {
	if len(curve) == 0 {
		return cfg.InitialCash.Ticks()
	}
	return curve[len(curve)-1].Equity.Ticks()
}

func computeWindfallMaxInterest(principalTicks int64, rateBps fixed.Bps, sinceDate timeline.Date, curve []engine.EquityPoint) int64 {
	if principalTicks <= 0 || rateBps.Int64() <= 0 || len(curve) < 2 {
		return 0
	}
	rfLed := ledger.New(fixed.NewCash(principalTicks), ledger.AccountingFIFO)
	for i := 1; i < len(curve); i++ {
		if !sinceDate.IsZero() && !curve[i].Date.After(sinceDate) {
			continue
		}
		prev := curve[i-1].Date
		if !sinceDate.IsZero() && prev.Before(sinceDate) {
			prev = sinceDate
		}
		days := curve[i].Date.DaysSince(prev)
		if days > 0 {
			_ = rfLed.AccrueIdleCashInterest(rateBps, days)
		}
	}
	return rfLed.InterestEarned.Ticks()
}

func judgeRealEdgeAndFragility(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult) (Proposition, int64, int64, int64) {
	return judgeRealEdgeAndFragilityWithHoldout(stream, factory, cfg, baseRes, "", "")
}

func judgeRealEdgeAndFragilityWithHoldout(stream *timeline.Stream, factory func() engine.Strategy, cfg engine.RunConfig, baseRes *engine.RunResult, holdoutPrereg, holdoutHyp string) (Proposition, int64, int64, int64) {
	prop := Proposition{
		Index: 3,
		Name:  "Real Edge & Fragility Survival",
	}
	isHoldout := holdoutPrereg != "" && holdoutHyp != ""
	rfEnd := computeRiskFreeEnd(cfg, baseRes.EquityCurve)
	finalEq := finalEquityTicksOf(cfg, baseRes.EquityCurve)
	netExcess := finalEq - rfEnd
	if len(baseRes.Fills) == 0 {
		prop.Summary = "zero fills executed"
		prop.Counterexample = "no executed trades to prove edge"
		return prop, netExcess, rfEnd, finalEq
	}
	if netExcess <= 0 {
		prop.Summary = "failed to beat risk-free cash baseline"
		prop.Counterexample = fmt.Sprintf("final=%s <= rf=%s", fixed.FormatDecimal(finalEq), fixed.FormatDecimal(rfEnd))
		return prop, netExcess, rfEnd, finalEq
	}

	delayCfg := cfg
	delayCfg.FillDelayBars = cfg.FillDelayBars + 1
	delayStrat := factory()

	scaledCosts, scaleErr := cfg.Costs.Scaled(2)
	costCfg := cfg
	var costStrat engine.Strategy
	if scaleErr == nil {
		costCfg.Costs = scaledCosts
		costStrat = factory()
	}

	var (
		delayRes *engine.RunResult
		delayErr error
		costRes  *engine.RunResult
		costErr  error
		wg       sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		runCfg := delayCfg
		if isHoldout {
			sess, sErr := openSingleUseHoldoutSession(holdoutPrereg, holdoutHyp)
			if sErr != nil {
				delayErr = sErr
				return
			}
			defer sess.Close()
			runCfg.AuthorizeHoldout(sess)
		}
		delayRes, delayErr = engine.Run(stream, delayStrat, runCfg)
	}()
	if scaleErr == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runCfg := costCfg
			if isHoldout {
				sess, sErr := openSingleUseHoldoutSession(holdoutPrereg, holdoutHyp)
				if sErr != nil {
					costErr = sErr
					return
				}
				defer sess.Close()
				runCfg.AuthorizeHoldout(sess)
			}
			costRes, costErr = engine.Run(stream, costStrat, runCfg)
		}()
	}
	wg.Wait()

	if delayErr != nil {
		prop.Summary = "+1 bar entry delay run failed"
		prop.Counterexample = fmt.Sprintf("+1 bar delay run error: %v", delayErr)
		return prop, netExcess, rfEnd, finalEq
	}
	delayP2 := judgeAccountingAndFills(delayRes)
	if !delayP2.Passed {
		prop.Summary = "+1 bar entry delay run failed accounting/mark check"
		prop.Counterexample = fmt.Sprintf("+1 bar delay P2 failed: %s (%s)", delayP2.Summary, delayP2.Counterexample)
		return prop, netExcess, rfEnd, finalEq
	}
	if len(delayRes.Fills) == 0 {
		prop.Summary = "+1 bar entry delay run executed zero fills"
		prop.Counterexample = "+1 bar delay run has 0 fills"
		return prop, netExcess, rfEnd, finalEq
	}
	delayRFEnd := computeRiskFreeEnd(delayCfg, delayRes.EquityCurve)
	delayEq := finalEquityTicksOf(delayCfg, delayRes.EquityCurve)
	delayExcess := delayEq - delayRFEnd
	if delayExcess <= 0 {
		prop.Summary = "edge collapses under +1 bar entry delay"
		prop.Counterexample = fmt.Sprintf("delay+1 excess=%s <= 0", fixed.FormatDecimal(delayExcess))
		return prop, netExcess, rfEnd, finalEq
	}

	if scaleErr != nil {
		prop.Summary = "invalid 2x friction schedule"
		prop.Counterexample = fmt.Sprintf("2x cost scale error: %v", scaleErr)
		return prop, netExcess, rfEnd, finalEq
	}
	if costErr != nil {
		prop.Summary = "2x friction stress run failed"
		prop.Counterexample = fmt.Sprintf("2x cost run error: %v", costErr)
		return prop, netExcess, rfEnd, finalEq
	}
	costP2 := judgeAccountingAndFills(costRes)
	if !costP2.Passed {
		prop.Summary = "2x friction stress run failed accounting/mark check"
		prop.Counterexample = fmt.Sprintf("2x cost P2 failed: %s (%s)", costP2.Summary, costP2.Counterexample)
		return prop, netExcess, rfEnd, finalEq
	}
	if len(costRes.Fills) == 0 {
		prop.Summary = "2x friction stress run executed zero fills"
		prop.Counterexample = "2x cost run has 0 fills"
		return prop, netExcess, rfEnd, finalEq
	}
	costRFEnd := computeRiskFreeEnd(costCfg, costRes.EquityCurve)
	costEq := finalEquityTicksOf(costCfg, costRes.EquityCurve)
	costExcess := costEq - costRFEnd
	if costExcess <= 0 {
		prop.Summary = "edge collapses under 2x friction stress"
		prop.Counterexample = fmt.Sprintf("2x_cost excess=%s <= 0", fixed.FormatDecimal(costExcess))
		return prop, netExcess, rfEnd, finalEq
	}

	var maxSingleEpisode int64
	var maxEpDate timeline.Date
	var totalTradePnL int64
	bySymbol := make(map[string]int64, len(baseRes.TradePnLs))
	symFirstDate := make(map[string]timeline.Date, len(baseRes.TradePnLs))
	for _, ep := range baseRes.TradePnLs {
		var err error
		totalTradePnL, err = fixed.CheckedAdd(totalTradePnL, ep.NetPnL.Ticks())
		if err != nil {
			prop.Summary = "trade PnL aggregation overflow"
			prop.Counterexample = fmt.Sprintf("trade PnL sum overflow: %v", err)
			return prop, netExcess, rfEnd, finalEq
		}
		if ep.NetPnL.Ticks() > maxSingleEpisode ||
			(ep.NetPnL.Ticks() == maxSingleEpisode && !ep.EntryDate.IsZero() && (maxEpDate.IsZero() || ep.EntryDate.Before(maxEpDate))) {
			maxSingleEpisode = ep.NetPnL.Ticks()
			maxEpDate = ep.EntryDate
		}
		sum, err := fixed.CheckedAdd(bySymbol[ep.Symbol], ep.NetPnL.Ticks())
		if err != nil {
			prop.Summary = "symbol PnL aggregation overflow"
			prop.Counterexample = fmt.Sprintf("symbol=%s overflow: %v", ep.Symbol, err)
			return prop, netExcess, rfEnd, finalEq
		}
		bySymbol[ep.Symbol] = sum
		if prevD, ok := symFirstDate[ep.Symbol]; !ok || (!ep.EntryDate.IsZero() && (prevD.IsZero() || ep.EntryDate.Before(prevD))) {
			symFirstDate[ep.Symbol] = ep.EntryDate
		}
	}
	syms := make([]string, 0, len(bySymbol))
	for sym := range bySymbol {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	var maxSymbolNetPnL int64
	var maxSymDate timeline.Date
	for _, sym := range syms {
		symSum := bySymbol[sym]
		symDate := symFirstDate[sym]
		if symSum > maxSymbolNetPnL ||
			(symSum == maxSymbolNetPnL && !symDate.IsZero() && (maxSymDate.IsZero() || symDate.Before(maxSymDate))) {
			maxSymbolNetPnL = symSum
			maxSymDate = symDate
		}
	}
	top1Ticks := maxSingleEpisode
	top1Date := maxEpDate
	if maxSymbolNetPnL > maxSingleEpisode {
		top1Ticks = maxSymbolNetPnL
		top1Date = maxSymDate
	} else if maxSymbolNetPnL == maxSingleEpisode {
		if !maxSymDate.IsZero() && (top1Date.IsZero() || maxSymDate.Before(top1Date)) {
			top1Date = maxSymDate
		}
	}
	remainingTradePnL, err := fixed.CheckedSub(totalTradePnL, top1Ticks)
	if err != nil {
		prop.Summary = "drop-top-1 trade PnL overflow"
		prop.Counterexample = fmt.Sprintf("drop-top-1 trade PnL overflow: %v", err)
		return prop, netExcess, rfEnd, finalEq
	}
	top1MaxInterest := computeWindfallMaxInterest(top1Ticks, cfg.IdleCashRateBps, top1Date, baseRes.EquityCurve)
	top1WithInterest, err := fixed.CheckedAdd(top1Ticks, top1MaxInterest)
	if err != nil {
		prop.Summary = "drop-top-1 interest aggregation overflow"
		prop.Counterexample = fmt.Sprintf("drop-top-1 interest overflow: %v", err)
		return prop, netExcess, rfEnd, finalEq
	}
	remainingExcess, err := fixed.CheckedSub(netExcess, top1WithInterest)
	if err != nil {
		prop.Summary = "drop-top-1 excess overflow"
		prop.Counterexample = fmt.Sprintf("drop-top-1 excess overflow: %v", err)
		return prop, netExcess, rfEnd, finalEq
	}
	if len(baseRes.TradePnLs) < 2 || remainingTradePnL <= 0 || remainingExcess <= 0 {
		prop.Summary = "edge depends on single top-1 outlier episode"
		prop.Counterexample = fmt.Sprintf("episodes=%d symbols=%d excess=%s top1=%s top1_int=%s rem_trade_pnl=%s remaining=%s",
			len(baseRes.TradePnLs), len(bySymbol), fixed.FormatDecimal(netExcess), fixed.FormatDecimal(top1Ticks),
			fixed.FormatDecimal(top1MaxInterest), fixed.FormatDecimal(remainingTradePnL), fixed.FormatDecimal(remainingExcess))
		return prop, netExcess, rfEnd, finalEq
	}

	prop.Passed = true
	prop.Summary = fmt.Sprintf("excess=%s survives +1bar(%s), 2x_cost(%s), drop_top1(%s)",
		fixed.FormatDecimal(netExcess),
		fixed.FormatDecimal(delayExcess),
		fixed.FormatDecimal(costExcess),
		fixed.FormatDecimal(remainingExcess),
	)
	return prop, netExcess, rfEnd, finalEq
}

func judgeUnseenProof(req TrialRequest, effectiveM int, devAppendix eval.AppendixStats, pre holdoutPrecheck) (Proposition, *HoldoutMetrics) {
	prop, ok := checkDevP4Preconditions(req, effectiveM, devAppendix, pre)
	if !ok {
		return prop, nil
	}
	prereg := strings.TrimSpace(req.PreregSHA256)
	hyp := strings.TrimSpace(req.HypothesisID)
	if !req.UnlockHoldout || req.HoldoutStream == nil {
		prop.Summary = "dev-only check passed M-deflated DSR; holdout remains sealed"
		prop.Counterexample = fmt.Sprintf("holdout sealed at M=%d (DSR=%.4f)", effectiveM, devAppendix.DSR)
		return prop, nil
	}

	sess, err := openSingleUseHoldoutSession(prereg, hyp)
	if err != nil {
		prop.Summary = "holdout session open failed"
		prop.Counterexample = err.Error()
		return prop, nil
	}
	defer sess.Close()

	holdCfg := req.Config
	holdCfg.HoldoutStart = req.Config.HoldoutStart
	holdCfg.StopAfterDecision = timeline.DecisionTime{}
	holdCfg.AuthorizeHoldout(sess)

	holdRes, err := engine.Run(req.HoldoutStream, req.StrategyFactory(), holdCfg)
	if err != nil {
		prop.Summary = "holdout run failed"
		prop.Counterexample = err.Error()
		return prop, nil
	}

	baseHoldCfg := req.Config
	baseHoldCfg.HoldoutStart = req.Config.HoldoutStart
	baseHoldCfg.StopAfterDecision = timeline.DecisionTime{}

	h1 := judgeCausalityWithHoldout(req.HoldoutStream, req.StrategyFactory, baseHoldCfg, holdRes, prereg, hyp)
	h2 := judgeAccountingAndFills(holdRes)
	h3, hExcess, hRFEnd, hFinalEq := judgeRealEdgeAndFragilityWithHoldout(req.HoldoutStream, req.StrategyFactory, baseHoldCfg, holdRes, prereg, hyp)
	hm := &HoldoutMetrics{
		Evaluated:        true,
		NetExcessTicks:   hExcess,
		RiskFreeEndTicks: hRFEnd,
		FinalEquityTicks: hFinalEq,
		Appendix:         buildAppendix(*holdRes, baseHoldCfg.IdleCashRateBps, effectiveM),
	}

	if !h1.Passed {
		prop.Summary = "holdout failed causality"
		prop.Counterexample = h1.Counterexample
		return prop, hm
	}
	if !h2.Passed {
		prop.Summary = "holdout failed conservation"
		prop.Counterexample = h2.Counterexample
		return prop, hm
	}
	if !h3.Passed {
		prop.Summary = "holdout failed real edge & fragility"
		prop.Counterexample = h3.Counterexample
		return prop, hm
	}
	if hm.Appendix.DSR < MinDeflatedSharpeProb {
		prop.Summary = fmt.Sprintf("holdout deflated sharpe DSR=%.4f < %.2f at M=%d", hm.Appendix.DSR, MinDeflatedSharpeProb, effectiveM)
		prop.Counterexample = fmt.Sprintf("holdout DSR=%.4f below threshold %.2f at M=%d", hm.Appendix.DSR, MinDeflatedSharpeProb, effectiveM)
		return prop, hm
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("single-shot holdout PROVEN (M=%d, DSR=%.4f, holdout_DSR=%.4f, prereg=%s, excess=%s)", effectiveM, devAppendix.DSR, hm.Appendix.DSR, prereg[:min(8, len(prereg))], fixed.FormatDecimal(hExcess))
	return prop, hm
}

func buildAppendix(res engine.RunResult, idleRateBps fixed.Bps, trialsM int) eval.AppendixStats {
	st := eval.AppendixStats{
		TotalTrades:   len(res.TradePnLs),
		RejectedCount: len(res.RejectedOrders),
	}
	posPnLs := make([]float64, 0, len(res.TradePnLs))
	for _, tr := range res.TradePnLs {
		if tr.NetPnL.Ticks() > 0 {
			st.WinningTrades++
			posPnLs = append(posPnLs, float64(tr.NetPnL.Ticks())/float64(fixed.Scale))
		}
	}
	if st.TotalTrades > 0 {
		st.WinRate = float64(st.WinningTrades) / float64(st.TotalTrades)
	}
	st.PnLHHI = eval.HHI(posPnLs)
	n := len(res.EquityCurve)
	eq := make([]float64, n)
	dates := make([]timeline.Date, n)
	equityTicks := make([]int64, n)
	for i, pt := range res.EquityCurve {
		dates[i] = pt.Date
		equityTicks[i] = pt.Equity.Ticks()
		eq[i] = float64(pt.Equity.Ticks()) / float64(fixed.Scale)
	}
	if mdd, err := eval.MaxDrawdown(eq); err == nil {
		st.MaxDrawdown = mdd
	}
	if len(res.Fills) > 0 {
		excess, periodsPerYear := eval.DailyExcessReturns(dates, equityTicks, idleRateBps)
		if len(excess) >= 2 && periodsPerYear > 0 {
			st.AnnualSharpe = eval.AnnualizedSharpe(excess, periodsPerYear)
			st.DSR = eval.DSR(excess, max(1, trialsM), 0)
		}
	}
	return st
}

func FormatVerdict(v Verdict) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "VERDICT: %s | Strategy=%s | Hypothesis=%s | M=%d | Prereg=%s\n", v.Status, v.StrategyName, v.HypothesisID, v.CumulativeTrialsM, v.PreregSHA256)
	for _, p := range v.Propositions {
		mark := "FALSE"
		if p.Passed {
			mark = "TRUE "
		}
		fmt.Fprintf(&sb, "  [%s] P%d %s: %s\n", mark, p.Index, p.Name, p.Summary)
		if !p.Passed && p.Counterexample != "" {
			fmt.Fprintf(&sb, "          -> Counterexample: %s\n", p.Counterexample)
		}
	}
	return sb.String()
}
