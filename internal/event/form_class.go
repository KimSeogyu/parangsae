package event

import (
	"cmp"
	"strings"
)

type formCell struct {
	text string
	row  int
}

type formCellLabels struct {
	unit    string
	classes []int
}

func stripFormCellLabels(cell string) (string, formCellLabels) {
	var labels formCellLabels
	for {
		if m := reFormUnit.FindStringSubmatch(cell); m != nil {
			labels.unit = StripInlineSpaces(m[1])
			cell = cell[len(m[0]):]
			continue
		}
		if loc := reFormCommon.FindStringIndex(cell); loc != nil {
			labels.classes = append(labels.classes, 0)
			cell = cell[loc[1]:]
			continue
		}
		if loc := reFormOther.FindStringIndex(cell); loc != nil {
			labels.classes = append(labels.classes, 1)
			cell = cell[loc[1]:]
			continue
		}
		loc := reFormQualifier.FindStringIndex(cell)
		if loc == nil {
			return strings.TrimSpace(cell), labels
		}
		cell = cell[loc[1]:]
	}
}

func leadingFormCells(tail string) []formCell {
	cells := make([]formCell, 0, maxFormCells)
	row := 0
	for len(cells) < maxFormCells {
		end := strings.IndexAny(tail, "\n|")
		if end < 0 {
			return append(cells, formCell{text: tail, row: row})
		}
		cells = append(cells, formCell{text: tail[:end], row: row})
		if tail[end] == '\n' {
			row++
		}
		tail = tail[end+1:]
	}
	return cells
}

type formClassLabel struct {
	slot int
	row  int
}

type formClassPairing struct {
	numbers  [2]FormNumber
	waiting  []formClassLabel
	values   []FormNumber
	labelled bool
}

func (p *formClassPairing) expect(slots []int, row int) {
	if len(slots) == 0 {
		return
	}
	if len(p.values) > 0 {
		p.waiting, p.values = nil, nil
	}
	for _, slot := range slots {
		p.waiting = append(p.waiting, formClassLabel{slot: slot, row: row})
	}
	p.labelled = true
}

func (p *formClassPairing) accept(n FormNumber, row int) bool {
	if len(p.waiting) == 0 {
		if p.labelled {
			return false
		}
		p.expect([]int{0}, row)
	}
	if len(p.values) == 0 {
		p.dropLabelsOfBlankRows(row)
	}
	p.values = append(p.values, n)
	return len(p.values) < len(p.waiting) || p.assign()
}

func (p *formClassPairing) dropLabelsOfBlankRows(valueRow int) {
	var sameRow []formClassLabel
	for _, label := range p.waiting {
		if label.row == valueRow {
			sameRow = append(sameRow, label)
		}
	}
	if len(sameRow) > 0 {
		p.waiting = sameRow
	}
}

func (p *formClassPairing) assign() bool {
	for i, label := range p.waiting {
		if p.numbers[label.slot].Read {
			return false
		}
		p.numbers[label.slot] = p.values[i]
	}
	p.waiting, p.values = nil, nil
	return true
}

func (l FormLabel) readByClass(form, defaultUnit string, parse formValueParser) [2]FormNumber {
	var pairing formClassPairing
	tail, ok := l.Tail(form)
	if !ok {
		return pairing.numbers
	}
	unit := ""
	for _, cell := range leadingFormCells(tail) {
		value, labels := stripFormCellLabels(cell.text)
		unit = cmp.Or(labels.unit, unit)
		pairing.expect(labels.classes, cell.row)
		if value == "" {
			continue
		}
		n := parseFormNumber(value, cmp.Or(unit, defaultUnit), parse)
		if !n.Read || !pairing.accept(n, cell.row) {
			break
		}
	}
	return pairing.numbers
}
