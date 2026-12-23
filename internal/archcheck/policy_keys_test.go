package archcheck

import (
	"strings"
	"testing"
)

func TestParsePolicyRejectsRepeatedKeysInAnyLetterCase(t *testing.T) {
	for name, extra := range map[string]string{
		"exact":         `"allowed_effects": [["b", "net"]]`,
		"case_variant":  `"Float_Allowed": ["a", "b"]`,
		"escaped":       `"float\u005fallowed": ["a", "b"]`,
		"unicode_folds": `"allowed_effect\u017f": [["b", "net"]]`,
	} {
		src := `{"modules": ["a", "b"], "float_allowed": ["a"], "allowed_effects": [["a", "net"]], ` + extra + `}`
		if _, err := ParsePolicy(src); err == nil || !strings.Contains(err.Error(), "duplicate policy key") {
			t.Errorf("%s: a repeated key would replace the first list, want a duplicate policy key error, got %v", name, err)
		}
	}
}
