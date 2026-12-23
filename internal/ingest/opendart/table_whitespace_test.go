package opendart

import (
	"strings"
	"testing"
)

func TestNormalizeXMLToTextKeepsCellDelimitersAcrossPrettyPrintedTableTags(t *testing.T) {
	compact := "<TABLE><TR><TD>매수가격</TD><TD>750,000원</TD></TR></TABLE>"
	for name, raw := range map[string]string{
		"lf":   "<TABLE>\n<TR>\n<TD>매수가격</TD>\n<TD>750,000원</TD>\n</TR>\n</TABLE>",
		"crlf": "<TABLE>\r\n<TR>\r\n<TD>매수가격</TD>\r\n<TD>750,000원</TD>\r\n</TR>\r\n</TABLE>",
		"tabs": "<TABLE>\n\t<TR>\n\t\t<TD>매수가격</TD>\n\t\t<TD>750,000원</TD>\n\t</TR>\n</TABLE>",
	} {
		if got := NormalizeXMLToText([]byte(raw)); got != "매수가격 | 750,000원" {
			t.Fatalf("%s: got %q, want %q", name, got, "매수가격 | 750,000원")
		}
		if got, want := NormalizeXMLToText([]byte(raw)), NormalizeXMLToText([]byte(compact)); got != want {
			t.Fatalf("%s: pretty-printed table %q differs from single-line table %q", name, got, want)
		}
	}
}

func TestNormalizeXMLToTextRendersDARTResultPriceTableRowWise(t *testing.T) {
	raw := strings.Join([]string{
		`<SECTION-1 ACLASS="MANDATORY" APARTSOURCE="SOURCE">`,
		`<TITLE ATOC="Y" AASSOCNOTE="D-0-1-0-0">Ⅰ. 공개매수의 결과</TITLE>`,
		``,
		`<P>`,
		`<SPAN USERMARK=" 0XFF0000 B">3. 공개매수 예정수량 및 가격</SPAN>`,
		`</P>`,
		``,
		`<TABLE BORDER="1" WIDTH="645" ACLASS="NORMAL" AFIXTABLE="N">`,
		``,
		`<COLGROUP>`,
		`<COL WIDTH="341"></COL>`,
		`<COL WIDTH="286"></COL>`,
		`</COLGROUP>`,
		``,
		`<THEAD ALIGN="LEFT" VALIGN="TOP">`,
		``,
		`<TR ACOPY="Y" ADELETE="Y">`,
		`<TH WIDTH="350" VALIGN="MIDDLE" ALIGN="CENTER" HEIGHT="30">예정수량</TH>`,
		`<TH WIDTH="295" VALIGN="MIDDLE" ALIGN="CENTER" HEIGHT="30">매수가격</TH>`,
		`</TR>`,
		`</THEAD>`,
		``,
		`<TBODY>`,
		``,
		`<TR ACOPY="Y" ADELETE="Y">`,
		`<TD WIDTH="350" VALIGN="MIDDLE" ALIGN="CENTER" HEIGHT="122">1,818,182주(발행주식총수의  7.7%)</TD>`,
		`<TD WIDTH="295" VALIGN="MIDDLE" ALIGN="CENTER" HEIGHT="122">주당 55,000원</TD>`,
		`</TR>`,
		`</TBODY>`,
		`</TABLE>`,
		`<P>※ 공개매수대금은 현금으로 지급할 예정입니다.</P>`,
		`</SECTION-1>`,
	}, "\r\n")
	want := strings.Join([]string{
		"Ⅰ. 공개매수의 결과",
		"3. 공개매수 예정수량 및 가격",
		"예정수량 | 매수가격",
		"1,818,182주(발행주식총수의 7.7%) | 주당 55,000원",
		"※ 공개매수대금은 현금으로 지급할 예정입니다.",
	}, "\n")
	if got := NormalizeXMLToText([]byte(raw)); got != want {
		t.Fatalf("got:\n%q\nwant:\n%q", got, want)
	}
}

func TestNormalizeXMLToTextKeepsWhitespaceBetweenInlineTags(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"<P><SPAN>공개매수</SPAN>\n<SPAN>응모율에</SPAN></P>", "공개매수\n응모율에"},
		{"<P><SPAN>공개매수</SPAN> <SPAN>응모율에</SPAN></P>", "공개매수 응모율에"},
		{"<TABLE><TR><TD><SPAN>무조건</SPAN>\n<SPAN>전량매수</SPAN></TD>\n<TD>예</TD></TR></TABLE>", "무조건 전량매수 | 예"},
		{"<TABLE><TR><TD><P>응모주식</P>\n</TD>\n<TD>전부</TD></TR></TABLE>", "응모주식 | 전부"},
	}
	for _, tc := range cases {
		if got := NormalizeXMLToText([]byte(tc.raw)); got != tc.want {
			t.Fatalf("NormalizeXMLToText(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
