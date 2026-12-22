package event

import "testing"

func TestFormStatesNoneOnlyWhenEveryClassRowDoes(t *testing.T) {
	label := NewFormLabel("신주의 종류와 수")
	cases := map[string]struct {
		form string
		want bool
	}{
		"both_dashed":                   {"1. 신주의 종류와 수 | 보통주식 (주) | -\n기타주식 (주) | -\n2. 1주당 액면가액 (원) | 500\n", true},
		"both_dashed_one_cell_per_line": {"1. 신주의 종류와 수\n보통주식 (주)\n-\n기타주식 (주)\n-\n2. 1주당 액면가액 (원)\n500\n", true},
		"undecided":                     {"1. 신주의 종류와 수 | 보통주식 (주) | 미정\n", true},
		"single_row_without_classes":    {"1. 신주의 종류와 수 | -\n2. 1주당 액면가액 (원) | 500\n", true},
		"other_class_in_an_attachment":  {"1. 신주의 종류와 수 | 보통주식 (주) | -\n기타주식 (주) | 별첨 참조\n", false},
		"other_class_blank":             {"1. 신주의 종류와 수 | 보통주식 (주) | -\n기타주식 (주)\n2. 1주당 액면가액 (원) | 500\n", false},
		"common_class_in_an_attachment": {"1. 신주의 종류와 수 | 보통주식 (주) | 별첨 참조\n기타주식 (주) | -\n", false},
		"label_missing":                 {"2. 1주당 액면가액 (원) | -\n", false},
	}
	for name, tc := range cases {
		if got := label.StatesNone(tc.form); got != tc.want {
			t.Fatalf("%s: states none = %v, want %v", name, got, tc.want)
		}
	}
}

func TestFormShareClassesNeverSwapWhenACellIsBlank(t *testing.T) {
	read := func(v int64) FormNumber { return FormNumber{Value: v, Read: true} }
	unread := FormNumber{}
	label := NewFormLabel("취득예정주식")
	cases := []struct {
		name, form    string
		common, other FormNumber
	}{
		{"both_rows_filled", "1. 취득예정주식(주) | 보통주식 | 546,747\n기타주식 | -\n2. 취득예정금액(원) | 보통주식 | 1\n", read(546_747), read(0)},
		{"both_filled_one_cell_per_line", "1. 취득예정주식(주)\n보통주식\n546,747\n기타주식\n-\n2. 취득예정금액(원)\n", read(546_747), read(0)},
		{"blank_common_row", "1. 취득예정주식(주) | 보통주식\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식\n", unread, read(829_012)},
		{"blank_common_row_under_the_label", "1. 취득예정주식(주)\n보통주식\n기타주식 | 829,012\n2. 취득예정금액(원)\n", unread, read(829_012)},
		{"blank_common_row_then_unlabelled_number", "1. 취득예정주식(주) | 보통주식\n기타주식 | 829,012 | 5,000\n", unread, read(829_012)},
		{"blank_common_one_cell_per_line", "1. 취득예정주식(주)\n보통주식\n기타주식\n829,012\n2. 취득예정금액(원)\n보통주식\n", unread, unread},
		{"blank_other_row", "1. 취득예정주식(주) | 보통주식 | 546,747\n기타주식\n2. 취득예정금액(원) | 보통주식 | 1\n", read(546_747), unread},
		{"side_by_side_header", "1. 취득예정주식(주) | 보통주식 | 기타주식\n100 | 200\n", read(100), read(200)},
		{"side_by_side_header_one_cell_per_line", "1. 취득예정주식(주)\n보통주식\n기타주식\n100\n200\n", read(100), read(200)},
		{"side_by_side_header_with_one_value", "1. 취득예정주식(주) | 보통주식 | 기타주식\n829,012\n2. 취득예정금액(원)\n", unread, unread},
		{"side_by_side_header_and_values_in_one_row", "1. 취득예정주식(주) | 보통주식 | 기타주식 | 100 | 200\n", read(100), read(200)},
		{"blank_common_cell_inside_one_row", "1. 취득예정주식(주) | 보통주식 | | 기타주식 | 829,012\n2. 취득예정금액(원)\n", unread, unread},
		{"no_class_rows", "1. 취득예정주식(주) | 100\n", read(100), unread},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if common, other := label.ReadShares(tc.form); common != tc.common || other != tc.other {
				t.Fatalf("common=%+v other=%+v, want %+v %+v", common, other, tc.common, tc.other)
			}
		})
	}
}
