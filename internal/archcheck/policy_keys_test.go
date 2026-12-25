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

func TestParsePolicyRejectsNestedRepeatedKeys(t *testing.T) {
	for name, body := range map[string]string{
		"exact":         `{"internal/fs": ["example.com/ext"], "internal/fs": ["example.com/ext"]}`,
		"case_variant":  `{"internal/fs": ["example.com/ext"], "Internal/FS": ["example.com/ext"]}`,
		"unicode_folds": `{"internal/fs": ["example.com/ext"], "internal/f\u017f": ["example.com/ext"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			src := `{"modules": ["internal/fs"], "allowed_ext_modules": ["example.com/ext"], "allowed_ext_importers": ` + body + `}`
			if _, err := ParsePolicy(src); err == nil || !strings.Contains(err.Error(), "duplicate policy key") {
				t.Errorf("%s: a repeated nested key would overwrite the first entry, want duplicate policy key error, got %v", name, err)
			}
		})
	}
}
