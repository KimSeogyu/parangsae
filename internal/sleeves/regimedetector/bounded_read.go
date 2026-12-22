package regimedetector

import (
	"errors"
	"io"
)

const maxHTTPResponseBytes = 8 << 20

var ErrResponseTooLarge = errors.New("regimedetector: response exceeds size limit")

func readBounded(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxHTTPResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxHTTPResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}
