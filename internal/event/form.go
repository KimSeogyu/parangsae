package event

import (
	"cmp"
	"regexp"
	"strings"
)

const (
	maxFormCells      = 8
	maxCoverLineBytes = 160
	formCellStart     = `(?:^|[\n|])[ \t]*(?:[0-9]{1,2}(?:-[0-9]{1,2})?\s*[.)]\s*)?`
	formInlineStart   = `(?:^|\s)`
)

var (
	reFormEnd       = regexp.MustCompile(`(?m)^[ \t]*(?:【|[0-9]{1,2}\s*\.\s*기\s*타\s*투\s*자\s*판\s*단)`)
	reFormUnit      = regexp.MustCompile(`^\s*[(\[]\s*(?:단\s*위\s*[:：]?\s*)?(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원|만\s*주|천\s*주|주)\s*(?:/\s*주\s*)?[)\]]`)
	reFormCommon    = regexp.MustCompile(`^\s*(?:기\s*명\s*식\s*)?보\s*통\s*주(?:\s*식)?`)
	reFormOther     = regexp.MustCompile(`^\s*(?:기\s*타|종\s*류|우\s*선)\s*주(?:\s*식)?`)
	reFormQualifier = regexp.MustCompile(`^\s*(?:[:：]|해\s*지\s*전|[(\[]\s*(?:\*|주)\s*[0-9]+\s*[)\]])`)
	reFormNone      = regexp.MustCompile(`^\s*(?:-|미\s*정|미\s*확\s*정|해\s*당\s*(?:사\s*항\s*)?없\s*음|없\s*음)\s*$`)
	reFormNumber    = regexp.MustCompile(`^\s*[(△▲+-]?\s*[0-9][0-9,]*(?:\s+,[0-9,]+)*(?:\.[0-9]+)?\s*\)?\s*(?:조|억|백\s*만|만|천)?\s*(?:원|주)?(?:\s*[0-9][0-9,]*\s*억\s*원?)?`)
)

type FormNumber struct {
	Value int64
	Read  bool
}

type FormLabel []*regexp.Regexp

func spacedLabel(name string) string {
	var sb strings.Builder
	for _, r := range StripInlineSpaces(name) {
		if sb.Len() > 0 {
			sb.WriteString(`\s*`)
		}
		sb.WriteString(regexp.QuoteMeta(string(r)))
	}
	return sb.String()
}

func NewFormLabel(names ...string) FormLabel {
	alts := make([]string, len(names))
	for i, name := range names {
		alts[i] = spacedLabel(name)
	}
	label := `(?:` + strings.Join(alts, "|") + `)`
	return FormLabel{regexp.MustCompile(formCellStart + label), regexp.MustCompile(formInlineStart + label)}
}

func isMainReportCover(line string) bool {
	if len(line) > maxCoverLineBytes {
		return false
	}
	switch StripInlineSpaces(line) {
	case "주요사항보고서", "주요사항보고서/거래소신고의무사항":
		return true
	default:
		return false
	}
}

func RestatedBody(plainText string) string {
	coverStart, prevStart := -1, 0
	prevIsCover := false
	for start := 0; start < len(plainText); {
		end := len(plainText)
		if nl := strings.IndexByte(plainText[start:], '\n'); nl >= 0 {
			end = start + nl
		}
		line := plainText[start:end]
		if prevIsCover && strings.HasPrefix(StripInlineSpaces(line[:min(len(line), maxCoverLineBytes)]), "금융위원회") {
			coverStart = prevStart
		}
		prevIsCover, prevStart = isMainReportCover(line), start
		start = end + 1
	}
	if coverStart < 0 {
		return plainText
	}
	return plainText[coverStart:]
}

func MainForm(plainText string) string {
	body := RestatedBody(plainText)
	if loc := reFormEnd.FindStringIndex(body); loc != nil {
		return body[:loc[0]]
	}
	return body
}

func (l FormLabel) Tail(form string) (string, bool) {
	for _, re := range l {
		if loc := re.FindStringIndex(form); loc != nil {
			return form[loc[1]:], true
		}
	}
	return "", false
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

func leadingFormCells(tail string) []string {
	cells := make([]string, 0, maxFormCells)
	for len(cells) < maxFormCells {
		end := strings.IndexAny(tail, "\n|")
		if end < 0 {
			return append(cells, tail)
		}
		cells = append(cells, tail[:end])
		tail = tail[end+1:]
	}
	return cells
}

type formValueParser func(token, unit string) (int64, bool)

func parseFormNumber(cell, unit string, parse formValueParser) FormNumber {
	if reFormNone.MatchString(cell) {
		return FormNumber{Read: true}
	}
	token := reFormNumber.FindString(cell)
	if token == "" {
		return FormNumber{}
	}
	if rest := cell[len(token):]; rest != "" && !strings.ContainsAny(rest[:1], " \t(") {
		return FormNumber{}
	}
	v, ok := parse(StripInlineSpaces(token), unit)
	if !ok || v < 0 {
		return FormNumber{}
	}
	return FormNumber{Value: v, Read: true}
}

func (l FormLabel) readByClass(form, defaultUnit string, parse formValueParser) [2]FormNumber {
	var slots [2]FormNumber
	tail, ok := l.Tail(form)
	if !ok {
		return slots
	}
	unit := ""
	var pending []int
	for _, cell := range leadingFormCells(tail) {
		value, labels := stripFormCellLabels(cell)
		unit = cmp.Or(labels.unit, unit)
		pending = append(pending, labels.classes...)
		if value == "" {
			continue
		}
		slot := 0
		if len(pending) > 0 {
			slot, pending = pending[0], pending[1:]
		}
		n := parseFormNumber(value, cmp.Or(unit, defaultUnit), parse)
		if !n.Read || slots[slot].Read {
			return slots
		}
		slots[slot] = n
	}
	return slots
}

func (l FormLabel) ReadWon(form string) FormNumber {
	return l.readByClass(form, DetectTableWonUnit(form), ParseWonKRW)[0]
}

func (l FormLabel) ReadShares(form string) (FormNumber, FormNumber) {
	slots := l.readByClass(form, DetectTableShareUnit(form), ParseShares)
	return slots[0], slots[1]
}

func (l FormLabel) StatesNone(form string) bool {
	tail, ok := l.Tail(form)
	if !ok {
		return false
	}
	for _, cell := range leadingFormCells(tail) {
		if value, _ := stripFormCellLabels(cell); value != "" {
			return reFormNone.MatchString(value)
		}
	}
	return false
}

type FieldRead struct {
	Name string
	Read bool
}

func UnreadFields(reads ...FieldRead) string {
	var names []string
	for _, r := range reads {
		if !r.Read {
			names = append(names, r.Name)
		}
	}
	return strings.Join(names, ",")
}
