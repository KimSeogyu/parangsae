package lftqvqm

import (
	"errors"
	"io"
)

const (
	maxHTTPResponseBytes    = 8 << 20
	maxSECCompanyFactsBytes = 64 << 20
)

var ErrResponseTooLarge = errors.New("lftqvqm: response exceeds size limit")

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}
