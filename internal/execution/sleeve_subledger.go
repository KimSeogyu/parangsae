package execution

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const SystemSleeveID = "SYSTEM"

type SleeveConfigEntry struct {
	SleeveID          string                `json:"sleeve_id"`
	StrategyID        string                `json:"strategy_id"`
	ReceiptPath       string                `json:"receipt_path"`
	TrialLogPath      string                `json:"trial_log_path"`
	Universe          []spec.InstrumentID   `json:"universe"`
	Boards            map[string]spec.Board `json:"boards,omitempty"`
	ReportingCurrency spec.AssetID          `json:"reporting_currency"`
	BarInterval       string                `json:"bar_interval"`
	DetailTy          []string              `json:"detail_ty,omitempty"`
	AllocatedCapital  MoneyLimit            `json:"allocated_capital"`
	MaxOrderNotional  MoneyLimit            `json:"max_order_notional"`
	MaxDailyLoss      MoneyLimit            `json:"max_daily_loss"`
	MaxSlippageBps    fixed.Bps             `json:"max_slippage_bps"`
}

type SleevesConfigDoc struct {
	SchemaVersion int                 `json:"schema_version"`
	Realm         spec.Realm          `json:"realm"`
	Sleeves       []SleeveConfigEntry `json:"sleeves"`
}

type SleeveHost struct {
	SleeveID            string
	StrategyID          string
	State               *runtime.RuntimeState
	Universe            []spec.InstrumentID
	Boards              map[spec.InstrumentID]spec.Board
	AllocatedCapital    MoneyLimit
	MaxOrderNotional    MoneyLimit
	MaxDailyLoss        MoneyLimit
	MaxSlippageBps      fixed.Bps
	Watchdog            *Watchdog
	CanonicalSpecSHA256 string
	StrategyCodeSHA256  string
	CapitalCap          MoneyLimit
	StartAvailUs        int64
}

type MultiSleeveHost struct {
	Realm             spec.Realm
	PhysicalGL        *ledger.GLControl
	Sleeves           map[string]*SleeveHost
	SystemState       *runtime.RuntimeState
	Interner          spec.MutableInterner
	Registry          *spec.Registry
	FX                ledger.FXLookup
	Queue             *PendingDispatchQueue
	AppliedEventIDs   map[string]int64
	AssetSpecProvider spec.AssetSpecProvider
	AlertSink         AlertSink
}

func ParseSleevesConfig(path string, expectedRealm spec.Realm) (SleevesConfigDoc, error) {
	f, err := os.Open(path)
	if err != nil {
		return SleevesConfigDoc{}, UsageError(fmt.Sprintf("open sleeves config: %v", err))
	}
	defer func() { _ = f.Close() }()
	var doc SleevesConfigDoc
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return SleevesConfigDoc{}, UsageError(fmt.Sprintf("parse sleeves config: %v", err))
	}
	if err := validateSleevesConfigDoc(doc, expectedRealm); err != nil {
		return SleevesConfigDoc{}, err
	}
	return doc, nil
}

func validateSleevesConfigDoc(doc SleevesConfigDoc, expectedRealm spec.Realm) error {
	if doc.SchemaVersion != 1 {
		return UsageError(fmt.Sprintf("unsupported sleeves config schema_version %d", doc.SchemaVersion))
	}
	if expectedRealm != (spec.Realm{}) && doc.Realm != expectedRealm {
		return UsageError(fmt.Sprintf("sleeves config realm %s mismatch expected %s", doc.Realm, expectedRealm))
	}
	if doc.Realm == (spec.Realm{}) {
		return UsageError("sleeves config realm required")
	}
	if len(doc.Sleeves) == 0 {
		return UsageError("sleeves config must contain at least one sleeve")
	}
	seen := make(map[string]bool, len(doc.Sleeves))
	for _, entry := range doc.Sleeves {
		if err := validateSleeveEntry(entry, seen); err != nil {
			return err
		}
	}
	return nil
}

func validateSleeveEntry(entry SleeveConfigEntry, seen map[string]bool) error {
	if entry.SleeveID == "" || entry.SleeveID == SystemSleeveID {
		return UsageError(fmt.Sprintf("invalid sleeve_id %q", entry.SleeveID))
	}
	if seen[entry.SleeveID] {
		return UsageError(fmt.Sprintf("duplicate sleeve_id %q", entry.SleeveID))
	}
	seen[entry.SleeveID] = true
	if entry.StrategyID == "" || len(entry.Universe) == 0 {
		return UsageError(fmt.Sprintf("sleeve %q missing strategy_id or universe", entry.SleeveID))
	}
	if entry.AllocatedCapital.Asset == "" || entry.AllocatedCapital.Amount.Sign() < 0 {
		return UsageError(fmt.Sprintf("sleeve %q invalid allocated_capital", entry.SleeveID))
	}
	return nil
}

func NewMultiSleeveHost(realm spec.Realm, reg *spec.Registry, interner spec.MutableInterner, provider spec.AssetSpecProvider) (*MultiSleeveHost, error) {
	if reg == nil || interner == nil {
		return nil, UsageError("registry and interner required for MultiSleeveHost")
	}
	rule := lookupMarginRule(provider, realm.VenueID)
	physGL, err := ledger.NewGLControl(realm, reg, interner, rule)
	if err != nil {
		return nil, err
	}
	sysSt, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: SystemSleeveID,
		AssetSpecProvider: provider,
		MarginRules:       map[spec.VenueID]spec.MarginRule{realm.VenueID: rule},
	}, noopFlattenStrategy{})
	if err != nil {
		return nil, err
	}
	return &MultiSleeveHost{
		Realm:             realm,
		PhysicalGL:        physGL,
		Sleeves:           make(map[string]*SleeveHost),
		SystemState:       sysSt,
		Interner:          interner,
		Registry:          reg,
		FX:                NewFXLookup(nil, 0),
		Queue:             NewPendingDispatchQueue(),
		AppliedEventIDs:   make(map[string]int64),
		AssetSpecProvider: provider,
	}, nil
}

func (h *MultiSleeveHost) SortedSleeveIDs() []string {
	ids := make([]string, 0, len(h.Sleeves))
	for sid := range h.Sleeves {
		ids = append(ids, sid)
	}
	slices.Sort(ids)
	return ids
}

func (h *MultiSleeveHost) AllInstruments() []spec.InstrumentID {
	seen := make(map[spec.InstrumentID]bool)
	for _, sid := range h.SortedSleeveIDs() {
		for _, id := range h.Sleeves[sid].Universe {
			seen[id] = true
		}
	}
	out := make([]spec.InstrumentID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	return sortedIDs(out)
}

func (h *MultiSleeveHost) CommitAndStepControl(wal *FramedLog, f timeline.Fact, walKind string, stateAfter spec.OrderState) error {
	meta, _ := f.ControlMeta()
	if meta.SleeveID != "" {
		if sl, ok := h.Sleeves[meta.SleeveID]; ok {
			return h.commitAndStepSingleSleeve(wal, sl, f, WALTransition{Kind: walKind, After: stateAfter})
		}
	}
	if meta.SleeveID == SystemSleeveID && h.SystemState != nil {
		return h.commitAndStepSystemSleeve(wal, f, WALTransition{Kind: walKind, After: stateAfter})
	}
	if wal != nil {
		rec, err := EncodeFactWALRecord(f, WALTransition{Kind: walKind, After: stateAfter}, h.Interner)
		if err != nil {
			return err
		}
		if _, err := wal.AppendAndSync(rec); err != nil {
			return err
		}
	}
	return h.stepFactIntoAccount(f)
}

func (h *MultiSleeveHost) commitAndStepSystemSleeve(wal *FramedLog, f timeline.Fact, tr WALTransition) error {
	if wal != nil {
		rec, err := EncodeFactWALRecord(f, tr, h.Interner)
		if err != nil {
			return err
		}
		if _, err := wal.AppendAndSync(rec); err != nil {
			return err
		}
	}
	_, err := runtime.Step(h.SystemState, f)
	return err
}

func (h *MultiSleeveHost) commitAndStepSingleSleeve(wal *FramedLog, sl *SleeveHost, f timeline.Fact, tr WALTransition) error {
	meta, _ := f.ControlMeta()
	if meta.ClientOrderID != "" {
		if wo, ok := sl.State.OrderIncludingTerminal(meta.ClientOrderID); ok {
			tr.Before = wo.State
		}
	}
	if meta.SleeveID == SystemSleeveID && h.SystemState != nil {
		return h.commitAndStepSystemSleeve(wal, f, tr)
	}
	if wal != nil {
		rec, err := EncodeFactWALRecord(f, tr, h.Interner)
		if err != nil {
			return err
		}
		if _, err := wal.AppendAndSync(rec); err != nil {
			return err
		}
	}
	return h.stepFactIntoSleeve(sl, f)
}

func (h *MultiSleeveHost) stepFactIntoSleeve(sl *SleeveHost, f timeline.Fact) error {
	var fillWo *runtime.WorkingOrderView
	if f.Kind == timeline.FactOrderFill {
		meta, _ := f.ControlMeta()
		if wo, ok := sl.State.OrderIncludingTerminal(meta.ClientOrderID); ok {
			cp := wo
			fillWo = &cp
		}
	}
	out, err := runtime.Step(sl.State, f)
	if err != nil {
		return err
	}
	if fillWo != nil && len(out.Journal) > 0 {
		epID := out.Journal[0].EpisodeID
		return h.mirrorFillToPhysicalGL(sl, fillReq{wo: *fillWo, f: f, episodeID: epID})
	}
	return nil
}

func (h *MultiSleeveHost) stepFactIntoAccount(f timeline.Fact) error {
	if f.Kind == timeline.FactRiskControlEvent {
		meta, _ := f.ControlMeta()
		if handled, err := h.handleAccountControlFact(f, meta); handled {
			return err
		}
	}
	if f.Kind == timeline.FactCorpAction {
		return h.applyCorpActionMultiSleeve(f)
	}
	return h.stepFactIntoAllSleeves(f)
}

func (h *MultiSleeveHost) handleAccountControlFact(f timeline.Fact, meta timeline.ControlMeta) (bool, error) {
	switch meta.ReasonCode {
	case "bootstrap":
		return true, h.applyMultiSleeveBootstrap(f, meta)
	case "external_cashflow", "settlement_matured", "borrow_fee_settled", "interest_settled":
		return true, h.applyAccountLedgerFact(f, meta)
	default:
		return false, nil
	}
}

func (h *MultiSleeveHost) stepFactIntoAllSleeves(f timeline.Fact) error {
	for _, sid := range h.SortedSleeveIDs() {
		sf := f
		if sf.Kind == timeline.FactHorizonWatermark && (sf.Flags&timeline.FactFlagDecisionBarrier) != 0 {
			if ShouldSuppressBarrierForSleeve(h, sid) {
				sf.Flags &^= timeline.FactFlagDecisionBarrier
			}
		}
		if _, err := runtime.Step(h.Sleeves[sid].State, sf); err != nil {
			return err
		}
	}
	return nil
}
