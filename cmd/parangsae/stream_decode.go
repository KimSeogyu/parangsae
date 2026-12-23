package main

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

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func appendBoundedFrag(buf, frag []byte, maxBytes int) ([]byte, error) {
	if len(buf)+len(frag) > maxBytes {
		return nil, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
	}
	return append(buf, frag...), nil
}

func readBoundedJSONLLine(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil || errors.Is(err, io.EOF) {
			out, sizeErr := appendBoundedFrag(buf, frag, maxBytes)
			if sizeErr != nil {
				return nil, false, sizeErr
			}
			return out, errors.Is(err, io.EOF), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
			}
			buf = append(buf, frag...)
			continue
		}
		return nil, false, err
	}
}

type streamLineReader struct {
	br     *bufio.Reader
	lineNo int
}

type numberedLine struct {
	no  int
	raw []byte
}

func (lr *streamLineReader) nextLines() ([]numberedLine, bool, error) {
	var lines []numberedLine
	size := 0
	for size < streamDecodeWindowBytes {
		rawLine, atEOF, err := readBoundedJSONLLine(lr.br, maxStreamJSONLLineBytes)
		if err != nil {
			return lines, false, fmt.Errorf("line %d: %w", lr.lineNo+1, err)
		}
		if atEOF && len(rawLine) == 0 {
			return lines, false, nil
		}
		lr.lineNo++
		if line := bytes.TrimSpace(rawLine); len(line) != 0 {
			lines = append(lines, numberedLine{no: lr.lineNo, raw: line})
			size += len(line)
		}
		if atEOF {
			return lines, false, nil
		}
	}
	return lines, true, nil
}

func (lr *streamLineReader) nextWindow() ([]streamItem, bool, error) {
	lines, more, err := lr.nextLines()
	items := make([]streamItem, len(lines))
	for i, l := range lines {
		items[i].line, items[i].raw = l.no, l.raw
	}
	return items, more, err
}

func decodeStreamRecordLine(line []byte) (StreamRecord, error) {
	if rec, ok := decodePlainBarLine(line); ok {
		return rec, nil
	}
	return decodeStreamRecordJSON(line)
}

func decodeStreamRecordJSON(line []byte) (StreamRecord, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var rec StreamRecord
	if err := dec.Decode(&rec); err != nil {
		return StreamRecord{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return StreamRecord{}, errors.New("unexpected trailing JSON data")
	}
	return rec, nil
}

func DecodeStreamJSONL(r io.Reader) (*timeline.Stream, string, error) {
	h := sha256.New()
	lr := streamLineReader{br: bufio.NewReaderSize(io.TeeReader(r, h), 64*1024)}
	builder := newStreamFactBuilder()
	var facts []timeline.Fact
	for {
		window, more, readErr := lr.nextWindow()
		prepareStreamItems(window, true)
		var err error
		if facts, err = builder.commitWindow(facts, window); err != nil {
			return nil, "", err
		}
		if readErr != nil {
			return nil, "", readErr
		}
		if !more {
			break
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		return nil, "", err
	}
	return stream, hex.EncodeToString(h.Sum(nil)), nil
}

func LoadStreamJSONL(path string) (*timeline.Stream, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	return DecodeStreamJSONL(f)
}
