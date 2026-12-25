package runtime

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrUnknownRiskControlReason = errors.New("runtime: unknown risk control reason code")

type Hash32 [32]byte

func (h Hash32) String() string                { return hex.EncodeToString(h[:]) }
func (h Hash32) MarshalText() ([]byte, error)  { return []byte(h.String()), nil }
func (h *Hash32) UnmarshalText(b []byte) error { p, err := ParseHash32(string(b)); *h = p; return err }

func ParseHash32(raw string) (Hash32, error) {
	var out Hash32
	if len(raw) != 64 {
		return out, fmt.Errorf("runtime: invalid Hash32 length %d", len(raw))
	}
	for i := 0; i < 64; i++ {
		if c := raw[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return out, fmt.Errorf("runtime: invalid Hash32 hex %q", raw)
		}
	}
	b, err := hex.DecodeString(raw)
	copy(out[:], b)
	return out, err
}

type HashCheckpoint struct {
	AvailUs          int64
	Hash             Hash32
	IsDecision       bool
	HasStateMutation bool
}

type TelemetrySink interface {
	OnStep(availUs int64, hash Hash32, isDecision, hasStateMutation bool)
	OnJournal(entry ledger.JournalEntry)
	OnReject(reasonCode string, env spec.CorrelationEnvelope)
}

type UnderlyingPnL struct {
	UnderlyingCode             string
	RealizedNetPnL             fixed.Int128
	FundingAndDiv              fixed.Int128
	EndOpenMTMPnL              fixed.Int128
	NetCashFlowRFInt           fixed.Int128
	MaxEpisodePnL              fixed.Int128
	MaxEpisodeNetCashFlowRFInt fixed.Int128
}

type TerminalPositionMark struct {
	Realm                     spec.Realm
	InstrumentID              spec.InstrumentID
	Qty                       fixed.Int128
	LastMarkAvailUs           int64
	VerifiedRaw               bool
	ZeroBasisEntitlement      bool
	GrantAvailUs              int64
	UnderlyingInstrumentID    spec.InstrumentID
	UnderlyingLastMarkAvailUs int64
}

type RunResult struct {
	EquityCurve                []timeline.EquityPoint
	UnderlyingPnL              map[string]UnderlyingPnL
	PrefixCheckpoints          []HashCheckpoint
	PrefixRollingHash          Hash32
	RunEndAvailUs              int64
	SentOrderCount             int
	TradeCount                 int
	WinningTradeCount          int
	FillCount                  int
	TotalFillNotionalReporting fixed.Int128
	FirstFillUs                int64
	RejectedCount              int
	RejectReasonCounts         map[string]int
	AllFillsVerifiedRaw        bool
	ConservationOK             bool
	ConservationErr            string
	LiquidationCount           int
	BankruptRealms             []spec.Realm
	TerminalOpenPositions      []TerminalPositionMark
	RollingHash                Hash32
}

type checkpointCollector struct {
	all []HashCheckpoint
}

func (c *checkpointCollector) record(ts int64, h Hash32, isDec, hasMut bool) {
	if isDec || hasMut {
		c.all = append(c.all, HashCheckpoint{AvailUs: ts, Hash: h, IsDecision: isDec, HasStateMutation: hasMut})
	}
}

func (c *checkpointCollector) compact() []HashCheckpoint {
	n := len(c.all)
	if n <= 32 {
		return slices.Clone(c.all)
	}
	step := max(1, n/16)
	var out []HashCheckpoint
	for i := 0; i < n-1; i++ {
		if i == 0 || i%step == 0 || c.all[i].IsDecision {
			out = append(out, c.all[i])
		}
	}
	return append(out, c.all[n-1])
}

type controlMutation struct {
	reasonCode, realmKey, sleeveID string
	controlSource                  uint8
	rawJSON                        []byte
}

type hashWriter struct{ h hash.Hash }

func (w hashWriter) str(s string) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(len(s)))
	w.h.Write(b[:])
	w.h.Write([]byte(s))
}
func (w hashWriter) u64(v uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	w.h.Write(b[:])
}
func (w hashWriter) boolB(v bool) {
	b := byte(0)
	if v {
		b = 1
	}
	w.h.Write([]byte{b})
}
func (w hashWriter) i128(v fixed.Int128) { b := v.Bytes16(); w.h.Write(b[:]) }
func (w hashWriter) corr(c spec.CorrelationEnvelope) {
	for _, s := range [7]string{c.Realm.String(), c.SleeveID, c.InstrumentID.String(), c.IntentID, c.ClientOrderID, c.VenueOrderID, c.VenueFillID} {
		w.str(s)
	}
	w.u64(uint64(c.DecisionTimeUs))
	w.str(c.JournalEntryID)
}

func computeRollingHash(prev Hash32, availUs int64, out StepOutput, ctrl *controlMutation) Hash32 {
	w := hashWriter{h: sha256.New()}
	w.h.Write(prev[:])
	w.u64(uint64(availUs))
	w.u64(uint64(len(out.Intents)))
	for _, bi := range out.Intents {
		in := bi.Intent
		for _, s := range [9]string{bi.ClientOrderID, in.IntentID, in.TargetClientOrderID, in.Realm.String(), in.SleeveID, in.InstrumentID.String(), string(in.Side), string(in.OrderType), string(in.TIF)} {
			w.str(s)
		}
		w.h.Write([]byte{byte(in.Action)})
		w.i128(in.Qty)
		w.i128(in.LimitPrice)
		w.i128(in.StopPrice)
		w.boolB(in.ReduceOnly)
		w.str(in.LocateID)
	}
	hashJournalsAndRejects(w, out)
	w.boolB(out.Halted)
	if ctrl != nil {
		w.str(ctrl.reasonCode)
		w.h.Write([]byte{ctrl.controlSource})
		w.str(ctrl.realmKey)
		w.str(ctrl.sleeveID)
		w.u64(uint64(len(ctrl.rawJSON)))
		w.h.Write(ctrl.rawJSON)
	}
	var next Hash32
	copy(next[:], w.h.Sum(nil))
	return next
}

func hashJournalsAndRejects(w hashWriter, out StepOutput) {
	w.u64(uint64(len(out.Journal)))
	for _, je := range out.Journal {
		w.u64(je.Seq)
		w.u64(uint64(je.AvailUs))
		w.str(je.Kind)
		w.u64(je.EpisodeID)
		w.corr(je.Correlation)
		w.u64(uint64(len(je.Lines)))
		for _, ln := range je.Lines {
			for _, s := range [5]string{ln.Key.Realm.String(), ln.Key.SleeveID, string(ln.Key.AssetID), ln.Key.InstrumentID.String(), string(ln.Key.Bucket)} {
				w.str(s)
			}
			w.i128(ln.Debit)
			w.i128(ln.Credit)
		}
	}
	w.u64(uint64(len(out.Rejects)))
	for _, r := range out.Rejects {
		w.str(r.ReasonCode)
		w.corr(r.Correlation)
	}
}

type MarkSnapshot = ledger.MarkQuote

type FXSnapshot struct {
	Rate    fixed.Int128 `json:"rate"`
	TsUtcUs int64        `json:"ts_utc_us"`
}

type DailyPnLBaseline struct {
	RolloverDate             string       `json:"rollover_date"`
	RolloverTsUtcUs          int64        `json:"rollover_ts_utc_us"`
	EquityRollover           fixed.Int128 `json:"equity_rollover"`
	NetExternalCashFlowToday fixed.Int128 `json:"net_external_cashflow_today"`
	DailyLossBreached        bool         `json:"daily_loss_breached"`
}

type AppliedFillRecord struct {
	FillIDs      []string `json:"fill_ids"`
	VenueOrderID string   `json:"venue_order_id,omitempty"`
	TerminalAtUs int64    `json:"terminal_at_us"`
}

type HaltReasonMask uint16

const (
	HaltReconcileUnknown HaltReasonMask = 1 << iota
	HaltDailyLoss
	HaltLiquidation
	HaltCapitalCap
	HaltCoordEscalated
	HaltManual
	HaltClockDrift
)

type FactWatermark struct {
	LastAvailUs        int64    `json:"last_avail_us"`
	SeenDiscriminators []string `json:"seen_discriminators,omitempty"`
}

type StateSnapshot struct {
	InternedInstruments         []spec.InternedInstrument                                 `json:"interned_instruments"`
	Accounts                    map[spec.Realm]ledger.GLSnapshot                          `json:"accounts"`
	WorkingOrders               map[string]WorkingOrderView                               `json:"working_orders"`
	RecentlyTerminalOrders      map[string]WorkingOrderView                               `json:"recently_terminal_orders"`
	AppliedFillIDs              map[string]AppliedFillRecord                              `json:"applied_fill_ids"`
	AppliedLedgerEventIDs       map[spec.Realm]map[string]int64                           `json:"applied_ledger_event_ids"`
	LedgerPruneWatermarkUs      map[spec.Realm]int64                                      `json:"ledger_prune_watermark_us"`
	DailyBaselines              map[spec.Realm]DailyPnLBaseline                           `json:"daily_pnl_baselines"`
	DecisionSeq                 uint64                                                    `json:"decision_seq"`
	ExternalOrderSeq            uint64                                                    `json:"external_order_seq"`
	LastIngestSeq               uint64                                                    `json:"last_ingest_seq"`
	LastAvailUs                 int64                                                     `json:"last_avail_us"`
	LastFactAvailUsByInstrument map[spec.InstrumentID]map[timeline.FactKind]FactWatermark `json:"last_fact_avail_us_by_instrument"`
	LastCausalHorizonUs         map[spec.VenueID]int64                                    `json:"last_causal_horizon_us"`
	LastMarks                   map[spec.InstrumentID]MarkSnapshot                        `json:"last_marks"`
	LastFX                      map[string]FXSnapshot                                     `json:"last_fx"`
	StrategySnapshot            []byte                                                    `json:"strategy_snapshot_b64"`
	HaltedRealms                map[spec.Realm]bool                                       `json:"halted_realms"`
	HaltReasons                 map[spec.Realm]HaltReasonMask                             `json:"halt_reasons"`
	HaltEpoch                   uint64                                                    `json:"halt_epoch"`
	RollingHash                 Hash32                                                    `json:"rolling_hash"`
}

type ReconcileMarksPayload struct {
	Marks map[spec.InstrumentID]MarkSnapshot `json:"marks"`
	FX    map[string]FXSnapshot              `json:"fx"`
}
type CashFlowEventPayload struct {
	SleeveID string       `json:"sleeve_id"`
	Asset    spec.AssetID `json:"asset"`
	Delta    fixed.Int128 `json:"delta"`
}
type BaselineCashFlowAdjustPayload struct {
	Asset spec.AssetID `json:"asset"`
	Delta fixed.Int128 `json:"delta"`
}
type DailyRolloverPayload struct {
	RolloverDate    string       `json:"rollover_date"`
	RolloverTsUtcUs int64        `json:"rollover_ts_utc_us"`
	EquityRollover  fixed.Int128 `json:"equity_rollover"`
}
type InterestOverridePayload struct {
	SleeveID string       `json:"sleeve_id"`
	Asset    spec.AssetID `json:"asset"`
	Amount   fixed.Int128 `json:"amount"`
}
type BorrowFeeOverridePayload struct {
	SleeveID     string            `json:"sleeve_id"`
	InstrumentID spec.InstrumentID `json:"instrument_id"`
	Amount       fixed.Int128      `json:"amount"`
}
type SettlementMaturedPayload struct {
	SleeveID string       `json:"sleeve_id"`
	Asset    spec.AssetID `json:"asset"`
	Amount   fixed.Int128 `json:"amount"`
}
type IsolatedCollateralPayload struct {
	SleeveID     string            `json:"sleeve_id"`
	InstrumentID spec.InstrumentID `json:"instrument_id"`
	Delta        fixed.Int128      `json:"delta"`
}
type InsuranceClearancePayload struct {
	SleeveID string       `json:"sleeve_id"`
	Asset    spec.AssetID `json:"asset"`
	Amount   fixed.Int128 `json:"amount"`
}
type CompactionPrunePayload struct {
	LedgerPruneWatermarkUs map[spec.Realm]int64 `json:"ledger_prune_watermark_us"`
}
