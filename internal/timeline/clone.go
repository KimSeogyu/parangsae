package timeline

type Cloner interface {
	Clone() any
}

type PtrCloner interface {
	ClonePtr() any
}

func ClonePayload(p any) any {
	return clonePayload(p)
}

func isMutablePayload(p any) bool {
	switch v := p.(type) {
	case nil, bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		string, Date, EventTs, AvailableTs, ReceivedTs, DecisionTime, Timestamps:
		return false
	case Fact:
		return isMutablePayload(v.Payload)
	case PtrCloner, Cloner,
		[]byte, []string, []bool, []int, []int64, []uint64, []any,
		map[string]any, map[string]string, map[string]bool, map[string]int, map[string]int64, map[string]uint64,
		map[int]any, map[int]string, map[int]int, map[int]int64,
		*bool, *int, *int64, *uint64, *string, *Fact:
		return true
	default:
		return false
	}
}

func cloneSlice[T any](s []T) []T {
	if s == nil {
		return nil
	}
	cp := make([]T, len(s))
	copy(cp, s)
	return cp
}

func cloneAnySlice(s []any) []any {
	if s == nil {
		return nil
	}
	cp := make([]any, len(s))
	for i, elem := range s {
		cp[i] = clonePayload(elem)
	}
	return cp
}

func cloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	cp := make(map[K]V, len(m))
	for k, val := range m {
		cp[k] = val
	}
	return cp
}

func cloneAnyMap[K comparable](m map[K]any) map[K]any {
	if m == nil {
		return nil
	}
	cp := make(map[K]any, len(m))
	for k, val := range m {
		cp[k] = clonePayload(val)
	}
	return cp
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func cloneSlicePayload(p any) (any, bool) {
	switch v := p.(type) {
	case []byte:
		return cloneSlice(v), true
	case []string:
		return cloneSlice(v), true
	case []bool:
		return cloneSlice(v), true
	case []int:
		return cloneSlice(v), true
	case []int64:
		return cloneSlice(v), true
	case []uint64:
		return cloneSlice(v), true
	case []any:
		return cloneAnySlice(v), true
	default:
		return nil, false
	}
}

func cloneMapPayload(p any) (any, bool) {
	switch v := p.(type) {
	case map[string]any:
		return cloneAnyMap(v), true
	case map[string]string:
		return cloneMap(v), true
	case map[string]bool:
		return cloneMap(v), true
	case map[string]int:
		return cloneMap(v), true
	case map[string]int64:
		return cloneMap(v), true
	case map[string]uint64:
		return cloneMap(v), true
	case map[int]any:
		return cloneAnyMap(v), true
	case map[int]string:
		return cloneMap(v), true
	case map[int]int:
		return cloneMap(v), true
	case map[int]int64:
		return cloneMap(v), true
	default:
		return nil, false
	}
}

func clonePtrPayload(p any) (any, bool) {
	switch v := p.(type) {
	case *Fact:
		if v == nil {
			return (*Fact)(nil), true
		}
		cp := cloneFact(*v)
		return &cp, true
	case *bool:
		return clonePtr(v), true
	case *int:
		return clonePtr(v), true
	case *int64:
		return clonePtr(v), true
	case *uint64:
		return clonePtr(v), true
	case *string:
		return clonePtr(v), true
	default:
		return nil, false
	}
}

func clonePayload(p any) any {
	switch v := p.(type) {
	case nil, bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		string, Date, EventTs, AvailableTs, ReceivedTs, DecisionTime, Timestamps:
		return v
	case Fact:
		return cloneFact(v)
	case PtrCloner:
		return v.ClonePtr()
	case Cloner:
		return v.Clone()
	}
	if cp, ok := cloneSlicePayload(p); ok {
		return cp
	}
	if cp, ok := cloneMapPayload(p); ok {
		return cp
	}
	if cp, ok := clonePtrPayload(p); ok {
		return cp
	}
	return p
}

func cloneFact(f Fact) Fact {
	if isMutablePayload(f.Payload) {
		f.Payload = clonePayload(f.Payload)
	}
	return f
}
