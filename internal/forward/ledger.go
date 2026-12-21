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
	"math/big"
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
	ErrMissingPrereg      = errors.New("forward: preregistration sha256 required for holdout")
	ErrMissingHoldoutSHA  = errors.New("forward: HoldoutSHA256 required for holdout trial")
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

const (
	maxCanonicalJSONDepth  = 512
	maxCanonicalNumDigits  = 4096
	maxSymlinkResolveSteps = 64
)

func canonicalizeJSONNumber(numStr string) (string, error) {
	if numStr == "" {
		return "", ErrInvalidEntry
	}
	s := numStr
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	if s == "" {
		return "", ErrInvalidEntry
	}
	mant := s
	expPart := ""
	if eIdx := strings.IndexAny(s, "eE"); eIdx >= 0 {
		mant = s[:eIdx]
		expPart = s[eIdx+1:]
		if expPart == "" {
			return "", ErrInvalidEntry
		}
	}
	intDigits := mant
	fracDigits := ""
	if dotIdx := strings.IndexByte(mant, '.'); dotIdx >= 0 {
		intDigits = mant[:dotIdx]
		fracDigits = mant[dotIdx+1:]
	}
	if intDigits == "" {
		return "", ErrInvalidEntry
	}
	allDigits := intDigits + fracDigits
	firstNZ := -1
	lastNZ := -1
	for i := 0; i < len(allDigits); i++ {
		c := allDigits[i]
		if c < '0' || c > '9' {
			return "", ErrInvalidEntry
		}
		if c != '0' {
			if firstNZ < 0 {
				firstNZ = i
			}
			lastNZ = i
		}
	}
	expVal := big.NewInt(0)
	if expPart != "" {
		expSign := 1
		ep := expPart
		if ep[0] == '+' {
			ep = ep[1:]
		} else if ep[0] == '-' {
			expSign = -1
			ep = ep[1:]
		}
		if ep == "" {
			return "", ErrInvalidEntry
		}
		for i := 0; i < len(ep); i++ {
			if ep[i] < '0' || ep[i] > '9' {
				return "", ErrInvalidEntry
			}
		}
		if _, ok := expVal.SetString(ep, 10); !ok {
			return "", ErrInvalidEntry
		}
		if expSign < 0 {
			expVal.Neg(expVal)
		}
	}
	if firstNZ < 0 {
		return "0", nil
	}
	sigDigits := allDigits[firstNZ : lastNZ+1]
	baseExp := int64(len(intDigits) - firstNZ - 1)
	totalExp := new(big.Int).Add(big.NewInt(baseExp), expVal)

	canExpand := len(sigDigits) <= maxCanonicalNumDigits && totalExp.IsInt64()
	if canExpand {
		te := totalExp.Int64()
		if te < -maxCanonicalNumDigits || te >= maxCanonicalNumDigits {
			canExpand = false
		}
	}
	if !canExpand {
		var b strings.Builder
		if neg {
			b.WriteByte('-')
		}
		b.WriteByte(sigDigits[0])
		if len(sigDigits) > 1 {
			b.WriteByte('.')
			b.WriteString(sigDigits[1:])
		}
		b.WriteByte('e')
		b.WriteString(totalExp.String())
		return b.String(), nil
	}

	r, ok := new(big.Rat).SetString(numStr)
	if !ok {
		return "", ErrInvalidEntry
	}
	if r.Sign() == 0 {
		return "0", nil
	}
	isNeg := r.Sign() < 0
	num := new(big.Int).Abs(r.Num())
	den := new(big.Int).Set(r.Denom())
	if den.Cmp(big.NewInt(1)) == 0 {
		ds := num.String()
		if isNeg {
			return "-" + ds, nil
		}
		return ds, nil
	}
	a := int(den.TrailingZeroBits())
	remDen := new(big.Int).Rsh(den, uint(a))
	five := big.NewInt(5)
	one := big.NewInt(1)
	rem := new(big.Int)
	bCount := 0
	for remDen.Cmp(one) > 0 {
		remDen.QuoRem(remDen, five, rem)
		if rem.Sign() != 0 {
			return "", ErrInvalidEntry
		}
		bCount++
		if bCount > maxCanonicalNumDigits*2 {
			return "", ErrInvalidEntry
		}
	}
	k := a
	if bCount > k {
		k = bCount
	}
	scaledNum := new(big.Int).Set(num)
	if a > bCount {
		pow5 := new(big.Int).Exp(five, big.NewInt(int64(a-bCount)), nil)
		scaledNum.Mul(scaledNum, pow5)
	} else if bCount > a {
		scaledNum.Lsh(scaledNum, uint(bCount-a))
	}
	digits := scaledNum.String()
	var out strings.Builder
	if isNeg {
		out.WriteByte('-')
	}
	if len(digits) <= k {
		out.WriteString("0.")
		out.WriteString(strings.Repeat("0", k-len(digits)))
		out.WriteString(digits)
	} else {
		split := len(digits) - k
		out.WriteString(digits[:split])
		out.WriteByte('.')
		out.WriteString(digits[split:])
	}
	return out.String(), nil
}

type canonicalKV struct {
	key string
	val []byte
}

func parseCanonicalValue(dec *json.Decoder, depth int) ([]byte, error) {
	if depth > maxCanonicalJSONDepth {
		return nil, ErrInvalidEntry
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, ErrInvalidEntry
	}
	return parseCanonicalFromToken(dec, tok, depth)
}

func parseCanonicalFromToken(dec *json.Decoder, tok json.Token, depth int) ([]byte, error) {
	if depth > maxCanonicalJSONDepth {
		return nil, ErrInvalidEntry
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			seen := make(map[string]bool)
			var fields []canonicalKV
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, ErrInvalidEntry
				}
				key, ok := kt.(string)
				if !ok || seen[key] {
					return nil, ErrInvalidEntry
				}
				seen[key] = true
				valBytes, err := parseCanonicalValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				fields = append(fields, canonicalKV{key: key, val: valBytes})
			}
			endTok, err := dec.Token()
			if err != nil || endTok != json.Delim('}') {
				return nil, ErrInvalidEntry
			}
			sort.Slice(fields, func(i, j int) bool {
				return fields[i].key < fields[j].key
			})
			var buf bytes.Buffer
			buf.WriteByte('{')
			for i, f := range fields {
				if i > 0 {
					buf.WriteByte(',')
				}
				kb, err := json.Marshal(f.key)
				if err != nil {
					return nil, ErrInvalidEntry
				}
				buf.Write(kb)
				buf.WriteByte(':')
				buf.Write(f.val)
			}
			buf.WriteByte('}')
			return buf.Bytes(), nil
		case '[':
			var elems [][]byte
			for dec.More() {
				el, err := parseCanonicalValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				elems = append(elems, el)
			}
			endTok, err := dec.Token()
			if err != nil || endTok != json.Delim(']') {
				return nil, ErrInvalidEntry
			}
			var buf bytes.Buffer
			buf.WriteByte('[')
			for i, el := range elems {
				if i > 0 {
					buf.WriteByte(',')
				}
				buf.Write(el)
			}
			buf.WriteByte(']')
			return buf.Bytes(), nil
		default:
			return nil, ErrInvalidEntry
		}
	case json.Number:
		cs, err := canonicalizeJSONNumber(string(v))
		if err != nil {
			return nil, err
		}
		return []byte(cs), nil
	case string:
		return json.Marshal(v)
	case bool:
		if v {
			return []byte("true"), nil
		}
		return []byte("false"), nil
	case nil:
		return []byte("null"), nil
	default:
		return nil, ErrInvalidEntry
	}
}

func canonicalJSONBytes(raw json.RawMessage) ([]byte, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	out, err := parseCanonicalValue(dec, 0)
	if err != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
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
	entry.Date = strings.TrimSpace(entry.Date)
	entry.Strategy = strings.TrimSpace(entry.Strategy)
	if entry.Date == "" || entry.Strategy == "" {
		return false, ErrInvalidEntry
	}
	if len(entry.Payload) > 0 {
		canon, ok := canonicalJSONBytes(entry.Payload)
		if !ok {
			return false, ErrInvalidEntry
		}
		entry.Payload = json.RawMessage(canon)
	} else {
		entry.Payload = nil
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
		if strings.TrimSpace(e.Strategy) == entry.Strategy && strings.TrimSpace(e.Date) == entry.Date {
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
	TrialSeq            int    `json:"trial_seq"`
	HypothesisID        string `json:"hypothesis_id"`
	StrategyName        string `json:"strategy_name,omitempty"`
	PreregSHA256        string `json:"prereg_sha256"`
	DataSHA256          string `json:"data_sha256"`
	HoldoutSHA256       string `json:"holdout_sha256,omitempty"`
	HoldoutStreamSHA256 string `json:"holdout_stream_sha256,omitempty"`
	HoldoutStart        string `json:"holdout_start,omitempty"`
	HoldoutFirstDate    string `json:"holdout_first_date,omitempty"`
	HoldoutLastDate     string `json:"holdout_last_date,omitempty"`
	HoldoutUnlocked     bool   `json:"holdout_unlocked,omitempty"`
	Status              string `json:"status"`
	Date                string `json:"date"`
	Notes               string `json:"notes,omitempty"`
}

const streamDigestNotePrefix = "stream_sha256="

func extractStreamDigestFromNotes(notes string) string {
	for _, tok := range strings.Fields(notes) {
		if len(tok) >= len(streamDigestNotePrefix) && strings.EqualFold(tok[:len(streamDigestNotePrefix)], streamDigestNotePrefix) {
			v := strings.ToLower(strings.TrimSpace(tok[len(streamDigestNotePrefix):]))
			if v != "" {
				return v
			}
		}
	}
	return ""
}

func holdoutDateRangesOverlap(aStart, aEnd, bStart, bEnd string) bool {
	if aStart == "" || aEnd == "" || bStart == "" || bEnd == "" {
		return false
	}
	return aStart <= bEnd && bStart <= aEnd
}

func normalizeTrialRecord(rec TrialRecord) TrialRecord {
	rec.HypothesisID = strings.TrimSpace(rec.HypothesisID)
	rec.StrategyName = strings.TrimSpace(rec.StrategyName)
	rec.Date = strings.TrimSpace(rec.Date)
	rec.Notes = strings.TrimSpace(rec.Notes)
	rec.PreregSHA256 = strings.ToLower(strings.TrimSpace(rec.PreregSHA256))
	rec.DataSHA256 = strings.ToLower(strings.TrimSpace(rec.DataSHA256))
	rec.HoldoutSHA256 = strings.ToLower(strings.TrimSpace(rec.HoldoutSHA256))
	rec.HoldoutStreamSHA256 = strings.ToLower(strings.TrimSpace(rec.HoldoutStreamSHA256))
	rec.HoldoutStart = strings.TrimSpace(rec.HoldoutStart)
	rec.HoldoutFirstDate = strings.TrimSpace(rec.HoldoutFirstDate)
	rec.HoldoutLastDate = strings.TrimSpace(rec.HoldoutLastDate)
	if rec.HoldoutStreamSHA256 == "" {
		rec.HoldoutStreamSHA256 = extractStreamDigestFromNotes(rec.Notes)
	}
	rec.Status = strings.ToUpper(strings.TrimSpace(rec.Status))
	if rec.HoldoutUnlocked || strings.HasPrefix(rec.Status, "HOLDOUT") {
		rec.HoldoutUnlocked = true
	}
	return rec
}

func RecordTrial(path string, rec TrialRecord) (int, error) {
	rec = normalizeTrialRecord(rec)
	if rec.HypothesisID == "" {
		return 0, ErrEmptyHypothesis
	}
	isHoldout := rec.HoldoutUnlocked || strings.HasPrefix(rec.Status, "HOLDOUT")
	if isHoldout {
		rec.HoldoutUnlocked = true
		if rec.PreregSHA256 == "" {
			return 0, ErrMissingPrereg
		}
		if rec.HoldoutSHA256 == "" {
			return 0, ErrMissingHoldoutSHA
		}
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
	if isHoldout {
		recHold := rec.HoldoutSHA256
		recStream := rec.HoldoutStreamSHA256
		recNoteStream := extractStreamDigestFromNotes(rec.Notes)
		for _, rawRow := range existing {
			r := normalizeTrialRecord(rawRow)
			if !r.HoldoutUnlocked {
				continue
			}
			sameHyp := strings.EqualFold(r.HypothesisID, rec.HypothesisID)
			samePrereg := rec.PreregSHA256 != "" && strings.EqualFold(r.PreregSHA256, rec.PreregSHA256)
			rHold := r.HoldoutSHA256
			rStream := r.HoldoutStreamSHA256
			rNoteStream := extractStreamDigestFromNotes(r.Notes)
			sameHoldout := (recHold != "" && (rHold == recHold || rStream == recHold || rNoteStream == recHold)) ||
				(recStream != "" && (rHold == recStream || rStream == recStream || rNoteStream == recStream)) ||
				(recNoteStream != "" && (rHold == recNoteStream || rStream == recNoteStream || rNoteStream == recNoteStream))
			sameWindow := holdoutDateRangesOverlap(r.HoldoutFirstDate, r.HoldoutLastDate, rec.HoldoutFirstDate, rec.HoldoutLastDate) ||
				(r.HoldoutStart != "" && rec.HoldoutStart != "" && r.HoldoutStart == rec.HoldoutStart &&
					(r.HoldoutFirstDate == "" || rec.HoldoutFirstDate == ""))
			if sameHyp || samePrereg || sameHoldout || sameWindow {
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
	key    string
	realSP string
}

func isOutsideRel(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func splitPathSegments(rel string) []string {
	clean := filepath.Clean(rel)
	if clean == "." || clean == "" {
		return nil
	}
	return strings.Split(clean, string(filepath.Separator))
}

func splitRawPathSegments(p string) []string {
	if p == "" {
		return nil
	}
	parts := strings.Split(p, string(filepath.Separator))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func evalExistingPrefix(absPath string) (string, error) {
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		realCur, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realCur = filepath.Join(realCur, tail[i])
			}
			return realCur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func resolveContainedSourcePath(realRoot, relFromRoot string) (string, string, error) {
	cur := realRoot
	queue := splitPathSegments(relFromRoot)
	hops := 0
	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			next := filepath.Dir(cur)
			relCheck, err := filepath.Rel(realRoot, next)
			if err != nil || isOutsideRel(relCheck) {
				return "", "", ErrPathOutsideRoot
			}
			cur = next
			continue
		}
		next := filepath.Join(cur, seg)
		relCheck, err := filepath.Rel(realRoot, next)
		if err != nil || isOutsideRel(relCheck) {
			return "", "", ErrPathOutsideRoot
		}
		fi, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && len(queue) > 0 {
				rest := append([]string{next}, queue...)
				finalLex := filepath.Join(rest...)
				relFinal, rErr := filepath.Rel(realRoot, finalLex)
				if rErr != nil || isOutsideRel(relFinal) {
					return "", "", ErrPathOutsideRoot
				}
			}
			return "", "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		hops++
		if hops > maxSymlinkResolveSteps {
			return "", "", fmt.Errorf("symlink loop: %w", ErrInvalidEntry)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", "", err
		}
		if filepath.IsAbs(target) {
			cand, err := evalExistingPrefix(target)
			if err != nil {
				return "", "", err
			}
			candRel, err := filepath.Rel(realRoot, cand)
			if err != nil || isOutsideRel(candRel) {
				return "", "", ErrPathOutsideRoot
			}
			cur = realRoot
			queue = append(splitPathSegments(candRel), queue...)
			continue
		}
		targetSegs := splitRawPathSegments(target)
		nextQueue := make([]string, 0, len(targetSegs)+len(queue))
		nextQueue = append(nextQueue, targetSegs...)
		nextQueue = append(nextQueue, queue...)
		queue = nextQueue
	}
	realRel, err := filepath.Rel(realRoot, cur)
	if err != nil || isOutsideRel(realRel) {
		return "", "", ErrPathOutsideRoot
	}
	if realRel == "." {
		return "", "", ErrInvalidEntry
	}
	st, err := os.Stat(cur)
	if err != nil {
		return "", "", err
	}
	if !st.Mode().IsRegular() {
		return "", "", ErrInvalidEntry
	}
	return cur, filepath.ToSlash(realRel), nil
}

func ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapshotPath string, sourcePaths []string) (FreezeManifest, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", ErrInvalidEntry)
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", err)
	}
	rootInfo, err := os.Stat(realRoot)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", err)
	}
	if !rootInfo.IsDir() {
		return FreezeManifest{}, fmt.Errorf("repo root: %w", ErrInvalidEntry)
	}

	resolved := make([]resolvedSource, 0, len(sourcePaths))
	seenKeys := make(map[string]bool, len(sourcePaths))
	seenReal := make(map[string]bool, len(sourcePaths))
	for _, sp := range sourcePaths {
		if strings.TrimSpace(sp) == "" {
			return FreezeManifest{}, fmt.Errorf("source path: %w", ErrInvalidEntry)
		}
		var absSP string
		var rel string
		if filepath.IsAbs(sp) {
			absSP = filepath.Clean(sp)
			rel, err = filepath.Rel(absRoot, absSP)
			if err != nil || isOutsideRel(rel) {
				rel, err = filepath.Rel(realRoot, absSP)
				if err != nil || isOutsideRel(rel) {
					return FreezeManifest{}, fmt.Errorf("%w: %s", ErrPathOutsideRoot, sp)
				}
			}
		} else {
			absSP = filepath.Join(absRoot, sp)
			rel, err = filepath.Rel(absRoot, absSP)
			if err != nil || isOutsideRel(rel) {
				return FreezeManifest{}, fmt.Errorf("%w: %s", ErrPathOutsideRoot, sp)
			}
		}
		if rel == "." {
			return FreezeManifest{}, fmt.Errorf("%w: %s", ErrInvalidEntry, sp)
		}
		realSP, realKey, err := resolveContainedSourcePath(realRoot, rel)
		if err != nil {
			if errors.Is(err, ErrPathOutsideRoot) || errors.Is(err, ErrInvalidEntry) {
				return FreezeManifest{}, fmt.Errorf("%w: %s", err, sp)
			}
			return FreezeManifest{}, fmt.Errorf("source path %s: %w", sp, err)
		}
		key := filepath.ToSlash(rel)
		if seenKeys[key] || seenReal[realKey] {
			return FreezeManifest{}, fmt.Errorf("%w: %s", ErrDuplicateSource, key)
		}
		seenKeys[key] = true
		seenReal[realKey] = true
		resolved = append(resolved, resolvedSource{key: key, realSP: realSP})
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
		h, err := SHA256File(r.realSP)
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
