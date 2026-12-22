package lftqvqm

import (
	"encoding/csv"
	"errors"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

func sortAndDedupBars(bars []DailyBar) []DailyBar {
	if len(bars) == 0 {
		return nil
	}
	cp := make([]DailyBar, len(bars))
	copy(cp, bars)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
	out := cp[:0]
	for _, b := range cp {
		if len(out) > 0 && out[len(out)-1].Date == b.Date {
			out[len(out)-1] = b
			continue
		}
		out = append(out, b)
	}
	return out
}

func sortAndDedupSplits(splits []SplitEvent) []SplitEvent {
	if len(splits) == 0 {
		return nil
	}
	cp := make([]SplitEvent, len(splits))
	copy(cp, splits)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
	out := cp[:0]
	for _, s := range cp {
		if len(out) > 0 && out[len(out)-1].Date == s.Date {
			out[len(out)-1] = s
			continue
		}
		out = append(out, s)
	}
	return out
}

func filterSplitsByDate(splits []SplitEvent, startDate, endDate string) []SplitEvent {
	var out []SplitEvent
	for _, s := range splits {
		if startDate != "" && s.Date < startDate {
			continue
		}
		if endDate != "" && s.Date > endDate {
			continue
		}
		out = append(out, s)
	}
	return out
}

func filterBarsByDate(bars []DailyBar, startDate, endDate string) []DailyBar {
	var out []DailyBar
	for _, b := range bars {
		if startDate != "" && b.Date < startDate {
			continue
		}
		if endDate != "" && b.Date > endDate {
			continue
		}
		out = append(out, b)
	}
	return out
}

func writeCSVAtomic(path string, header []string, rows [][]string) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	cleanup := func(e error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return e
	}
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return cleanup(err)
	}
	for _, rec := range rows {
		if err := w.Write(rec); err != nil {
			return cleanup(err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return cleanup(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func readSplitsCSV(path string) ([]SplitEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var out []SplitEvent
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(rec) < 3 {
			continue
		}
		num, e1 := strconv.ParseFloat(strings.TrimSpace(rec[1]), 64)
		den, e2 := strconv.ParseFloat(strings.TrimSpace(rec[2]), 64)
		if e1 != nil || e2 != nil || num <= 0 || den <= 0 {
			continue
		}
		out = append(out, SplitEvent{
			Date:        strings.TrimSpace(rec[0]),
			Numerator:   num,
			Denominator: den,
		})
	}
	return sortAndDedupSplits(out), nil
}

func writeSplitsCSV(path string, splits []SplitEvent) error {
	rows := make([][]string, len(splits))
	for i, s := range splits {
		rows[i] = []string{
			s.Date,
			strconv.FormatFloat(s.Numerator, 'f', 6, 64),
			strconv.FormatFloat(s.Denominator, 'f', 6, 64),
		}
	}
	return writeCSVAtomic(path, []string{"date", "numerator", "denominator"}, rows)
}

func csvColIndex(header []string) map[string]int {
	col := make(map[string]int, len(header))
	for i, h := range header {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	return col
}

func csvCell(rec []string, col map[string]int, name string) (string, bool) {
	idx, ok := col[name]
	if !ok || idx >= len(rec) {
		return "", false
	}
	return strings.TrimSpace(rec[idx]), true
}

func csvFloat(rec []string, col map[string]int, name string, fallback float64) float64 {
	s, ok := csvCell(rec, col, name)
	if !ok || s == "" {
		return fallback
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

func parseDailyBarRecord(rec []string, col map[string]int) (DailyBar, bool) {
	d, ok := csvCell(rec, col, "date")
	if !ok || d == "" {
		return DailyBar{}, false
	}
	c := csvFloat(rec, col, "close", 0)
	if c <= 0 {
		return DailyBar{}, false
	}
	ac := csvFloat(rec, col, "adj_close", c)
	if ac <= 0 {
		ac = c
	}
	return DailyBar{
		Date:     d,
		Open:     csvFloat(rec, col, "open", c),
		High:     csvFloat(rec, col, "high", c),
		Low:      csvFloat(rec, col, "low", c),
		Close:    c,
		AdjClose: ac,
		Volume:   csvFloat(rec, col, "volume", 0),
	}, true
}

func readDailyBarsCSV(path string) ([]DailyBar, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	col := csvColIndex(header)
	var bars []DailyBar
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if bar, ok := parseDailyBarRecord(rec, col); ok {
			bars = append(bars, bar)
		}
	}
	return sortAndDedupBars(bars), nil
}

func writeDailyBarsCSV(path string, bars []DailyBar) error {
	rows := make([][]string, len(bars))
	for i, b := range bars {
		rows[i] = []string{
			b.Date,
			strconv.FormatFloat(b.Open, 'f', 6, 64),
			strconv.FormatFloat(b.High, 'f', 6, 64),
			strconv.FormatFloat(b.Low, 'f', 6, 64),
			strconv.FormatFloat(b.Close, 'f', 6, 64),
			strconv.FormatFloat(b.AdjClose, 'f', 6, 64),
			strconv.FormatFloat(b.Volume, 'f', 2, 64),
		}
	}
	return writeCSVAtomic(path, []string{"date", "open", "high", "low", "close", "adj_close", "volume"}, rows)
}
