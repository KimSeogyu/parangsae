package execution

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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
	if errors.Is(flockErr, syscall.EWOULDBLOCK) || errors.Is(flockErr, syscall.EAGAIN) {
		return fmt.Errorf("%w: %w", ErrWALLocked, flockErr)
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

type walLine struct {
	data  []byte
	hasNL bool
	atEOF bool
}

func readWALLine(r *bufio.Reader, maxBytes int) (walLine, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			return walLine{}, fmt.Errorf("%w: line exceeds %d bytes", ErrCorruptWAL, maxBytes)
		}
		if err == nil {
			out := appendWALFrag(buf, frag)
			return walLine{data: out, hasNL: true}, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			buf = append(buf, frag...)
			continue
		}
		if errors.Is(err, io.EOF) {
			buf = append(buf, frag...)
			return walLine{data: buf, atEOF: true}, nil
		}
		return walLine{}, err
	}
}

func appendWALFrag(buf, frag []byte) []byte {
	if len(buf) == 0 {
		out := make([]byte, len(frag))
		copy(out, frag)
		return out
	}
	return append(buf, frag...)
}

type WAL struct {
	mu          sync.Mutex
	path        string
	file        *os.File
	hadTornTail bool
	closed      bool
	seen        map[string]OrderState
	records     []WALRecord
}

func OpenWAL(path string) (*WAL, error) {
	return openOwnedWAL(path, "")
}

func openOwnedWAL(path, venue string) (*WAL, error) {
	w := &WAL{
		path: path,
		seen: make(map[string]OrderState),
	}
	if strings.TrimSpace(path) == "" {
		return w, nil
	}
	f, err := openAndLockWALFile(path)
	if err != nil {
		return nil, err
	}
	if err := w.load(f, venue); err != nil {
		_ = flockFile(f, syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	w.file = f
	return w, nil
}

func (w *WAL) load(f *os.File, venue string) error {
	validOffset, err := scanWALRecords(f, w)
	if err != nil {
		return err
	}
	if err := w.requireVenue(venue); err != nil {
		return err
	}
	if w.hadTornTail {
		if err := truncateTornTail(f, validOffset); err != nil {
			return err
		}
	}
	_, err = f.Seek(0, io.SeekEnd)
	return err
}

func openAndLockWALFile(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("wal mkdir: %w", err)
	}
	f, created, err := createOrOpenWAL(path)
	if err != nil {
		return nil, err
	}
	if err := flockFile(f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	if created {
		if err := syncNewWAL(f, dir); err != nil {
			_ = flockFile(f, syscall.LOCK_UN)
			_ = f.Close()
			return nil, err
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = flockFile(f, syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func createOrOpenWAL(path string) (*os.File, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		return f, true, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, false, fmt.Errorf("wal open: %w", err)
	}
	f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("wal open: %w", err)
	}
	return f, false, nil
}

func syncNewWAL(f *os.File, dir string) error {
	if err := f.Sync(); err != nil {
		return fmt.Errorf("wal sync new file: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("wal sync dir: %w", err)
	}
	return nil
}

func truncateTornTail(f *os.File, validOffset int64) error {
	if err := f.Truncate(validOffset); err != nil {
		return fmt.Errorf("wal truncate torn tail: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("wal sync torn tail: %w", err)
	}
	return nil
}

type walScanner struct {
	br          *bufio.Reader
	wal         *WAL
	validOffset int64
}

func scanWALRecords(f *os.File, w *WAL) (int64, error) {
	s := walScanner{br: bufio.NewReaderSize(f, 64*1024), wal: w}
	for {
		line, err := readWALLine(s.br, maxWALLineBytes)
		if err != nil {
			return 0, err
		}
		if line.atEOF && len(line.data) == 0 {
			return s.validOffset, nil
		}
		if !line.hasNL {
			s.wal.hadTornTail = true
			return s.validOffset, nil
		}
		done, err := s.processLine(line.data)
		if err != nil {
			return 0, err
		}
		if done {
			return s.validOffset, nil
		}
	}
}

func (s *walScanner) processLine(rawLine []byte) (bool, error) {
	_, peekErr := s.br.Peek(1)
	isFinalLine := errors.Is(peekErr, io.EOF)
	if peekErr != nil && !isFinalLine {
		return false, fmt.Errorf("wal read: %w", peekErr)
	}
	trimmed := bytes.TrimSpace(rawLine)
	if len(trimmed) == 0 {
		s.validOffset += int64(len(rawLine))
		return false, nil
	}
	var rec WALRecord
	if err := json.Unmarshal(trimmed, &rec); err != nil {
		if !isFinalLine {
			return false, fmt.Errorf("%w: %w", ErrCorruptWAL, err)
		}
		s.wal.hadTornTail = true
		return true, nil
	}
	if err := validateWALRecord(rec); err != nil {
		return false, err
	}
	if rec.Kind == walVenueKind && len(s.wal.records) > 0 {
		return false, fmt.Errorf("%w: VENUE record after other records", ErrCorruptWAL)
	}
	s.validOffset += int64(len(rawLine))
	s.wal.records = append(s.wal.records, rec)
	if rec.ClientOrderID != "" {
		s.wal.seen[rec.ClientOrderID] = rec.State
	}
	return false, nil
}
