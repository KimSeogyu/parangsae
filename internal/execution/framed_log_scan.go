package execution

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type framedScanResult struct {
	Header      WALHeader
	Records     []WALRecord
	ValidOffset int64
}

func ReadFramedLogReadOnly(path string) (WALHeader, []WALRecord, error) {
	var f io.ReadCloser
	rawFile, err := os.Open(path)
	if err != nil {
		return WALHeader{}, nil, err
	}
	defer func() { _ = rawFile.Close() }()
	f = rawFile
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(rawFile)
		if err != nil {
			return WALHeader{}, nil, err
		}
		defer func() { _ = gz.Close() }()
		f = gz
	}
	res, err := scanFramedReader(f)
	return res.Header, res.Records, err
}

func scanFramedLogFile(f *os.File) (framedScanResult, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return framedScanResult{}, err
	}
	return scanFramedReader(f)
}

func scanFramedReader(r io.Reader) (framedScanResult, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	line1, err := readLineLimited(br)
	if err != nil || !strings.HasSuffix(line1, "\n") {
		return framedScanResult{}, UsageError("missing or incomplete WAL header")
	}
	var hdr WALHeader
	dec := json.NewDecoder(strings.NewReader(line1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&hdr); err != nil {
		return framedScanResult{}, UsageError(fmt.Sprintf("invalid WAL header: %v", err))
	}
	if err := validateWALHeader(hdr); err != nil {
		return framedScanResult{}, err
	}
	validOff := int64(len(line1))
	recs, nextOff, err := scanRecordLines(br, hdr.BaseSeq, validOff)
	return framedScanResult{Header: hdr, Records: recs, ValidOffset: nextOff}, err
}

func scanRecordLines(br *bufio.Reader, baseSeq uint64, validOff int64) ([]WALRecord, int64, error) {
	var recs []WALRecord
	expectedSeq := baseSeq + 1
	for {
		line, err := readLineLimited(br)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, 0, fmt.Errorf("%w: %w", ErrCorruptWAL, err)
		}
		if line == "" {
			return recs, validOff, nil
		}
		if rec, ok := parseAndVerifyWALLine(line, expectedSeq); ok {
			recs = append(recs, rec)
			expectedSeq++
			validOff += int64(len(line))
			if errors.Is(err, io.EOF) {
				return recs, validOff, nil
			}
			continue
		}
		if isAtReaderEOF(br, line, err) {
			return recs, validOff, nil
		}
		return nil, 0, fmt.Errorf("%w: corrupt mid-file WAL record at seq %d", ErrCorruptWAL, expectedSeq)
	}
}

func isAtReaderEOF(br *bufio.Reader, line string, readErr error) bool {
	if errors.Is(readErr, io.EOF) || !strings.HasSuffix(line, "\n") {
		return true
	}
	_, peekErr := br.Peek(1)
	return errors.Is(peekErr, io.EOF)
}

func parseAndVerifyWALLine(line string, expectedSeq uint64) (WALRecord, bool) {
	if !strings.HasSuffix(line, "\n") {
		return WALRecord{}, false
	}
	var rec WALRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return WALRecord{}, false
	}
	if rec.WALSeq != expectedSeq {
		return WALRecord{}, false
	}
	wantCRC, err := ComputeWALRecordCRC32C(rec)
	if err != nil || rec.CRC32C != wantCRC {
		return WALRecord{}, false
	}
	return rec, true
}

func readLineLimited(br *bufio.Reader) (string, error) {
	var buf bytes.Buffer
	for {
		frag, err := br.ReadSlice('\n')
		buf.Write(frag)
		if buf.Len() > maxWALLineSize {
			return "", fmt.Errorf("wal line exceeds %d bytes", maxWALLineSize)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf.String(), err
		}
	}
}

type RotatedSegment struct {
	BaseSeq uint64
	Path    string
	Gzip    bool
}

func ListRotatedSegments(walDir, prefix string) ([]RotatedSegment, error) {
	entries, err := os.ReadDir(walDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []RotatedSegment
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if seg, ok := parseRotatedName(walDir, prefix, e.Name()); ok {
			out = append(out, seg)
		}
	}
	slices.SortFunc(out, func(a, b RotatedSegment) int {
		if a.BaseSeq < b.BaseSeq {
			return -1
		}
		if a.BaseSeq > b.BaseSeq {
			return 1
		}
		return 0
	})
	return out, nil
}

func parseRotatedName(walDir, prefix, name string) (RotatedSegment, bool) {
	if !strings.HasPrefix(name, prefix+".") {
		return RotatedSegment{}, false
	}
	rest := strings.TrimPrefix(name, prefix+".")
	gz := strings.HasSuffix(rest, ".jsonl.gz")
	switch {
	case gz:
		rest = strings.TrimSuffix(rest, ".jsonl.gz")
	case strings.HasSuffix(rest, ".jsonl"):
		rest = strings.TrimSuffix(rest, ".jsonl")
	default:
		return RotatedSegment{}, false
	}
	seq, err := strconv.ParseUint(rest, 10, 64)
	if err != nil || rest == "" {
		return RotatedSegment{}, false
	}
	return RotatedSegment{BaseSeq: seq, Path: filepath.Join(walDir, name), Gzip: gz}, true
}
