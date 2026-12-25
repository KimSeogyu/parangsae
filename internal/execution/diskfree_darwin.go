//go:build darwin

package execution

import (
	"math"
	"math/bits"
	"syscall"
)

func diskFreeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 || st.Bavail <= 0 {
		return 0, nil
	}
	hi, lo := bits.Mul64(uint64(st.Bavail), uint64(st.Bsize))
	if hi > 0 {
		return math.MaxUint64, nil
	}
	return lo, nil
}
