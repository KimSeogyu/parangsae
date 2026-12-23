package timeline

import (
	"encoding/json"
	"testing"
)

func TestMicrosDecodingAgreesWithEncodingJSON(t *testing.T) {
	for _, in := range []string{
		"1641191400000000", "1", "0", "-1", "01", "1.0", "1e3", "999999999999999999", "9223372036854775807", "9223372036854775808",
		"1234567890123456789", "\"1\"", "null", "true", "", " 1", "1 ", "1a", "{}",
	} {
		var want int64
		wantErr := json.Unmarshal([]byte(in), &want)
		got, err := unmarshalMicros([]byte(in))
		if got != want || (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
			t.Errorf("unmarshalMicros(%q) = %d, %v; encoding/json gives %d, %v", in, got, err, want, wantErr)
		}
	}
}
