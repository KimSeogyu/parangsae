package forward

import (
	"bufio"
	"bytes"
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
	"syscall"
)

const maxJSONLLineBytes = 4 * 1024 * 1024

var (
	ErrDuplicateDate      = errors.New("forward: entry for date already exists")
	ErrCorruptLedger      = errors.New("forward: corrupt ledger line")
	ErrHashMismatch       = errors.New("forward: sha256 mismatch")
	ErrEmptyHypothesis    = errors.New("forward: hypothesis id required")
	ErrInvalidEntry       = errors.New("forward: invalid record fields")
	ErrHoldoutAlreadyUsed = errors.New("forward: holdout already unlocked for hypothesis or prereg")
	ErrPathOutsideRoot    = errors.New("forward: source path outside repo root")
	ErrDuplicateSource    = errors.New("forward: duplicate source path in manifest")
)

func flockFile(f *os.File, how int) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var flockErr error
	if err := rc.Control(func(fd uintptr) {
		for {
			flockErr = syscall.Flock(int(fd), how)
			if !errors.Is(flockErr, syscall.EINTR) {
				return
			}
		}
	}); err != nil {
		return err
	}
	return flockErr
}

func syncDir(dir string) error {
	df, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := df.Sync()
	closeErr := df.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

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
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("atomic sync dir: %w", err)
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

func checkTailAndRewind(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := info.Size()
	if size > 0 {
		var tail [1]byte
		if _, err := f.ReadAt(tail[:], size-1); err != nil {
			return 0, err
		}
		if tail[0] != '\n' {
			return 0, fmt.Errorf("%w: missing trailing newline", ErrCorruptLedger)
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	return size, nil
}

func readJSONLLocked[T any](f *os.File) ([]T, int64, error) {
	size, err := checkTailAndRewind(f)
	if err != nil {
		return nil, 0, err
	}
	if size == 0 {
		return nil, 0, nil
	}
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxJSONLLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			return nil, 0, fmt.Errorf("%w: %v", ErrCorruptLedger, err)
		}
		out = append(out, row)
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrCorruptLedger, err)
	}
	return out, size, nil
}

func appendLineLocked(f *os.File, dir string, prevSize int64, b []byte) error {
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if n, err := f.Write(b); err != nil {
		if n > 0 {
			_ = f.Truncate(prevSize)
		}
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if prevSize == 0 {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func canonicalJSONBytes(raw json.RawMessage) ([]byte, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	return out, true
}

func canonicalJSONEqual(a, b json.RawMessage) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if (len(a) == 0) != (len(b) == 0) {
		return false
	}
	ca, okA := canonicalJSONBytes(a)
	cb, okB := canonicalJSONBytes(b)
	if !okA || !okB {
		return false
	}
	return bytes.Equal(ca, cb)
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
	if err := flockFile(f, syscall.LOCK_SH); err != nil {
		return nil, err
	}
	defer func() {
		_ = flockFile(f, syscall.LOCK_UN)
	}()
	entries, _, err := readJSONLLocked[LedgerEntry](f)
	return entries, err
}

func AppendIdempotent(path string, entry LedgerEntry) (bool, error) {
	if strings.TrimSpace(entry.Date) == "" || strings.TrimSpace(entry.Strategy) == "" {
		return false, ErrInvalidEntry
	}
	if len(entry.Payload) > 0 && !json.Valid(entry.Payload) {
		return false, ErrInvalidEntry
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	if err := flockFile(f, syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return false, err
	}
	unlockAndClose := func() error {
		uErr := flockFile(f, syscall.LOCK_UN)
		cErr := f.Close()
		if uErr != nil {
			return uErr
		}
		return cErr
	}
	existing, size, err := readJSONLLocked[LedgerEntry](f)
	if err != nil {
		_ = unlockAndClose()
		return false, err
	}
	for _, e := range existing {
		if e.Strategy == entry.Strategy && e.Date == entry.Date {
			if e.PreregSHA256 == entry.PreregSHA256 &&
				e.EquityTicks == entry.EquityTicks &&
				e.CashTicks == entry.CashTicks &&
				canonicalJSONEqual(e.Payload, entry.Payload) {
				return false, unlockAndClose()
			}
			_ = unlockAndClose()
			return false, fmt.Errorf("%w: strategy=%s date=%s", ErrDuplicateDate, entry.Strategy, entry.Date)
		}
	}
	b, err := json.Marshal(entry)
	if err != nil {
		_ = unlockAndClose()
		return false, err
	}
	b = append(b, '\n')
	if len(b) > maxJSONLLineBytes {
		_ = unlockAndClose()
		return false, ErrInvalidEntry
	}
	if err := appendLineLocked(f, dir, size, b); err != nil {
		_ = unlockAndClose()
		return false, err
	}
	if err := unlockAndClose(); err != nil {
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
	TrialSeq        int    `json:"trial_seq"`
	HypothesisID    string `json:"hypothesis_id"`
	PreregSHA256    string `json:"prereg_sha256"`
	DataSHA256      string `json:"data_sha256"`
	HoldoutSHA256   string `json:"holdout_sha256,omitempty"`
	HoldoutUnlocked bool   `json:"holdout_unlocked,omitempty"`
	Status          string `json:"status"`
	Date            string `json:"date"`
}

func RecordTrial(path string, rec TrialRecord) (int, error) {
	if strings.TrimSpace(rec.HypothesisID) == "" {
		return 0, ErrEmptyHypothesis
	}
	if rec.HoldoutUnlocked && strings.TrimSpace(rec.PreregSHA256) == "" {
		return 0, ErrInvalidEntry
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 0, err
	}
	if err := flockFile(f, syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return 0, err
	}
	unlockAndClose := func() error {
		uErr := flockFile(f, syscall.LOCK_UN)
		cErr := f.Close()
		if uErr != nil {
			return uErr
		}
		return cErr
	}
	existing, size, err := readJSONLLocked[TrialRecord](f)
	if err != nil {
		_ = unlockAndClose()
		return 0, err
	}
	if rec.HoldoutUnlocked {
		for _, r := range existing {
			if (r.HoldoutUnlocked || strings.HasPrefix(r.Status, "HOLDOUT")) &&
				(r.HypothesisID == rec.HypothesisID || (rec.PreregSHA256 != "" && r.PreregSHA256 == rec.PreregSHA256)) {
				_ = unlockAndClose()
				return 0, ErrHoldoutAlreadyUsed
			}
		}
	}
	rec.TrialSeq = len(existing) + 1
	b, err := json.Marshal(rec)
	if err != nil {
		_ = unlockAndClose()
		return 0, err
	}
	b = append(b, '\n')
	if len(b) > maxJSONLLineBytes {
		_ = unlockAndClose()
		return 0, ErrInvalidEntry
	}
	if err := appendLineLocked(f, dir, size, b); err != nil {
		_ = unlockAndClose()
		return 0, err
	}
	if err := unlockAndClose(); err != nil {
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
	if err := flockFile(f, syscall.LOCK_SH); err != nil {
		return nil, err
	}
	defer func() {
		_ = flockFile(f, syscall.LOCK_UN)
	}()
	trials, _, err := readJSONLLocked[TrialRecord](f)
	return trials, err
}

type FreezeManifest struct {
	PreregSHA256   string            `json:"prereg_sha256"`
	LedgerSHA256   string            `json:"ledger_sha256"`
	SnapshotSHA256 string            `json:"snapshot_sha256"`
	SourceHashes   map[string]string `json:"source_hashes"`
}

type resolvedSource struct {
	key   string
	absSP string
}

func isOutsideRel(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapshotPath string, sourcePaths []string) (FreezeManifest, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", ErrInvalidEntry)
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", err)
	}
	realRoot, realRootErr := filepath.EvalSymlinks(absRoot)

	resolved := make([]resolvedSource, 0, len(sourcePaths))
	seenKeys := make(map[string]bool, len(sourcePaths))
	for _, sp := range sourcePaths {
		if strings.TrimSpace(sp) == "" {
			return FreezeManifest{}, fmt.Errorf("source path: %w", ErrInvalidEntry)
		}
		absSP, err := filepath.Abs(sp)
		if err != nil {
			return FreezeManifest{}, fmt.Errorf("source path %s: %w", sp, err)
		}
		rel, err := filepath.Rel(absRoot, absSP)
		if err != nil || isOutsideRel(rel) {
			return FreezeManifest{}, fmt.Errorf("%w: %s", ErrPathOutsideRoot, sp)
		}
		if rel == "." {
			return FreezeManifest{}, fmt.Errorf("%w: %s", ErrInvalidEntry, sp)
		}
		if realRootErr == nil {
			if realSP, err := filepath.EvalSymlinks(absSP); err == nil {
				realRel, err := filepath.Rel(realRoot, realSP)
				if err != nil || isOutsideRel(realRel) {
					return FreezeManifest{}, fmt.Errorf("%w: %s", ErrPathOutsideRoot, sp)
				}
			}
		}
		key := filepath.ToSlash(rel)
		if seenKeys[key] {
			return FreezeManifest{}, fmt.Errorf("%w: %s", ErrDuplicateSource, key)
		}
		seenKeys[key] = true
		resolved = append(resolved, resolvedSource{key: key, absSP: absSP})
	}
	sort.Slice(resolved, func(i, j int) bool {
		return resolved[i].key < resolved[j].key
	})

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
	srcHashes := make(map[string]string, len(resolved))
	for _, r := range resolved {
		h, err := SHA256File(r.absSP)
		if err != nil {
			return FreezeManifest{}, fmt.Errorf("source hash %s: %w", r.key, err)
		}
		srcHashes[r.key] = h
	}
	return FreezeManifest{
		PreregSHA256:   pHash,
		LedgerSHA256:   lHash,
		SnapshotSHA256: sHash,
		SourceHashes:   srcHashes,
	}, nil
}
