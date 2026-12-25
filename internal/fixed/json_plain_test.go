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

func TestParseInt128RejectsRepeatedPoints(t *testing.T) {
	for _, in := range []string{"1.2.3", "1..2", "..", "1.2,3", "1.234,567", "."} {
		if v, err := ParseInt128(in); !errors.Is(err, ErrInvalidText) {
			t.Errorf("ParseInt128(%q) = %v, %v; want ErrInvalidText", in, v, err)
		}
	}
	if v, err := ParseInt128("1.1234567890123"); !errors.Is(err, ErrPrecisionLoss) {
		t.Errorf("ParseInt128(13 frac digits) = %v, %v; want ErrPrecisionLoss", v, err)
	}
	for in, want := range map[string]Int128{
		"1.":             ScaleInt128,
		".5":             Int128FromRaw(Scale / 2),
		"-1,234.5":       Int128FromRaw(-1234*Scale - Scale/2),
		"0.000000000001": Int128FromRaw(1),
	} {
		if v, err := ParseInt128(in); err != nil || v != want {
			t.Errorf("ParseInt128(%q) = %v, %v; want %v", in, v, err, want)
		}
	}
}
