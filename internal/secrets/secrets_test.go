package secrets

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseEnvBytes(t *testing.T) {
	raw := strings.Join([]string{
		"",
		"# leading comment",
		"PLAIN=alpha",
		"AMBIGUOUS_INLINE_SPACE=alpha # inline comment",
		"UNQUOTED_HASH=sec#ret#123",
		"AMBIGUOUS_INLINE_TAB=sec#ret\t# tab inline comment",
		"LEADING_HASH=#leading-secret",
		"EMPTY_BEFORE_COMMENT= # empty value",
		`ESCAPED="a\"b\\c\nd\re\tf # keep" # trailing`,
		"export EXPORT_SPACE=\"val#with#hash\" # trailing",
		"export\tEXPORT_TAB='single \\\" # quoted'",
		"MALFORMED_DOUBLE=\"val\"extra",
		"MALFORMED_SINGLE='val'extra",
		"UNTERMINATED_DOUBLE=\"val",
		"EMPTY_VAL=",
		"SPACES =  spaced-value  ",
		"NO_EQUALS_LINE",
	}, "\r\n") + "\r\n"

	got := ParseEnvBytes([]byte(raw))
	cases := map[string]string{
		"PLAIN":         "alpha",
		"UNQUOTED_HASH": "sec#ret#123",
		"LEADING_HASH":  "#leading-secret",
		"ESCAPED":       "a\"b\\c\nd\re\tf # keep",
		"EXPORT_SPACE":  "val#with#hash",
		"EXPORT_TAB":    `single \" # quoted`,
		"SPACES":        "spaced-value",
	}
	for k, want := range cases {
		if got[k] != want {
			t.Fatalf("key %s: got %q want %q", k, got[k], want)
		}
	}
	for _, absent := range []string{
		"EMPTY_VAL",
		"EMPTY_BEFORE_COMMENT",
		"NO_EQUALS_LINE",
		"AMBIGUOUS_INLINE_SPACE",
		"AMBIGUOUS_INLINE_TAB",
		"MALFORMED_DOUBLE",
		"MALFORMED_SINGLE",
		"UNTERMINATED_DOUBLE",
	} {
		if _, ok := got[absent]; ok {
			t.Fatalf("expected %s to be ignored, got %q", absent, got[absent])
		}
	}
}

func TestLoadFromPrecedenceAndNoLeak(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.env")
	second := filepath.Join(dir, "second.env")
	missingFile := filepath.Join(dir, "missing.env")
	if err := os.WriteFile(first, []byte("SECRET_A=from-first\nSECRET_B=top-secret-b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("SECRET_A=from-second\nSECRET_C=from-second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envMap := map[string]string{
		"SECRET_A": "from-env",
	}
	store := LoadFrom([]string{missingFile, first, second}, func(k string) string {
		return envMap[k]
	})

	if res, ok := store.Lookup("SECRET_A"); !ok || res.Value != "from-env" || res.Name != "SECRET_A" || res.Source != "env" {
		t.Fatalf("env precedence failed: res=%+v ok=%v", res, ok)
	}
	if res, ok := store.Lookup("SECRET_B"); !ok || res.Value != "top-secret-b" || res.Source != first {
		t.Fatalf("first file precedence failed: res=%+v ok=%v", res, ok)
	}
	if res, ok := store.Lookup("SECRET_C"); !ok || res.Value != "from-second" || res.Source != second {
		t.Fatalf("second file fallback failed: res=%+v ok=%v", res, ok)
	}
	if got := store.LoadedPaths(); len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("unexpected LoadedPaths: %v", got)
	}

	reqs := []Requirement{
		{Label: "present_b", Names: []string{"SECRET_B"}},
		{Label: "missing_d", Names: []string{"SECRET_D", "SECRET_D_ALT"}},
	}
	statuses := store.Inspect(reqs)
	rawJSON, err := json.Marshal(statuses)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), "top-secret-b") {
		t.Fatalf("Inspect JSON leaked secret value")
	}

	_, err = store.Resolve(reqs)
	var mErr *MissingError
	if !errors.As(err, &mErr) {
		t.Fatalf("expected *MissingError, got %T (%v)", err, err)
	}
	if strings.Contains(err.Error(), "top-secret-b") {
		t.Fatalf("MissingError leaked secret value")
	}
	if !strings.Contains(err.Error(), "SECRET_D|SECRET_D_ALT") {
		t.Fatalf("MissingError missing accepted names: %s", err.Error())
	}
}

func TestInsecurePermissionsRefuseLoadAndFailResolve(t *testing.T) {
	dir := t.TempDir()
	wide := filepath.Join(dir, "wide.env")
	strict := filepath.Join(dir, "strict.env")
	if err := os.WriteFile(wide, []byte("WIDE_KEY=wide-secret-val\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strict, []byte("STRICT_KEY=strict-secret-val\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strict, 0o600); err != nil {
		t.Fatal(err)
	}

	store := LoadFrom([]string{wide, strict}, nil)
	warns := store.PermissionWarnings()
	if len(warns) != 1 || !strings.Contains(warns[0], wide) || !strings.Contains(warns[0], "0644") {
		t.Fatalf("unexpected permission warnings: %v", warns)
	}
	if loaded := store.LoadedPaths(); len(loaded) != 1 || loaded[0] != strict {
		t.Fatalf("expected only 0600 file in LoadedPaths, got %v", loaded)
	}
	if _, ok := store.Lookup("WIDE_KEY"); ok {
		t.Fatalf("expected 0644 file values not to be loaded into memory")
	}

	_, err := store.Resolve([]Requirement{{Label: "api_key", Names: []string{"WIDE_KEY"}}})
	if !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions, got %v", err)
	}
	var ipErr *InsecurePermissionsError
	if !errors.As(err, &ipErr) || len(ipErr.Violations) != 1 {
		t.Fatalf("expected *InsecurePermissionsError with 1 violation, got %T (%v)", err, err)
	}
	if strings.Contains(err.Error(), "wide-secret-val") {
		t.Fatalf("error leaked secret value: %v", err)
	}

	envSatisfied := LoadFrom([]string{wide}, func(k string) string {
		if k == "WIDE_KEY" {
			return "env-override-val"
		}
		return ""
	})
	vals, err := envSatisfied.Resolve([]Requirement{{Label: "api_key", Names: []string{"WIDE_KEY"}}})
	if err != nil || vals["api_key"] != "env-override-val" {
		t.Fatalf("expected env-satisfied Resolve to succeed despite wide file on disk, got vals=%v err=%v", vals, err)
	}
}

func TestDefaultCacheDir(t *testing.T) {
	override := filepath.Join(t.TempDir(), "custom-cache")
	t.Setenv("PARANGSAE_CACHE_DIR", override)
	got, err := DefaultCacheDir()
	if err != nil || got != filepath.Clean(override) {
		t.Fatalf("DefaultCacheDir override: got %q err=%v", got, err)
	}

	home := t.TempDir()
	t.Setenv("PARANGSAE_CACHE_DIR", "")
	t.Setenv("HOME", home)
	got, err = DefaultCacheDir()
	if err != nil || got != filepath.Join(home, ".cache", "parangsae") {
		t.Fatalf("DefaultCacheDir home fallback: got %q err=%v", got, err)
	}
}

func TestLoadFromUnattachedFIFONonBlocking(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "secrets.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	if err := os.Chmod(fifo, 0o600); err != nil {
		t.Fatalf("chmod fifo: %v", err)
	}

	type result struct {
		store   *Store
		elapsed time.Duration
	}
	done := make(chan result, 1)
	go func() {
		start := time.Now()
		s := LoadFrom([]string{fifo}, nil)
		done <- result{store: s, elapsed: time.Since(start)}
	}()

	var res result
	select {
	case res = <-done:
	case <-time.After(500 * time.Millisecond):
		if fd, err := syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(fd)
		}
		t.Fatalf("LoadFrom blocked >= 500ms on unattached 0600 FIFO")
	}

	if res.elapsed >= 50*time.Millisecond {
		t.Fatalf("expected LoadFrom on unattached FIFO to return in < 50ms, took %v", res.elapsed)
	}
	warns := res.store.PermissionWarnings()
	if len(warns) != 1 || !strings.Contains(warns[0], fifo) || !strings.Contains(warns[0], "not a regular file") {
		t.Fatalf("expected non-regular file permission warning for FIFO, got %v", warns)
	}
	if loaded := res.store.LoadedPaths(); len(loaded) != 0 {
		t.Fatalf("expected 0 loaded paths for FIFO, got %v", loaded)
	}
	_, err := res.store.Resolve([]Requirement{{Label: "api_key", Names: []string{"KIS_APP_KEY"}}})
	if !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions on Resolve after FIFO warning, got %v", err)
	}

	linkPath := filepath.Join(dir, "symlink.env")
	if err := os.Symlink(fifo, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	linkDone := make(chan result, 1)
	go func() {
		start := time.Now()
		s := LoadFrom([]string{linkPath}, nil)
		linkDone <- result{store: s, elapsed: time.Since(start)}
	}()
	select {
	case res = <-linkDone:
	case <-time.After(500 * time.Millisecond):
		if fd, err := syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(fd)
		}
		t.Fatalf("LoadFrom blocked >= 500ms on symlink to unattached 0600 FIFO")
	}
	if res.elapsed >= 50*time.Millisecond {
		t.Fatalf("expected LoadFrom on symlink to FIFO to return in < 50ms, took %v", res.elapsed)
	}
	if warns := res.store.PermissionWarnings(); len(warns) != 1 || !strings.Contains(warns[0], "not a regular file") {
		t.Fatalf("expected non-regular file warning for symlink to FIFO, got %v", warns)
	}
}

func TestReadSecureFile(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "valid.dat")
	want := []byte("secret-payload-bytes")
	if err := os.WriteFile(valid, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(valid, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSecureFile(valid, 1024)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("ReadSecureFile valid: got %q err=%v", got, err)
	}

	if _, err := ReadSecureFile(valid, 0); !errors.Is(err, ErrSecretFileTooLarge) {
		t.Fatalf("expected ErrSecretFileTooLarge for non-positive maxBytes, got %v", err)
	}

	missing := filepath.Join(dir, "missing.dat")
	if _, err := ReadSecureFile(missing, 1024); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected fs.ErrNotExist, got %v", err)
	}

	sym := filepath.Join(dir, "link.dat")
	if err := os.Symlink(valid, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecureFile(sym, 1024); !errors.Is(err, ErrSecretFileSymlink) {
		t.Fatalf("expected ErrSecretFileSymlink, got %v", err)
	}

	wide := filepath.Join(dir, "wide.dat")
	if err := os.WriteFile(wide, want, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecureFile(wide, 1024); !errors.Is(err, ErrSecretFilePermission) {
		t.Fatalf("expected ErrSecretFilePermission for 0644, got %v", err)
	}

	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecureFile(subDir, 1024); !errors.Is(err, ErrSecretFilePermission) {
		t.Fatalf("expected ErrSecretFilePermission for directory, got %v", err)
	}

	fifo := filepath.Join(dir, "pipe.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecureFile(fifo, 1024); !errors.Is(err, ErrSecretFilePermission) {
		t.Fatalf("expected ErrSecretFilePermission for FIFO, got %v", err)
	}

	if _, err := ReadSecureFile(valid, int64(len(want)-1)); !errors.Is(err, ErrSecretFileTooLarge) {
		t.Fatalf("expected ErrSecretFileTooLarge for oversized file, got %v", err)
	}
}

func TestDefaultSigningKeyPath(t *testing.T) {
	override := filepath.Join(t.TempDir(), "nested", "..", "court.key")
	t.Setenv("PARANGSAE_SIGNING_KEY_FILE", override)
	got, err := DefaultSigningKeyPath()
	if err != nil || got != filepath.Clean(override) {
		t.Fatalf("DefaultSigningKeyPath override: got %q err=%v", got, err)
	}

	home := t.TempDir()
	t.Setenv("PARANGSAE_SIGNING_KEY_FILE", "")
	t.Setenv("HOME", home)
	got, err = DefaultSigningKeyPath()
	want := filepath.Join(home, ".config", "parangsae", "receipt_signing.key")
	if err != nil || got != want {
		t.Fatalf("DefaultSigningKeyPath home fallback: got %q want %q err=%v", got, want, err)
	}

	t.Setenv("HOME", "")
	if _, err := DefaultSigningKeyPath(); err == nil {
		t.Fatalf("expected error when HOME and PARANGSAE_SIGNING_KEY_FILE are unset")
	}
}

func TestLoadReceiptSigningKey(t *testing.T) {
	dir := t.TempDir()
	seed := bytes.Repeat([]byte{0x2a}, ed25519.SeedSize)
	seedB64 := base64.StdEncoding.EncodeToString(seed)
	validJSON := fmt.Sprintf(`{"key_id":"court-2026","seed_base64":%q}`, seedB64)

	keyPath := filepath.Join(dir, "receipt_signing.key")
	if err := os.WriteFile(keyPath, []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}

	signer, err := LoadReceiptSigningKey(keyPath)
	if err != nil {
		t.Fatalf("LoadReceiptSigningKey valid: %v", err)
	}
	if signer.KeyID() != "court-2026" {
		t.Fatalf("KeyID: got %q want court-2026", signer.KeyID())
	}
	expectedPriv := ed25519.NewKeyFromSeed(seed)
	expectedPub := expectedPriv.Public().(ed25519.PublicKey)
	pub := signer.PublicKey()
	if !bytes.Equal(pub, expectedPub) {
		t.Fatalf("PublicKey mismatch")
	}
	pub[0] ^= 0xff
	if !bytes.Equal(signer.PublicKey(), expectedPub) {
		t.Fatalf("PublicKey must return defensive copy")
	}

	msg := []byte("parangsae:receipt:v2\n{}")
	sig, err := signer.Sign(msg)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if !ed25519.Verify(expectedPub, msg, sig) {
		t.Fatalf("ed25519.Verify failed")
	}

	for _, formatted := range []string{
		fmt.Sprintf("%v", signer),
		fmt.Sprintf("%+v", signer),
		fmt.Sprintf("%#v", signer),
	} {
		if !strings.Contains(formatted, "court-2026") || strings.Contains(formatted, seedB64) {
			t.Fatalf("signer fmt unexpected or leaked seed: %s", formatted)
		}
	}

	t.Setenv("PARANGSAE_SIGNING_KEY_FILE", keyPath)
	defaultSigner, err := LoadReceiptSigningKey("")
	if err != nil || defaultSigner.KeyID() != "court-2026" {
		t.Fatalf("LoadReceiptSigningKey empty path via env: got %v err=%v", defaultSigner, err)
	}

	if _, err := LoadReceiptSigningKey(filepath.Join(dir, "missing.key")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected fs.ErrNotExist for missing key, got %v", err)
	}

	symPath := filepath.Join(dir, "link.key")
	if err := os.Symlink(keyPath, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReceiptSigningKey(symPath); !errors.Is(err, ErrSigningKeySymlink) {
		t.Fatalf("expected ErrSigningKeySymlink, got %v", err)
	}

	widePath := filepath.Join(dir, "wide.key")
	if err := os.WriteFile(widePath, []byte(validJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(widePath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReceiptSigningKey(widePath); !errors.Is(err, ErrSigningKeyPermission) {
		t.Fatalf("expected ErrSigningKeyPermission, got %v", err)
	}

	bigPath := filepath.Join(dir, "big.key")
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte(" "), int(maxSigningKeyBytes)+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bigPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadReceiptSigningKey(bigPath); !errors.Is(err, ErrSigningKeyInvalid) {
		t.Fatalf("expected ErrSigningKeyInvalid for oversized key, got %v", err)
	}

	invalidCases := map[string]string{
		"malformed_json": `{`,
		"unknown_field":  fmt.Sprintf(`{"key_id":"court-2026","seed_base64":%q,"extra":1}`, seedB64),
		"trailing_json":  validJSON + `{}`,
		"empty_key_id":   fmt.Sprintf(`{"key_id":"   ","seed_base64":%q}`, seedB64),
		"padded_key_id":  fmt.Sprintf(`{"key_id":" court-2026 ","seed_base64":%q}`, seedB64),
		"bad_base64":     `{"key_id":"court-2026","seed_base64":"!!!"}`,
		"short_seed":     fmt.Sprintf(`{"key_id":"court-2026","seed_base64":%q}`, base64.StdEncoding.EncodeToString([]byte("short"))),
	}
	for name, body := range invalidCases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, name+".key")
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadReceiptSigningKey(p); !errors.Is(err, ErrSigningKeyInvalid) {
				t.Fatalf("%s: expected ErrSigningKeyInvalid, got %v", name, err)
			}
		})
	}

	var nilSigner *ed25519ReceiptSigner
	if nilSigner.KeyID() != "" || nilSigner.PublicKey() != nil || nilSigner.GoString() == "" {
		t.Fatalf("unexpected nilSigner metadata")
	}
	if _, err := nilSigner.Sign(msg); !errors.Is(err, ErrSigningKeyInvalid) {
		t.Fatalf("expected ErrSigningKeyInvalid for nilSigner.Sign, got %v", err)
	}
}

func TestTokenCacheFileReadWrite(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "nested", "cache")
	cachePath := filepath.Join(cacheDir, "kis_token_paper.json")
	payload := []byte(`{"access_token":"tok-123","expires_at_unix":1800000000}`)

	if err := WriteTokenCacheFile(cachePath, payload); err != nil {
		t.Fatalf("WriteTokenCacheFile: %v", err)
	}
	dirInfo, err := os.Stat(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("cache dir perm: got %04o want 0700", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Lstat(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("cache file perm: got %04o want 0600", fileInfo.Mode().Perm())
	}

	got, err := ReadTokenCacheFile(cachePath, 4096)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("ReadTokenCacheFile: got %q err=%v", got, err)
	}

	for _, bad := range []string{"", ".", dir + string(filepath.Separator)} {
		if err := WriteTokenCacheFile(bad, payload); err == nil {
			t.Fatalf("expected WriteTokenCacheFile(%q) to fail", bad)
		}
	}

	if err := os.Chmod(cachePath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTokenCacheFile(cachePath, 4096); !errors.Is(err, ErrSecretFilePermission) {
		t.Fatalf("expected ErrSecretFilePermission for 0644 token cache, got %v", err)
	}
}
