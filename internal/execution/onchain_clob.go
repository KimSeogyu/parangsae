package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	DefaultClockMarginMs          int64  = 10_000
	MaxClockDriftMs               int64  = 30_000
	OnChainExpiresAfterMs         uint64 = 5_000
	OnChainScheduleCancelMinMs    uint64 = 5_000
	OnChainScheduleCancelDailyCap int    = 10
	MaxOnChainNoncePastMs         int64  = 48 * 3600 * 1000
	MaxOnChainNonceFutureMs       int64  = 24 * 3600 * 1000
)

var ErrClockDrift = errors.New("execution: host clock drift exceeds limit")

type ScheduleCancelPlan struct {
	Nonce      uint64
	DeadlineMs uint64
}

type WaitInflightReq struct {
	NowFn         func() int64
	ClockOffsetUs int64
	Orders        []runtime.WorkingOrderView
	Realm         spec.Realm
}

type OnChainCLOBTracker struct {
	mu            sync.Mutex
	lastNonce     uint64
	reservedNonce uint64
	schedDate     string
	schedCount    int
}

func NewOnChainCLOBTracker(lastNonce uint64, schedDate string, schedCount int) *OnChainCLOBTracker {
	return &OnChainCLOBTracker{
		lastNonce:     lastNonce,
		reservedNonce: lastNonce,
		schedDate:     schedDate,
		schedCount:    schedCount,
	}
}

func (t *OnChainCLOBTracker) LastNonce() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastNonce
}

func (t *OnChainCLOBTracker) ScheduleCancelState() (string, int) {
	if t == nil {
		return "", 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.schedDate, t.schedCount
}

func (t *OnChainCLOBTracker) SeedNonce(n uint64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.seedNonceLocked(n)
	t.mu.Unlock()
}

func (t *OnChainCLOBTracker) seedNonceLocked(n uint64) {
	if n > t.lastNonce {
		t.lastNonce = n
	}
	if n > t.reservedNonce {
		t.reservedNonce = n
	}
}

func (t *OnChainCLOBTracker) CommitNonce(n uint64) {
	t.SeedNonce(n)
}

func (t *OnChainCLOBTracker) RestoreFromStep1(snap RealmSnapshot, recs []WALRecord, venue spec.VenueID, nowUs int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seedNonceLocked(snap.LastNonceByVenue[venue])
	t.schedDate = snap.ScheduleCancelDate
	t.schedCount = snap.ScheduleCancelCount
	for _, rec := range recs {
		if rec.Kind != WALKindPreSubmit && rec.Kind != WALKindHalt && rec.Kind != WALKindEvent {
			continue
		}
		var p walControlPayload
		if err := jsonUnmarshalPayload(rec.PayloadJSON, &p); err != nil {
			continue
		}
		t.applyControlRecordLocked(rec.Kind, rec.TsUtcUs, p, venue)
	}
	if nowUs > 0 {
		if today := utcDateFromUs(nowUs); today > t.schedDate {
			t.schedDate = today
			t.schedCount = 0
		}
	}
}

func (t *OnChainCLOBTracker) applyControlRecordLocked(kind string, tsUtcUs int64, p walControlPayload, venue spec.VenueID) {
	if venue != "" {
		if r, err := spec.ParseRealm(p.RealmKey); err == nil && r.VenueID != venue {
			return
		}
	}
	t.seedNonceLocked(p.Nonce)
	if kind != WALKindEvent || p.ReasonCode != "schedule_cancel_dispatched" {
		return
	}
	d := utcDateFromUs(tsUtcUs)
	if d == "" {
		return
	}
	if d > t.schedDate {
		t.schedDate = d
		t.schedCount = 1
	} else if d == t.schedDate {
		t.schedCount++
	}
}

func utcDateFromUs(tsUs int64) string {
	if tsUs <= 0 {
		return ""
	}
	return time.UnixMicro(tsUs).UTC().Format("2006-01-02")
}

func NormalizeCloid128(raw string) (string, error) {
	if raw == "" {
		return "", UsageError("empty client order id for 128-bit cloid")
	}
	if len(raw) == 34 && (raw[:2] == "0x" || raw[:2] == "0X") && isHexString(raw[2:]) {
		return "0x" + strings.ToLower(raw[2:]), nil
	}
	sum := sha256.Sum256([]byte(raw))
	return "0x" + hex.EncodeToString(sum[:16]), nil
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !ok {
			return false
		}
	}
	return true
}

func ValidateClockOffset(clockOffsetUs int64) error {
	driftMs := clockOffsetUs / 1000
	if driftMs < -MaxClockDriftMs || driftMs > MaxClockDriftMs {
		return fmt.Errorf("%w: offset=%dms max=%dms", ErrClockDrift, driftMs, MaxClockDriftMs)
	}
	return nil
}

func EstimatedServerMs(nowUs, clockOffsetUs int64) int64 {
	return nowUs/1000 + clockOffsetUs/1000
}

func (t *OnChainCLOBTracker) PeekNextOrderNonce(nowUs, clockOffsetUs int64, prev uint64) (uint64, uint64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.peekOrderNonceLocked(nowUs, clockOffsetUs, prev)
}

func (t *OnChainCLOBTracker) peekOrderNonceLocked(nowUs, clockOffsetUs int64, prev uint64) (uint64, uint64, error) {
	if nowUs <= 0 {
		return 0, 0, UsageError("positive timestamp required for onchain nonce")
	}
	if err := ValidateClockOffset(clockOffsetUs); err != nil {
		return 0, 0, err
	}
	base := max(t.lastNonce, t.reservedNonce, prev)
	nowMs := uint64(nowUs / 1000)
	cand := max(nowMs, base+1)
	est := EstimatedServerMs(nowUs, clockOffsetUs)
	if est <= 0 {
		return 0, 0, fmt.Errorf("%w: non-positive estimated server time %dms", ErrClockDrift, est)
	}
	if int64(cand) < est-MaxOnChainNoncePastMs || int64(cand) > est+MaxOnChainNonceFutureMs {
		return 0, 0, fmt.Errorf("%w: nonce=%d outside [%d,%d]", ErrClockDrift, cand, est-MaxOnChainNoncePastMs, est+MaxOnChainNonceFutureMs)
	}
	t.reservedNonce = cand
	return cand, uint64(est) + OnChainExpiresAfterMs, nil
}

func (t *OnChainCLOBTracker) NextOrderNonce(nowUs, clockOffsetUs int64) (uint64, uint64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	nonce, exp, err := t.peekOrderNonceLocked(nowUs, clockOffsetUs, t.lastNonce)
	if err != nil {
		return 0, 0, err
	}
	t.lastNonce = nonce
	return nonce, exp, nil
}

func (t *OnChainCLOBTracker) NextCancelNonce(nowUs, clockOffsetUs int64) (uint64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	nonce, _, err := t.peekOrderNonceLocked(nowUs, clockOffsetUs, t.lastNonce)
	if err != nil {
		return 0, err
	}
	t.lastNonce = nonce
	return nonce, nil
}

func (t *OnChainCLOBTracker) PrepareScheduleCancel(nowUs, clockOffsetUs int64, countdownMs uint64) (ScheduleCancelPlan, bool, error) {
	if countdownMs < OnChainScheduleCancelMinMs {
		return ScheduleCancelPlan{}, false, UsageError(fmt.Sprintf("scheduleCancel countdown %dms < %dms", countdownMs, OnChainScheduleCancelMinMs))
	}
	if err := ValidateClockOffset(clockOffsetUs); err != nil {
		return ScheduleCancelPlan{}, false, err
	}
	today := utcDateFromUs(nowUs)
	if today == "" {
		return ScheduleCancelPlan{}, false, UsageError("positive timestamp required for scheduleCancel")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if today != t.schedDate {
		t.schedDate = today
		t.schedCount = 0
	}
	if t.schedCount >= OnChainScheduleCancelDailyCap {
		return ScheduleCancelPlan{}, false, nil
	}
	nonce, _, err := t.peekOrderNonceLocked(nowUs, clockOffsetUs, t.lastNonce)
	if err != nil {
		return ScheduleCancelPlan{}, false, err
	}
	est := EstimatedServerMs(nowUs, clockOffsetUs)
	t.lastNonce = nonce
	t.schedCount++
	return ScheduleCancelPlan{Nonce: nonce, DeadlineMs: uint64(est) + countdownMs}, true, nil
}

func MaxInflightExpiresAfter(orders []runtime.WorkingOrderView, realm spec.Realm) uint64 {
	var maxExp uint64
	for _, wo := range orders {
		if realm != (spec.Realm{}) && wo.Realm != realm {
			continue
		}
		if wo.State != spec.StateSigned && wo.State != spec.StateSubmitted && wo.State != spec.StateUnknownSubmit {
			continue
		}
		if wo.ExpiresAfterMs > maxExp {
			maxExp = wo.ExpiresAfterMs
		}
	}
	return maxExp
}

func WaitInflightExpired(ctx context.Context, req WaitInflightReq) error {
	maxExp := MaxInflightExpiresAfter(req.Orders, req.Realm)
	if maxExp == 0 || req.NowFn == nil {
		return nil
	}
	for {
		estMs := EstimatedServerMs(req.NowFn(), req.ClockOffsetUs)
		if estMs > int64(maxExp)+DefaultClockMarginMs {
			return nil
		}
		waitMs := int64(maxExp) + DefaultClockMarginMs - estMs + 5
		if waitMs > 250 {
			waitMs = 250
		}
		if waitMs < 5 {
			waitMs = 5
		}
		if err := sleepWithContext(ctx, time.Duration(waitMs)*time.Millisecond); err != nil {
			return err
		}
	}
}

func IsOnChainCLOBVenue(reg *spec.Registry, venueID spec.VenueID) bool {
	if reg != nil {
		if v, err := reg.Venue(venueID); err == nil {
			return v.ProtocolClass == spec.OnChainCLOBProtocol
		}
	}
	return venueID == spec.VenueIDHyperliquid
}

func BuildClockDriftHaltFact(realm spec.Realm, src uint8, nowUs int64) timeline.Fact {
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	return timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: src, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltClockDrift), RealmKey: realm.String(),
	})
}
