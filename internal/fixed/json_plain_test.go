package fixed

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestUnquoteJSONAgreesWithEncodingJSON(t *testing.T) {
	for _, in := range []string{
		`"40050"`, `""`, `"-1.5"`, `" 7 "`, `"1,234.5"`, `"a\"b"`, `"\u0031"`, `"\n"`, "\"\n\"", "\"\x7f\"", "\"\xff\"", `"가"`, `null`, `12`, `true`,
		`"`, `"abc`, `abc"`, `"a"b"`, `"a"\`, ``, ` "7"`, `"7" `, `{}`, `["1"]`,
	} {
		var want string
		wantErr := json.Unmarshal([]byte(in), &want)
		got, err := UnquoteJSON([]byte(in))
		if got != want || (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
			t.Errorf("UnquoteJSON(%q) = %q, %v; encoding/json gives %q, %v", in, got, err, want, wantErr)
		}
	}
}

func TestParseDecimalRejectsRepeatedPoints(t *testing.T) {
	for _, in := range []string{"1.2.3", "1..2", "..", "1.2,3", "1.234,567", ".", "1.123456789"} {
		if v, err := ParseDecimal(in); !errors.Is(err, ErrInvalidText) {
			t.Errorf("ParseDecimal(%q) = %d, %v; want ErrInvalidText", in, v, err)
		}
	}
	for in, want := range map[string]int64{"1.": Scale, ".5": Scale / 2, "-1,234.5": -123_450_000_000, "0.00000001": 1} {
		if v, err := ParseDecimal(in); err != nil || v != want {
			t.Errorf("ParseDecimal(%q) = %d, %v; want %d", in, v, err, want)
		}
	}
}
