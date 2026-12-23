package execution

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"syscall"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func isOrderWALKind(kind string) bool {
	switch kind {
	case "PRE_SUBMIT", "REPORT", "POST_FILL", "FILL", "RACE_FILL", "EXPIRE", "BIND", "TIMEOUT", "CANCEL_REQ", "CANCEL_CONFIRMED", "CANCEL_DENIED", "QUERY":
		return true
	default:
		return false
	}
}

func isControlWALKind(kind string) bool {
	switch kind {
	case "HALT", "OPERATOR_RESET", "DAILY_LOSS", walVenueKind:
		return true
	default:
		return false
	}
}

func validateWALRecord(rec WALRecord) error {
	if isOrderWALKind(rec.Kind) {
		return validateOrderWALRecord(rec)
	}
	if isControlWALKind(rec.Kind) {
		return validateControlWALRecord(rec)
	}
	return fmt.Errorf("%w: unknown wal record kind %q", ErrCorruptWAL, rec.Kind)
}

func validateOrderWALRecord(rec WALRecord) error {
	cidTrim := strings.TrimSpace(rec.ClientOrderID)
	if cidTrim == "" {
		return ErrEmptyClientOrderID
	}
	if rec.ClientOrderID != cidTrim {
		return fmt.Errorf("%w: untrimmed client_order_id %q", ErrCorruptWAL, rec.ClientOrderID)
	}
	if rec.IntentID != strings.TrimSpace(rec.IntentID) {
		return fmt.Errorf("%w: untrimmed intent_id %q", ErrCorruptWAL, rec.IntentID)
	}
	if !rec.State.IsValid() {
		return fmt.Errorf("%w: invalid order state in %s record", ErrCorruptWAL, rec.Kind)
	}
	if rec.Attempt < 0 {
		return fmt.Errorf("%w: negative attempt %d", ErrCorruptWAL, rec.Attempt)
	}
	if hasNegativeWALTicks(rec) {
		return fmt.Errorf("%w: negative quantity or price ticks", ErrCorruptWAL)
	}
	if rec.OrderQtyTicks > 0 && rec.FillQtyTicks > rec.OrderQtyTicks {
		return fmt.Errorf("%w: fill_qty_ticks %d exceeds order_qty_ticks %d", ErrCorruptWAL, rec.FillQtyTicks, rec.OrderQtyTicks)
	}
	return nil
}

func hasNegativeWALTicks(rec WALRecord) bool {
	return rec.OrderQtyTicks < 0 ||
		rec.FillQtyTicks < 0 ||
		rec.FillNotionalTicks < 0 ||
		rec.AvgFillPriceTicks < 0 ||
		rec.LimitPriceTicks < 0 ||
		rec.StopPriceTicks < 0 ||
		rec.PriceTicks < 0 ||
		rec.ExpectedPriceTicks < 0 ||
		rec.ExpectedCostTicks < 0
}

func validateControlWALRecord(rec WALRecord) error {
	switch rec.Kind {
	case "DAILY_LOSS":
		if rec.LossTicks < 0 {
			return fmt.Errorf("%w: invalid DAILY_LOSS record", ErrCorruptWAL)
		}
		if dt, err := timeline.ParseDate(rec.Date); err != nil || dt.ISO() != rec.Date {
			return fmt.Errorf("%w: invalid DAILY_LOSS date %q", ErrCorruptWAL, rec.Date)
		}
	case "OPERATOR_RESET":
		if dt, err := timeline.ParseDate(rec.Date); err != nil || dt.ISO() != rec.Date {
			return fmt.Errorf("%w: invalid OPERATOR_RESET date %q", ErrCorruptWAL, rec.Date)
		}
	case walVenueKind:
		return validateVenueWALRecord(rec)
	}
	return nil
}

func (w *WAL) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	uErr := flockFile(w.file, syscall.LOCK_UN)
	cErr := w.file.Close()
	w.file = nil
	if uErr != nil {
		return uErr
	}
	return cErr
}

func (w *WAL) HadTornTail() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hadTornTail
}

func (w *WAL) Has(clientOrderID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[clientOrderID]
	return ok
}

func (w *WAL) Records() []WALRecord {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]WALRecord, len(w.records))
	copy(out, w.records)
	return out
}

func (w *WAL) Append(rec WALRecord) error {
	if err := validateWALRecord(rec); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrWALClosed
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > maxWALLineBytes {
		return fmt.Errorf("%w: encoded record exceeds %d bytes", ErrCorruptWAL, maxWALLineBytes)
	}
	if w.file != nil {
		prevOffset, err := w.file.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		if n, err := w.file.Write(b); err != nil {
			if n > 0 {
				_ = w.file.Truncate(prevOffset)
			}
			return err
		}
		if err := w.file.Sync(); err != nil {
			return err
		}
	}
	w.records = append(w.records, rec)
	if rec.ClientOrderID != "" {
		w.seen[rec.ClientOrderID] = rec.State
	}
	return nil
}
