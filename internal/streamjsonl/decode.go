package streamjsonl

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	maxLineBytes      = 160 << 20
	decodeWindowBytes = 4 << 20
)

type ReadError struct {
	Err error
}

func (e ReadError) Error() string { return e.Err.Error() }

func (e ReadError) Unwrap() error { return e.Err }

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
		return nil, false, ReadError{Err: err}
	}
}

type lineReader struct {
	br     *bufio.Reader
	lineNo int
}

type numberedLine struct {
	no  int
	raw []byte
}

func (lr *lineReader) nextLines() ([]numberedLine, bool, error) {
	var lines []numberedLine
	size := 0
	for size < decodeWindowBytes {
		rawLine, atEOF, err := readBoundedJSONLLine(lr.br, maxLineBytes)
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

func (lr *lineReader) nextWindow() ([]item, bool, error) {
	lines, more, err := lr.nextLines()
	items := make([]item, len(lines))
	for i, l := range lines {
		items[i].line, items[i].raw = l.no, l.raw
	}
	return items, more, err
}

func decodeLine(line []byte) (Record, error) {
	if rec, ok := decodePlainBarLine(line); ok {
		return rec, nil
	}
	return decodeJSON(line)
}

func decodeJSON(line []byte) (Record, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var rec Record
	if err := dec.Decode(&rec); err != nil {
		return Record{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Record{}, errors.New("unexpected trailing JSON data")
	}
	return rec, nil
}

func Decode(r io.Reader) (*timeline.Stream, string, error) {
	h := sha256.New()
	lr := lineReader{br: bufio.NewReaderSize(io.TeeReader(r, h), 64*1024)}
	builder := newFactBuilder()
	var facts []timeline.Fact
	for {
		window, more, readErr := lr.nextWindow()
		prepareItems(window, true)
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
