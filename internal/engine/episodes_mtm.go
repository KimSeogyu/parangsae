package engine

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func rootSym(parent map[string]string, sym string) string {
	cur := sym
	for hops := 0; hops <= len(parent); hops++ {
		p, ok := parent[cur]
		if !ok || p == "" || p == cur {
			return cur
		}
		cur = p
	}
	return cur
}

func addChildSym(children map[string][]string, root, child string) {
	if root == "" || child == "" || root == child {
		return
	}
	for _, existing := range children[root] {
		if existing == child {
			return
		}
	}
	children[root] = append(children[root], child)
}

func episodeTotalQtyTicks(led *ledger.Ledger, root string, children []string) int64 {
	var sum int64
	if pos := led.Positions[root]; pos != nil {
		sum += pos.Qty.Ticks()
	}
	if sp := led.ShortPositions[root]; sp != nil {
		sum += sp.Qty.Ticks()
	}
	for _, ch := range children {
		if pos := led.Positions[ch]; pos != nil {
			sum += pos.Qty.Ticks()
		}
		if sp := led.ShortPositions[ch]; sp != nil {
			sum += sp.Qty.Ticks()
		}
	}
	return sum
}

func longSymMTM(led *ledger.Ledger, marks map[string]fixed.Price, sym string) (int64, error) {
	pos := led.Positions[sym]
	if pos == nil || pos.Qty.IsZero() {
		return 0, nil
	}
	mark, ok := marks[sym]
	if !ok {
		return 0, fmt.Errorf("missing mark for %s", sym)
	}
	val, err := fixed.CalcNotional(mark, pos.Qty)
	if err != nil {
		return 0, err
	}
	return val.Ticks(), nil
}

func shortSymMTM(led *ledger.Ledger, marks map[string]fixed.Price, sym string) (int64, error) {
	sp := led.ShortPositions[sym]
	if sp == nil || sp.Qty.IsZero() {
		return 0, nil
	}
	mark, ok := marks[sym]
	if !ok {
		return 0, fmt.Errorf("missing mark for short %s", sym)
	}
	val, err := fixed.CalcNotional(mark, sp.Qty)
	if err != nil {
		return 0, err
	}
	return val.Ticks(), nil
}

func addSymMTM(led *ledger.Ledger, marks map[string]fixed.Price, sym string) (int64, error) {
	longTicks, err := longSymMTM(led, marks, sym)
	if err != nil {
		return 0, err
	}
	shortTicks, err := shortSymMTM(led, marks, sym)
	if err != nil {
		return 0, err
	}
	return fixed.CheckedSub(longTicks, shortTicks)
}

func episodeMTMTicks(led *ledger.Ledger, marks map[string]fixed.Price, root string, children []string) (int64, error) {
	total, err := addSymMTM(led, marks, root)
	if err != nil {
		return 0, err
	}
	for _, ch := range children {
		d, err := addSymMTM(led, marks, ch)
		if err != nil {
			return 0, err
		}
		total, err = fixed.CheckedAdd(total, d)
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}
