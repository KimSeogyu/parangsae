package instrpcta

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

type csvAuditStats struct {
	rows    int
	holdout int
	maxDate string
}

func AuditDevCacheStrict(cacheDir string) (DevFenceAudit, error) {
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return DevFenceAudit{}, err
	}
	var audit DevFenceAudit
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".csv") {
			continue
		}
		stats, err := auditCSVStrict(filepath.Join(cacheDir, entry.Name()))
		if err != nil {
			return audit, fmt.Errorf("audit %s: %w", entry.Name(), err)
		}
		audit.FilesChecked++
		audit.TotalRows += stats.rows
		audit.HoldoutRows += stats.holdout
		if stats.maxDate > audit.MaxDateFound {
			audit.MaxDateFound = stats.maxDate
		}
	}
	if audit.FilesChecked == 0 {
		return audit, errors.New("dev cache contains no csv files")
	}
	if audit.HoldoutRows != 0 {
		return audit, fmt.Errorf("%w: found %d holdout rows", regimedetector.ErrHoldoutDateViolation, audit.HoldoutRows)
	}
	if audit.MaxDateFound >= regimedetector.HoldoutStartDate {
		return audit, fmt.Errorf("%w: max date %s", regimedetector.ErrHoldoutDateViolation, audit.MaxDateFound)
	}
	return audit, nil
}

func findAuditColumns(header []string, base string) (int, int, error) {
	dateIdx := -1
	msIdx := -1
	for i, col := range header {
		switch strings.ToLower(strings.TrimSpace(col)) {
		case "date":
			dateIdx = i
		case "time_ms", "funding_time_ms":
			msIdx = i
		}
	}
	if dateIdx < 0 && msIdx < 0 {
		return -1, -1, fmt.Errorf("missing date/time column in %s", base)
	}
	return dateIdx, msIdx, nil
}

func auditRecordViolation(rec []string, dateIdx, msIdx int, maxDate *string) bool {
	violated := false
	if dateIdx >= 0 && dateIdx < len(rec) {
		d := strings.TrimSpace(rec[dateIdx])
		if d > *maxDate {
			*maxDate = d
		}
		if regimedetector.ValidateDevDate(d) != nil {
			violated = true
		}
	}
	if msIdx >= 0 && msIdx < len(rec) {
		ms, err := strconv.ParseInt(strings.TrimSpace(rec[msIdx]), 10, 64)
		if err != nil || regimedetector.ValidateDevUnixMS(ms) != nil {
			violated = true
		}
	}
	return violated
}

func auditCSVStrict(path string) (csvAuditStats, error) {
	f, err := os.Open(path)
	if err != nil {
		return csvAuditStats{}, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return csvAuditStats{}, nil
		}
		return csvAuditStats{}, err
	}
	dateIdx, msIdx, err := findAuditColumns(header, filepath.Base(path))
	if err != nil {
		return csvAuditStats{}, err
	}
	var stats csvAuditStats
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return stats, err
		}
		stats.rows++
		if auditRecordViolation(rec, dateIdx, msIdx, &stats.maxDate) {
			stats.holdout++
		}
	}
	return stats, nil
}
