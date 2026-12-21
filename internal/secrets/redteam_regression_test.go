package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRT_V15_OversizedFileSymlinkMalformedQuotesAndStoreRedaction(t *testing.T) {
	dir := t.TempDir()

	oversized := filepath.Join(dir, "oversized.env")
	pad := strings.Repeat("A", (1<<20)+100)
	if err := os.WriteFile(oversized, []byte("BIG_KEY="+pad+"TAIL_MARKER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(oversized, 0o600); err != nil {
		t.Fatal(err)
	}
	stBig := LoadFrom([]string{oversized}, nil)
	if _, _, _, ok := stBig.Lookup("BIG_KEY"); ok {
		t.Fatal("expected >1MiB secrets file to be rejected instead of silently truncated")
	}
	if len(stBig.PermissionWarnings()) == 0 {
		t.Fatal("expected warning recorded for oversized secrets file")
	}
	if _, err := stBig.Resolve([]Requirement{{Label: "big", Names: []string{"BIG_KEY"}}}); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected Resolve to fail on oversized secrets file, got %v", err)
	}

	parsed := ParseEnvBytes([]byte("K1=DUMMY_VAL #secret\nK2=\"DUMMY_Q\"extra\nK3='DUMMY_SQ'extra\nK4=\"unterminated\nK5=\"DUMMY_OK # kept\" # trailing\n"))
	if _, ok := parsed["K1"]; ok {
		t.Fatalf("expected unquoted ' #' to be rejected rather than truncated, got %q", parsed["K1"])
	}
	if _, ok := parsed["K2"]; ok {
		t.Fatalf("expected malformed double-quoted trailing text rejected, got %q", parsed["K2"])
	}
	if _, ok := parsed["K3"]; ok {
		t.Fatalf("expected malformed single-quoted trailing text rejected, got %q", parsed["K3"])
	}
	if _, ok := parsed["K4"]; ok {
		t.Fatalf("expected unterminated double quote rejected, got %q", parsed["K4"])
	}
	if parsed["K5"] != "DUMMY_OK # kept" {
		t.Fatalf("expected valid quoted value with '#' preserved, got %q", parsed["K5"])
	}

	target := filepath.Join(dir, "real.env")
	sym := filepath.Join(dir, "link.env")
	if err := os.WriteFile(target, []byte("SYM_KEY=DUMMY_SYM_VAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, sym); err != nil {
		t.Fatal(err)
	}
	stSym := LoadFrom([]string{sym}, nil)
	if _, _, _, ok := stSym.Lookup("SYM_KEY"); ok {
		t.Fatal("expected symlink secrets file not to be followed")
	}
	if len(stSym.PermissionWarnings()) == 0 {
		t.Fatal("expected warning recorded for symlink secrets file")
	}

	realStore := LoadFrom([]string{target}, nil)
	for _, formatted := range []string{
		fmt.Sprintf("%v", realStore),
		fmt.Sprintf("%+v", realStore),
		fmt.Sprintf("%#v", realStore),
		fmt.Sprintf("%+v", *realStore),
		fmt.Sprintf("%+v", (*Store)(nil)),
	} {
		if strings.Contains(formatted, "DUMMY_SYM_VAL") {
			t.Fatalf("Store fmt leaked loaded secret: %s", formatted)
		}
	}
}
