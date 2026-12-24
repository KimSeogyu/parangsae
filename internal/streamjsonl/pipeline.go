package streamjsonl

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var errRecordPanic = errors.New("stream record processing panicked")

type item struct {
	line   int
	raw    []byte
	rec    Record
	parser event.Parser
	fact   timeline.Fact
	err    error
}

func (it *item) check(decodeJSON bool) {
	defer func() {
		if r := recover(); r != nil {
			it.parser = nil
			it.err = fmt.Errorf("%w: %v", errRecordPanic, r)
		}
	}()
	if decodeJSON {
		rec, err := decodeLine(it.raw)
		it.raw = nil
		if err != nil {
			it.err = err
			return
		}
		it.rec = rec
	}
	it.fact, it.parser, it.err = checkRecord(it.rec)
}

func (it *item) parse() {
	defer func() {
		if r := recover(); r != nil {
			it.err = fmt.Errorf("disclosure %s: %w: %v", it.rec.Disclosure.RceptNo, errRecordPanic, r)
		}
		it.parser = nil
	}()
	it.fact, it.err = parseDisclosure(it.rec, it.parser)
}

func prepareItems(items []item, decodeJSON bool) {
	var firstErr atomic.Int64
	firstErr.Store(int64(len(items)))
	runWorkers(len(items), func(i int) {
		if int64(i) > firstErr.Load() {
			return
		}
		items[i].check(decodeJSON)
		if items[i].err != nil {
			lowerErrIndex(&firstErr, i)
		}
	})
	pending := pendingParses(items[:firstErr.Load()])
	runWorkers(len(pending), func(k int) {
		i := pending[k]
		if int64(i) > firstErr.Load() {
			return
		}
		items[i].parse()
		if items[i].err != nil {
			lowerErrIndex(&firstErr, i)
		}
	})
}

func pendingParses(items []item) []int {
	var pending []int
	for i := range items {
		if items[i].parser != nil {
			pending = append(pending, i)
		}
	}
	sort.SliceStable(pending, func(a, b int) bool {
		return len(items[pending[a]].rec.Disclosure.PlainText) > len(items[pending[b]].rec.Disclosure.PlainText)
	})
	return pending
}

func runWorkers(n int, work func(int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), n) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < n; i = int(next.Add(1) - 1) {
				work(i)
			}
		})
	}
	wg.Wait()
}

func lowerErrIndex(idx *atomic.Int64, i int) {
	for {
		cur := idx.Load()
		if int64(i) >= cur || idx.CompareAndSwap(cur, int64(i)) {
			return
		}
	}
}
