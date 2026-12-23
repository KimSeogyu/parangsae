package main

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

var errStreamRecordPanic = errors.New("stream record processing panicked")

type streamItem struct {
	line   int
	raw    []byte
	rec    StreamRecord
	parser event.Parser
	fact   timeline.Fact
	err    error
}

func (it *streamItem) check(decodeJSON bool) {
	defer func() {
		if r := recover(); r != nil {
			it.parser = nil
			it.err = fmt.Errorf("%w: %v", errStreamRecordPanic, r)
		}
	}()
	if decodeJSON {
		rec, err := decodeStreamRecordLine(it.raw)
		it.raw = nil
		if err != nil {
			it.err = err
			return
		}
		it.rec = rec
	}
	it.fact, it.parser, it.err = checkStreamRecord(it.rec)
}

func (it *streamItem) parse() {
	defer func() {
		if r := recover(); r != nil {
			it.err = fmt.Errorf("disclosure %s: %w: %v", it.rec.Disclosure.RceptNo, errStreamRecordPanic, r)
		}
		it.parser = nil
	}()
	it.fact, it.err = parseStreamDisclosure(it.rec, it.parser)
}

func prepareStreamItems(items []streamItem, decodeJSON bool) {
	var firstErr atomic.Int64
	firstErr.Store(int64(len(items)))
	runStreamWorkers(len(items), func(i int) {
		if int64(i) > firstErr.Load() {
			return
		}
		items[i].check(decodeJSON)
		if items[i].err != nil {
			lowerStreamErrIndex(&firstErr, i)
		}
	})
	pending := pendingStreamParses(items[:firstErr.Load()])
	runStreamWorkers(len(pending), func(k int) {
		i := pending[k]
		if int64(i) > firstErr.Load() {
			return
		}
		items[i].parse()
		if items[i].err != nil {
			lowerStreamErrIndex(&firstErr, i)
		}
	})
}

func pendingStreamParses(items []streamItem) []int {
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

func runStreamWorkers(n int, work func(int)) {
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

func lowerStreamErrIndex(idx *atomic.Int64, i int) {
	for {
		cur := idx.Load()
		if int64(i) >= cur || idx.CompareAndSwap(cur, int64(i)) {
			return
		}
	}
}
