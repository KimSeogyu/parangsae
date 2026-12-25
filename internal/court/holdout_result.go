package court

import (
	"slices"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

const holdoutNotEvaluated = "HOLDOUT_NOT_EVALUATED"

type holdoutResultInput struct {
	trialLogPath string
	anchor       forward.TrialLogAnchor
	status       string
	verdictSHA   string
	propsPassed  []string
	trialsM      int
	date         string
}

func recordHoldoutResultV2(in holdoutResultInput) error {
	passed := in.propsPassed
	if passed == nil {
		passed = []string{}
	}
	verdictSHA := in.verdictSHA
	if in.status == holdoutNotEvaluated {
		verdictSHA = ""
		passed = []string{}
	}
	_, err := forward.RecordHoldoutResultV2(in.trialLogPath, forward.HoldoutResultV2{
		ResultOfSeq:        in.anchor.TrialSeq,
		UnlockRecordSHA256: in.anchor.RecordSHA256,
		VerdictStatus:      in.status,
		VerdictSHA256:      verdictSHA,
		PropositionsPassed: passed,
		CumulativeTrialsM:  in.trialsM,
		Date:               in.date,
	})
	return err
}

type holdoutSignInput struct {
	in          holdoutEvalInput
	anchor      forward.TrialLogAnchor
	holdMetrics forward.ReceiptMetrics
	status      string
	payload     forward.ReceiptPayloadV2
}

func signAndCloseHoldoutResult(req holdoutSignInput) (*forward.SignedReceiptV2, error) {
	ec := req.in.ec
	if req.status == StatusProvenValid {
		prep, err := prepareSignedPayload(ec.req.ReceiptSigner, req.payload, nowFunc(ec.req)())
		if err != nil {
			return nil, err
		}
		if err := recordHoldoutResultV2(holdoutResultInput{
			trialLogPath: ec.req.TrialLog.path, anchor: req.anchor, status: StatusProvenValid,
			verdictSHA: prep.sha256, propsPassed: req.payload.PropositionsPassed,
			trialsM: ec.effectiveM, date: ec.trialDate,
		}); err != nil {
			return nil, err
		}
		_ = req.holdMetrics
		return signCanonicalReceipt(ec.req.ReceiptSigner, prep)
	}
	_, sha, err := canonicalReceiptPayload(req.payload)
	if err != nil {
		return nil, err
	}
	if err := recordHoldoutResultV2(holdoutResultInput{
		trialLogPath: ec.req.TrialLog.path, anchor: req.anchor, status: StatusRefuted,
		verdictSHA: sha, propsPassed: req.payload.PropositionsPassed,
		trialsM: ec.effectiveM, date: ec.trialDate,
	}); err != nil {
		return nil, err
	}
	return unsignedReceipt(req.payload), nil
}

type holdoutSkipInput struct {
	in          holdoutEvalInput
	anchor      forward.TrialLogAnchor
	holdMetrics *forward.ReceiptMetrics
	summary     string
	ce          string
}

func recordHoldoutNotEvaluatedWithMetrics(req holdoutSkipInput) (Verdict, error) {
	ec := req.in.ec
	p4 := forward.PropositionSummary{ID: "P4", Summary: req.summary, Counterexample: req.ce}
	props := []forward.PropositionSummary{req.in.devProps[0], req.in.devProps[1], req.in.devProps[2], p4}
	if err := recordHoldoutResultV2(holdoutResultInput{
		trialLogPath: ec.req.TrialLog.path, anchor: req.anchor, status: holdoutNotEvaluated,
		trialsM: ec.effectiveM, date: ec.trialDate,
	}); err != nil {
		return Verdict{}, err
	}
	payload := buildReceiptPayload(receiptPayloadInput{
		ec: ec, status: StatusRefuted, props: props, metrics: req.in.devMetrics,
		holdMetrics: req.holdMetrics, anchor: &req.anchor, isHoldout: true,
	})
	return Verdict{
		Status: StatusRefuted, Propositions: props, Metrics: req.in.devMetrics,
		HoldoutMetrics: req.holdMetrics, Receipt: unsignedReceipt(payload),
		DevEquityCurve: req.in.baseRes.EquityCurve, UnderlyingPnL: req.in.baseRes.UnderlyingPnL,
		FirstFillUs: req.in.baseRes.FirstFillUs, RejectedCount: req.in.baseRes.RejectedCount,
		QuarantinedDisclosures: payload.QuarantinedDisclosures,
	}, nil
}

func firstHoldoutFailSummary(props [3]forward.PropositionSummary, p4 forward.PropositionSummary) (string, string) {
	if !props[0].Passed {
		return "holdout failed causality", props[0].Counterexample
	}
	if !props[1].Passed {
		return "holdout failed conservation", props[1].Counterexample
	}
	if !props[2].Passed {
		return "holdout failed real edge & fragility", props[2].Counterexample
	}
	return p4.Summary, p4.Counterexample
}

func buildReceiptPayload(in receiptPayloadInput) forward.ReceiptPayloadV2 {
	ec := in.ec
	passed := make([]string, 0, len(in.props))
	for _, p := range in.props {
		if p.Passed {
			passed = append(passed, p.ID)
		}
	}
	holdSHA := ""
	if ec.holdMeta != nil {
		holdSHA = ec.holdMeta.ManifestSHA256
	}
	initRep := ec.devInitReporting
	if in.isHoldout && ec.holdInitReporting.Sign() > 0 {
		initRep = ec.holdInitReporting
	}
	quarantined := mergeQuarantinedDisclosures(ec.devMeta, ec.holdMeta)
	if quarantined == nil {
		quarantined = []forward.QuarantinedDisclosureMeta{}
	}
	return forward.ReceiptPayloadV2{
		Track: ec.req.Track, VerdictStatus: in.status, PropositionsPassed: passed,
		Propositions: in.props, Metrics: in.metrics, HoldoutMetrics: in.holdMetrics,
		AuditMetrics: in.auditMetrics, CumulativeTrialsM: max(1, ec.effectiveM),
		HypothesisID: ec.hyp, StrategyID: ec.strategyID, SelectsByFilings: ec.req.SelectsByFilings,
		CanonicalSpecSHA256: ec.canonicalSpecSHA, CourtCodeVersion: forward.CourtCodeVersion,
		StrategyCodeSHA256: ec.req.StrategyCodeSHA256, AssetSpecCodeSHA256: ec.assetSpecSHA,
		PreregSHA256: ec.preregSHA, DevManifestSHA256: ec.devMeta.ManifestSHA256,
		HoldoutManifestSHA256: holdSHA, TrialLogAnchor: in.anchor,
		UniverseSpecSHA256: ec.universeInfo.specSHA256, AssetClass: ec.req.AssetClass,
		Universe: ec.universeInfo.universe, InstrumentRealms: ec.universeInfo.realms,
		InitialCapital:          stringInitialCapitalMap(ec.req.InitialCapital),
		InitialCapitalReporting: initRep.String(), ReportingCurrency: ec.req.ReportingCurrency,
		BarInterval: ec.devMeta.BarInterval, EvalReturnInterval: ec.req.EvalReturnInterval,
		LiquidityPolicy: ec.liquidityPolicy, MaxParticipationBps: ec.req.MaxParticipationBps,
		CostModel: ec.universeInfo.costModel, QuarantinedDisclosures: quarantined,
		HoldoutStart: ec.req.HoldoutStart, HoldoutEnd: ec.req.HoldoutEnd,
	}
}

func recordTrialRow1(ec *evalContext, status, devSRAnnual string, unlockHoldout bool) (forward.TrialLogAnchor, error) {
	holdSHA := ""
	if ec.holdMeta != nil {
		holdSHA = ec.holdMeta.ManifestSHA256
	}
	return forward.RecordTrialV2(ec.req.TrialLog.path, forward.TrialRecordV2{
		AssetClass: ec.req.AssetClass, HypothesisID: ec.hyp, StrategyID: ec.strategyID,
		SelectsByFilings: ec.req.SelectsByFilings, CanonicalSpecSHA256: ec.canonicalSpecSHA,
		PreregSHA256: ec.preregSHA, DevManifestSHA256: ec.devMeta.ManifestSHA256,
		HoldoutUnlocked: unlockHoldout, HoldoutManifestSHA256: holdSHA,
		HoldoutStart: ec.req.HoldoutStart, HoldoutEnd: ec.req.HoldoutEnd,
		InstrumentRealms: ec.universeInfo.realms, InitialCapital: stringInitialCapitalMap(ec.req.InitialCapital),
		ReportingCurrency: ec.req.ReportingCurrency, LiquidityPolicy: ec.liquidityPolicy,
		MaxParticipationBps: ec.req.MaxParticipationBps, UniverseSpecSHA256: ec.universeInfo.specSHA256,
		CostModel: ec.universeInfo.costModel, CourtCodeVersion: forward.CourtCodeVersion,
		StrategyCodeSHA256: ec.req.StrategyCodeSHA256, AssetSpecCodeSHA256: ec.assetSpecSHA,
		BarInterval: ec.devMeta.BarInterval, EvalReturnInterval: ec.req.EvalReturnInterval,
		PeriodsPerYear: formatPeriodsPerYear(ec.cal, ec.req.EvalReturnInterval, ec.devPeriodsPerYear),
		DevSRAnnual:    devSRAnnual, Status: status, Date: ec.trialDate,
	}, ec.req.TrialLog.canonical)
}

func formatPeriodsPerYear(cal spec.Calendar, interval spec.ReturnInterval, observed float64) string {
	if observed > 0 {
		if s, err := eval.FormatStatFloat(observed); err == nil {
			return s
		}
	}
	if cal != nil && cal.Is24x7() {
		if interval == spec.ReturnInterval1H {
			return "8760"
		}
		return "365"
	}
	if cal != nil && cal.Name() == "NYSE" {
		return "252"
	}
	return "250"
}

func stringInitialCapitalMap(caps map[spec.Realm]map[spec.AssetID]fixed.Int128) map[spec.Realm]map[spec.AssetID]string {
	out := make(map[spec.Realm]map[spec.AssetID]string, len(caps))
	for r, assets := range caps {
		m := make(map[spec.AssetID]string, len(assets))
		for a, amt := range assets {
			m[a] = amt.String()
		}
		out[r] = m
	}
	return out
}

func mergeQuarantinedDisclosures(devMeta forward.ManifestMeta, holdMeta *forward.ManifestMeta) []forward.QuarantinedDisclosureMeta {
	seen := make(map[string]forward.QuarantinedDisclosureMeta)
	add := func(items []forward.QuarantinedDisclosureMeta) {
		for _, q := range items {
			seen[q.Family+"|"+q.RceptNo] = forward.QuarantinedDisclosureMeta{
				RceptNo: q.RceptNo, Family: q.Family, UnreadFields: slices.Clone(q.UnreadFields),
			}
		}
	}
	add(devMeta.QuarantinedDisclosures)
	if holdMeta != nil {
		add(holdMeta.QuarantinedDisclosures)
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]forward.QuarantinedDisclosureMeta, 0, len(keys))
	for _, k := range keys {
		out = append(out, seen[k])
	}
	return out
}
