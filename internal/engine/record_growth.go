package engine

import "slices"

const minRecordGrowth = 32

func (rs *runState) projectedGrowth(recorded int) int {
	taken := len(rs.res.EquityCurve) + 1
	left := cap(rs.res.EquityCurve) - len(rs.res.EquityCurve)
	return max(recorded*left/taken, minRecordGrowth)
}

func withRoom[T any](rs *runState, records []T) []T {
	if len(records) < cap(records) {
		return records
	}
	return slices.Grow(records, rs.projectedGrowth(len(records)))
}
