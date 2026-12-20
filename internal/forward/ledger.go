package forward

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var (
	ErrDuplicateDate    = errors.New("forward: entry for date already exists")
	ErrCorruptLedger    = errors.New("forward: corrupt ledger line")
	ErrHashMismatch     = errors.New("forward: sha256 mismatch")
	ErrEmptyHypothesis  = errors.New("forward: hypothesis id required")
)

func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("atomic mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("atomic create temp: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("atomic sync: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return fmt.Errorf("atomic chmod: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("atomic close: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("atomic rename: %w", err)
	}
	return nil
}

func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func SHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type LedgerEntry struct {
	Date         string          `json:"date"`
	Strategy     string          `json:"strategy"`
	PreregSHA256 string          `json:"prereg_sha256"`
	EquityTicks  int64           `json:"equity_ticks"`
	CashTicks    int64           `json:"cash_ticks"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

func ReadLedger(path string) ([]LedgerEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []LedgerEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e LedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptLedger, err)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func AppendIdempotent(path string, entry LedgerEntry) (bool, error) {
	existing, err := ReadLedger(path)
	if err != nil {
		return false, err
	}
	for _, e := range existing {
		if e.Date == entry.Date && e.Strategy == entry.Strategy {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return false, err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	return true, nil
}

func WriteSnapshotIfAppended(snapshotPath string, data []byte, appended bool) error {
	if !appended {
		return nil
	}
	return WriteFileAtomic(snapshotPath, data, 0o600)
}

type TrialRecord struct {
	TrialSeq     int    `json:"trial_seq"`
	HypothesisID string `json:"hypothesis_id"`
	PreregSHA256 string `json:"prereg_sha256"`
	DataSHA256   string `json:"data_sha256"`
	Status       string `json:"status"`
	Date         string `json:"date"`
}

func RecordTrial(path string, rec TrialRecord) (int, error) {
	if strings.TrimSpace(rec.HypothesisID) == "" {
		return 0, ErrEmptyHypothesis
	}
	existing, err := ReadTrials(path)
	if err != nil {
		return 0, err
	}
	rec.TrialSeq = len(existing) + 1
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	return rec.TrialSeq, nil
}

func ReadTrials(path string) ([]TrialRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []TrialRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r TrialRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptLedger, err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

type FreezeManifest struct {
	PreregSHA256   string            `json:"prereg_sha256"`
	LedgerSHA256   string            `json:"ledger_sha256"`
	SnapshotSHA256 string            `json:"snapshot_sha256"`
	SourceHashes   map[string]string `json:"source_hashes"`
}

func ComputeFreezeManifest(preregPath, ledgerPath, snapshotPath string, sourcePaths []string) (FreezeManifest, error) {
	pHash, err := SHA256File(preregPath)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("prereg hash: %w", err)
	}
	lHash, err := SHA256File(ledgerPath)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("ledger hash: %w", err)
	}
	sHash, err := SHA256File(snapshotPath)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("snapshot hash: %w", err)
	}
	sorted := append([]string(nil), sourcePaths...)
	sort.Strings(sorted)
	srcHashes := make(map[string]string, len(sorted))
	for _, sp := range sorted {
		h, err := SHA256File(sp)
		if err != nil {
			return FreezeManifest{}, fmt.Errorf("source hash %s: %w", sp, err)
		}
		srcHashes[filepath.Base(sp)] = h
	}
	return FreezeManifest{
		PreregSHA256:   pHash,
		LedgerSHA256:   lHash,
		SnapshotSHA256: sHash,
		SourceHashes:   srcHashes,
	}, nil
}
