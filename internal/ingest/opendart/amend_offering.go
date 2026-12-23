package opendart

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

type unitsState uint8

const (
	unitsAbsent unitsState = iota
	unitsUnreadable
	unitsBlank
	unitsStated
)

type offeringUnits struct {
	state unitsState
	count int64
}

type offeringKey struct {
	units       offeringUnits
	payMonthDay int
}

func (k offeringKey) admits(claimed offeringKey) bool {
	switch claimed.units.state {
	case unitsUnreadable:
		return false
	case unitsStated:
		if k.units != claimed.units {
			return false
		}
	}
	return claimed.payMonthDay == 0 || k.payMonthDay == 0 || k.payMonthDay == claimed.payMonthDay
}

const (
	newSharesRowLabel   = "1.신주의종류와수"
	paymentDateRowLabel = "9.납입일"
	bondSeriesRowLabel  = "1.사채의종류"
)

var (
	reShareCountCell = regexp.MustCompile(`\d{1,3}(?:,\d{3})+|\d+`)
	reFootnoteMarker = regexp.MustCompile(`주\s*\d+\s*\)`)
)

type amendedRow struct {
	before, after, current string
	found, corrected       bool
}

func readAmendedRow(lines []string, label string, bodyValue func(cells []string) (string, bool)) amendedRow {
	var r amendedRow
	for _, line := range lines {
		head, _, _ := strings.Cut(line, "|")
		if !strings.HasPrefix(stripInlineSpaces(head), label) {
			continue
		}
		r.found = true
		cells := strings.Split(line, "|")
		if v, ok := bodyValue(cells); ok {
			r.current = v
			continue
		}
		if !r.corrected && len(cells) >= 3 {
			r.before, r.after, r.corrected = cells[len(cells)-2], cells[len(cells)-1], true
		}
	}
	return r
}

func claimedAndCurrent[T comparable](r amendedRow, parse func(string) T, unknown T) (claimed, current T) {
	current = parse(r.current)
	if !r.corrected {
		return current, current
	}
	if before := parse(r.before); before != unknown && parse(r.after) == current {
		return before, current
	}
	return unknown, current
}

func shareUnitsCell(cell string) offeringUnits {
	if stripInlineSpaces(cell) == "-" {
		return offeringUnits{state: unitsBlank}
	}
	m := reShareCountCell.FindString(reFootnoteMarker.ReplaceAllString(cell, ""))
	n, err := strconv.ParseInt(strings.ReplaceAll(m, ",", ""), 10, 64)
	if m == "" || err != nil || n <= 0 {
		return offeringUnits{state: unitsUnreadable}
	}
	return offeringUnits{state: unitsStated, count: n}
}

func paymentMonthDayCell(cell string) int {
	dt, ok := leadingDARTDate(cell)
	if !ok {
		return 0
	}
	return int(dt.Month())*100 + dt.Day()
}

func rightsOffering(lines []string) (claimed, current offeringKey) {
	shares := readAmendedRow(lines, newSharesRowLabel, func(cells []string) (string, bool) {
		if len(cells) == 3 && strings.HasPrefix(stripInlineSpaces(cells[1]), "보통주식") {
			return cells[2], true
		}
		return "", false
	})
	payment := readAmendedRow(lines, paymentDateRowLabel, func(cells []string) (string, bool) {
		if len(cells) == 2 {
			return cells[1], true
		}
		return "", false
	})
	if shares.found {
		claimed.units, current.units = claimedAndCurrent(shares, shareUnitsCell, offeringUnits{state: unitsUnreadable})
	}
	claimed.payMonthDay, current.payMonthDay = claimedAndCurrent(payment, paymentMonthDayCell, 0)
	return claimed, current
}

func bondSeries(lines []string) offeringKey {
	for _, line := range lines {
		cells := strings.Split(line, "|")
		if len(cells) >= 3 && stripInlineSpaces(cells[0]) == bondSeriesRowLabel && stripInlineSpaces(cells[1]) == "회차" {
			return offeringKey{units: shareUnitsCell(cells[2])}
		}
	}
	return offeringKey{units: offeringUnits{state: unitsUnreadable}}
}

func filingOffering(key chainGroupKey, plainText string) (claimed, current offeringKey) {
	switch {
	case key.family == event.FamilyRights:
		return rightsOffering(strings.Split(plainText, "\n"))
	case key.family == "" && strings.Contains(key.reportType, "사채"):
		s := bondSeries(strings.Split(plainText, "\n"))
		return s, s
	}
	return offeringKey{}, offeringKey{}
}
