package instrpcta

import (
	"errors"
	"io"
)

const maxBISResponseBytes = 32 << 20

var ErrResponseTooLarge = errors.New("instrpcta: response exceeds size limit")

func readBounded(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBISResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBISResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return b, nil
}
