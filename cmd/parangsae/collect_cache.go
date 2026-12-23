package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrBarCacheUnproven         = errors.New("collect: bar cache has no matching collection record")
	ErrBarCacheWindowNotCovered = errors.New("collect: bar cache does not cover the final sessions of the requested window")
)

const krxDailyBarFinalDelayMicros timeline.UtcMicros = 150 * 60 * 1_000_000

type barCacheRecord struct {
	CollectedAtUs timeline.UtcMicros `json:"collected_at_us"`
	From          timeline.Date      `json:"from"`
	To            timeline.Date      `json:"to"`
	BarsSHA256    string             `json:"bars_sha256"`
	Spans         []sessionSpan      `json:"spans,omitempty"`
}

type barCacheSource struct {
	dir         string
	refetchFlag string
}

var (
	kisDualCacheSource  = barCacheSource{dir: "kis_dual", refetchFlag: "--kis"}
	kisEventCacheSource = barCacheSource{dir: "kis_dual_events", refetchFlag: "--kis"}
	fchartCacheSource   = barCacheSource{dir: "fchart", refetchFlag: "--fchart"}
)

type barCache[T any] struct {
	bars   []T
	record barCacheRecord
}

type barCacheFiles struct {
	bars   string
	record string
}

func (e collectEnv) clockMicros() timeline.UtcMicros {
	if e.now == nil {
		return timeline.UtcMicros(time.Now().UTC().UnixMicro())
	}
	return timeline.UtcMicros(e.now().UTC().UnixMicro())
}

func isKRXDailyBarFinal(d timeline.Date, collectedAtUs timeline.UtcMicros) bool {
	return collectedAtUs >= d.KSTMarketCloseMicros()+krxDailyBarFinalDelayMicros
}

func lastFinalKRXSession(onOrBefore timeline.Date, collectedAtUs timeline.UtcMicros) timeline.Date {
	d := instrument.PrevOrSameKRXTradingDay(onOrBefore)
	for !isKRXDailyBarFinal(d, collectedAtUs) {
		d = instrument.AddKRXTradingDays(d, -1)
	}
	return d
}

func dropUnfinishedSessionBars[T any](bars []T, barDate func(T) timeline.Date, collectedAtUs timeline.UtcMicros) ([]T, []string) {
	kept := make([]T, 0, len(bars))
	var dropped []string
	for _, b := range bars {
		if !isKRXDailyBarFinal(barDate(b), collectedAtUs) {
			dropped = append(dropped, barDate(b).ISO())
			continue
		}
		kept = append(kept, b)
	}
	return kept, dropped
}

func kisDualBarDate(db kis.DualDailyBar) timeline.Date { return db.Bar.Date }

func marketBarDate(b pit.MarketBar) timeline.Date { return b.Date }

func (r barCacheRecord) heldSpans() []sessionSpan {
	if len(r.Spans) > 0 {
		return r.Spans
	}
	return []sessionSpan{{From: r.From, To: r.To}}
}

func (r barCacheRecord) holdsFinalSessions(required []sessionSpan) bool {
	for _, need := range required {
		held := slices.ContainsFunc(r.heldSpans(), func(h sessionSpan) bool { return !h.From.After(need.From) && !h.To.Before(need.To) })
		if !held || !isKRXDailyBarFinal(need.To, r.CollectedAtUs) {
			return false
		}
	}
	return true
}

func (r barCacheRecord) describes(barsSHA256 string) bool {
	return r.BarsSHA256 == barsSHA256 && r.CollectedAtUs > 0 && !r.From.IsZero() && !r.To.IsZero() && !r.From.After(r.To)
}

func barCachePaths(outDir string, src barCacheSource, sym string) barCacheFiles {
	dir := filepath.Join(outDir, src.dir)
	return barCacheFiles{bars: filepath.Join(dir, sym+".json"), record: filepath.Join(dir, sym+".collected.json")}
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func writeBarCache[T any](outDir string, src barCacheSource, sym string, cache barCache[T]) error {
	files := barCachePaths(outDir, src, sym)
	raw, err := json.Marshal(cache.bars)
	if err != nil {
		return err
	}
	rec := cache.record
	rec.BarsSHA256 = sha256Hex(raw)
	recRaw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.Remove(files.record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := forward.WriteFileAtomic(files.bars, raw, 0o600); err != nil {
		return err
	}
	return forward.WriteFileAtomic(files.record, recRaw, 0o600)
}

func readBarCacheRecord(src barCacheSource, files barCacheFiles, barsRaw []byte) (barCacheRecord, error) {
	recRaw, err := os.ReadFile(files.record)
	if errors.Is(err, os.ErrNotExist) {
		return barCacheRecord{}, fmt.Errorf("%w: %s has no collection record %s; refetch it with %s", ErrBarCacheUnproven, files.bars, filepath.Base(files.record), src.refetchFlag)
	}
	if err != nil {
		return barCacheRecord{}, err
	}
	var rec barCacheRecord
	dec := json.NewDecoder(bytes.NewReader(recRaw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return barCacheRecord{}, fmt.Errorf("%w: %s: %w", ErrBarCacheUnproven, files.record, err)
	}
	if !rec.describes(sha256Hex(barsRaw)) {
		return barCacheRecord{}, fmt.Errorf("%w: %s does not describe %s; refetch it with %s", ErrBarCacheUnproven, files.record, files.bars, src.refetchFlag)
	}
	return rec, nil
}

func readBarCache[T any](outDir string, src barCacheSource, sym string, barDate func(T) timeline.Date) (*barCache[T], error) {
	files := barCachePaths(outDir, src, sym)
	raw, err := os.ReadFile(files.bars)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var bars []T
	if err := json.Unmarshal(raw, &bars); err != nil {
		return nil, fmt.Errorf("%s cache %s: %w", src.dir, files.bars, err)
	}
	if len(bars) == 0 {
		return nil, nil
	}
	rec, err := readBarCacheRecord(src, files, raw)
	if err != nil {
		return nil, err
	}
	finished, _ := dropUnfinishedSessionBars(bars, barDate, rec.CollectedAtUs)
	return &barCache[T]{bars: finished, record: rec}, nil
}
