package court

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
)

const streamHasherBufferBytes = 16 << 10

type streamHasher struct {
	sum hash.Hash
	buf []byte
}

func newStreamHasher() *streamHasher {
	return &streamHasher{sum: sha256.New(), buf: make([]byte, 0, 2*streamHasherBufferBytes)}
}

func (h *streamHasher) flush() {
	_, _ = h.sum.Write(h.buf)
	h.buf = h.buf[:0]
}

func (h *streamHasher) flushFull() {
	if len(h.buf) >= streamHasherBufferBytes {
		h.flush()
	}
}

func (h *streamHasher) digest() string {
	h.flush()
	return hex.EncodeToString(h.sum.Sum(nil))
}

func hashUint64(h *streamHasher, v uint64) {
	h.buf = binary.BigEndian.AppendUint64(h.buf, v)
	h.flushFull()
}

func hashInt64(h *streamHasher, v int64) {
	hashUint64(h, uint64(v))
}

func hashBool(h *streamHasher, v bool) {
	var b byte
	if v {
		b = 1
	}
	h.buf = append(h.buf, b)
	h.flushFull()
}

func hashStr(h *streamHasher, s string) {
	hashUint64(h, uint64(len(s)))
	h.buf = append(h.buf, s...)
	h.flushFull()
}
