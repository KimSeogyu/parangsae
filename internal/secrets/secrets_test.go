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

	"github.com/KimSeogyu/parangsae/internal/spec"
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

	for _, bad := range []string{"", ".", dir + string(filepath.Separator), filepath.Join(dir, "other.json"), filepath.Join(dir, "kis_token_.json")} {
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

func TestRedactionHelpers(t *testing.T) {
	if got := Redact(""); got != "" {
		t.Fatalf("Redact empty: got %q want empty", got)
	}
	if got := Redact("x"); got != "[REDACTED]" {
		t.Fatalf("Redact non-empty: got %q want [REDACTED]", got)
	}

	creds := VenueCreds{
		KISAppKey:         "kis-app-key-secret",
		KISAppSecret:      "kis-app-secret-val",
		KISAccountNo:      "12345678",
		KISProdCode:       "01",
		BinanceAPIKey:     "bin-api-key-secret",
		BinanceAPISecret:  "bin-api-secret-val",
		HLAgentPrivateKey: "0xdeadbeefdeadbeef",
		HLAccountAddress:  "0x1111222233334444",
		HLVaultAddress:    "0x5555666677778888",
	}
	forbiddenCreds := []string{
		creds.KISAppKey,
		creds.KISAppSecret,
		creds.KISAccountNo,
		creds.KISProdCode,
		creds.BinanceAPIKey,
		creds.BinanceAPISecret,
		creds.HLAgentPrivateKey,
		creds.HLAccountAddress,
		creds.HLVaultAddress,
	}
	for _, formatted := range []string{
		fmt.Sprintf("%v", creds),
		fmt.Sprintf("%+v", creds),
		fmt.Sprintf("%#v", creds),
		fmt.Sprintf("%v", &creds),
		fmt.Sprintf("%#v", &creds),
	} {
		for _, secretVal := range forbiddenCreds {
			if strings.Contains(formatted, secretVal) {
				t.Fatalf("VenueCreds format leaked %q: %s", secretVal, formatted)
			}
		}
		if !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("VenueCreds format missing [REDACTED]: %s", formatted)
		}
	}
	if emptyStr := (VenueCreds{}).GoString(); emptyStr != "secrets.VenueCreds{}" {
		t.Fatalf("empty VenueCreds GoString: got %q", emptyStr)
	}

	lr := LookupResult{Value: "super-secret-lookup", Name: "API_KEY", Source: "env"}
	for _, formatted := range []string{
		fmt.Sprintf("%v", lr),
		fmt.Sprintf("%+v", lr),
		fmt.Sprintf("%#v", lr),
	} {
		if strings.Contains(formatted, lr.Value) {
			t.Fatalf("LookupResult format leaked value: %s", formatted)
		}
		if !strings.Contains(formatted, "API_KEY") || !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("LookupResult format unexpected: %s", formatted)
		}
	}
	if emptyLR := (LookupResult{}).String(); strings.Contains(emptyLR, "[REDACTED]") {
		t.Fatalf("empty LookupResult should not contain [REDACTED]: %s", emptyLR)
	}

	rs := ResolvedSet{
		Name:   "BINANCE_PAPER",
		Source: "env",
		Values: map[string]string{"api_key": "bk-secret", "api_secret": "bs-secret"},
		Names:  map[string]string{"api_key": "BINANCE_PAPER_API_KEY", "api_secret": "BINANCE_PAPER_API_SECRET"},
	}
	for _, formatted := range []string{
		fmt.Sprintf("%v", rs),
		fmt.Sprintf("%+v", rs),
		fmt.Sprintf("%#v", rs),
	} {
		if strings.Contains(formatted, "bk-secret") || strings.Contains(formatted, "bs-secret") {
			t.Fatalf("ResolvedSet format leaked value: %s", formatted)
		}
		if !strings.Contains(formatted, "BINANCE_PAPER") || !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("ResolvedSet format unexpected: %s", formatted)
		}
	}
	if emptyRS := (ResolvedSet{}).GoString(); !strings.Contains(emptyRS, "Values:{}") {
		t.Fatalf("empty ResolvedSet GoString unexpected: %s", emptyRS)
	}
}

func TestResolveVenueCredsKRX(t *testing.T) {
	env := map[string]string{
		"KIS_PAPER_APP_KEY":            "paper-key",
		"KIS_PAPER_APP_SECRET":         "paper-secret",
		"KIS_PAPER_ACCOUNT_NO":         "50001234",
		"KIS_LIVE_APP_KEY":             "live-key",
		"KIS_LIVE_APP_SECRET":          "live-secret",
		"KIS_LIVE_ACCOUNT_NO":          "60005678",
		"KIS_LIVE_PROD_CODE":           "22",
		"KIS_PAPER_ALPHA_1_APP_KEY":    "alpha-paper-key",
		"KIS_PAPER_ALPHA_1_APP_SECRET": "alpha-paper-secret",
		"KIS_PAPER_ALPHA_1_ACCOUNT_NO": "70001111",
		"KIS_LIVE_ALPHA_1_APP_KEY":     "alpha-live-key",
		"KIS_LIVE_ALPHA_1_APP_SECRET":  "alpha-live-secret",
		"KIS_LIVE_ALPHA_1_ACCOUNT_NO":  "80002222",
		"KIS_LIVE_ALPHA_1_PROD_CODE":   "03",
	}
	store := LoadFrom(nil, func(k string) string { return env[k] })

	for _, mt := range []spec.MarketType{spec.MarketEquity, spec.MarketETF} {
		got, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}, mt)
		if err != nil {
			t.Fatalf("KRX paper default (%s): %v", mt, err)
		}
		if got.KISAppKey != "paper-key" || got.KISAppSecret != "paper-secret" || got.KISAccountNo != "50001234" || got.KISProdCode != "01" {
			t.Fatalf("unexpected KRX paper default (%s) creds: %#v", mt, got)
		}

		gotLive, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDKRX, AccountID: "default"}, mt)
		if err != nil {
			t.Fatalf("KRX live default (%s): %v", mt, err)
		}
		if gotLive.KISAppKey != "live-key" || gotLive.KISAppSecret != "live-secret" || gotLive.KISAccountNo != "60005678" || gotLive.KISProdCode != "22" {
			t.Fatalf("unexpected KRX live default (%s) creds: %#v", mt, gotLive)
		}
	}

	gotNamedPaper, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "alpha_1"}, spec.MarketEquity)
	if err != nil {
		t.Fatalf("KRX paper alpha_1: %v", err)
	}
	if gotNamedPaper.KISAppKey != "alpha-paper-key" || gotNamedPaper.KISAccountNo != "70001111" || gotNamedPaper.KISProdCode != "01" {
		t.Fatalf("unexpected KRX paper alpha_1 creds: %#v", gotNamedPaper)
	}

	gotNamedLive, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDKRX, AccountID: "alpha_1"}, spec.MarketETF)
	if err != nil {
		t.Fatalf("KRX live alpha_1: %v", err)
	}
	if gotNamedLive.KISAppKey != "alpha-live-key" || gotNamedLive.KISAccountNo != "80002222" || gotNamedLive.KISProdCode != "03" {
		t.Fatalf("unexpected KRX live alpha_1 creds: %#v", gotNamedLive)
	}

	if _, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketSpot); err == nil {
		t.Fatal("expected KRX MarketSpot to fail")
	}

	paperOnly := LoadFrom(nil, func(k string) string {
		return map[string]string{
			"KIS_PAPER_APP_KEY":    "pk",
			"KIS_PAPER_APP_SECRET": "ps",
			"KIS_PAPER_ACCOUNT_NO": "pa",
			"KIS_APP_KEY":          "gk",
			"KIS_APP_SECRET":       "gs",
			"KIS_ACCOUNT_NO":       "ga",
		}[k]
	})
	if _, err := paperOnly.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketEquity); err == nil {
		t.Fatal("expected KRX EnvLive not to fall back to paper or generic KIS_*")
	}
	if _, err := paperOnly.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "beta"}, spec.MarketEquity); err == nil {
		t.Fatal("expected KRX named account not to fall back to default")
	}
}

func TestResolveVenueCredsBinance(t *testing.T) {
	env := map[string]string{
		"BINANCE_PAPER_SPOT_API_KEY":        "ps-key",
		"BINANCE_PAPER_SPOT_API_SECRET":     "ps-sec",
		"BINANCE_PAPER_PERP_API_KEY":        "pp-key",
		"BINANCE_PAPER_PERP_API_SECRET":     "pp-sec",
		"BINANCE_LIVE_API_KEY":              "l-fallback-key",
		"BINANCE_LIVE_API_SECRET":           "l-fallback-sec",
		"BINANCE_LIVE_PERP_API_KEY":         "lp-key",
		"BINANCE_LIVE_PERP_API_SECRET":      "lp-sec",
		"BINANCE_PAPER_ACC_SPOT_API_KEY":    "acc-spot-key",
		"BINANCE_PAPER_ACC_SPOT_API_SECRET": "acc-spot-sec",
		"BINANCE_LIVE_ACC_SUB_1_API_KEY":    "acc-sub1-key",
		"BINANCE_LIVE_ACC_SUB_1_API_SECRET": "acc-sub1-sec",
	}
	store := LoadFrom(nil, func(k string) string { return env[k] })

	gotPS, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketSpot)
	if err != nil || gotPS.BinanceAPIKey != "ps-key" || gotPS.BinanceAPISecret != "ps-sec" {
		t.Fatalf("BINANCE paper spot: got %#v err=%v", gotPS, err)
	}
	gotPP, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketPerp)
	if err != nil || gotPP.BinanceAPIKey != "pp-key" || gotPP.BinanceAPISecret != "pp-sec" {
		t.Fatalf("BINANCE paper perp: got %#v err=%v", gotPP, err)
	}
	gotLSFallback, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketSpot)
	if err != nil || gotLSFallback.BinanceAPIKey != "l-fallback-key" || gotLSFallback.BinanceAPISecret != "l-fallback-sec" {
		t.Fatalf("BINANCE live spot fallback: got %#v err=%v", gotLSFallback, err)
	}
	gotLP, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketPerp)
	if err != nil || gotLP.BinanceAPIKey != "lp-key" || gotLP.BinanceAPISecret != "lp-sec" {
		t.Fatalf("BINANCE live perp: got %#v err=%v", gotLP, err)
	}

	gotAccSpot, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot"}, spec.MarketSpot)
	if err != nil || gotAccSpot.BinanceAPIKey != "acc-spot-key" || gotAccSpot.BinanceAPISecret != "acc-spot-sec" {
		t.Fatalf("BINANCE named account 'spot' must use ACC_SPOT: got %#v err=%v", gotAccSpot, err)
	}
	gotAccSub, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDBinance, AccountID: "sub_1"}, spec.MarketPerp)
	if err != nil || gotAccSub.BinanceAPIKey != "acc-sub1-key" || gotAccSub.BinanceAPISecret != "acc-sub1-sec" {
		t.Fatalf("BINANCE named account 'sub_1': got %#v err=%v", gotAccSub, err)
	}

	if _, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "perp"}, spec.MarketPerp); err == nil {
		t.Fatal("expected BINANCE named account 'perp' not to collide with BINANCE_PAPER_PERP_*")
	}
	if _, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketEquity); err == nil {
		t.Fatal("expected BINANCE MarketEquity to fail")
	}
	if _, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, ""); err == nil {
		t.Fatal("expected BINANCE empty marketType to fail")
	}

	partialPrimary := LoadFrom(nil, func(k string) string {
		return map[string]string{
			"BINANCE_PAPER_SPOT_API_KEY": "only-spot-key",
			"BINANCE_PAPER_API_KEY":      "generic-key",
			"BINANCE_PAPER_API_SECRET":   "generic-sec",
		}[k]
	})
	if _, err := partialPrimary.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketSpot); !errors.Is(err, ErrIncompleteCredentialSet) {
		t.Fatalf("expected partial primary BINANCE_PAPER_SPOT to fail with ErrIncompleteCredentialSet instead of falling back, got %v", err)
	}
}

func TestResolveVenueCredsHyperliquid(t *testing.T) {
	env := map[string]string{
		"HYPERLIQUID_PAPER_AGENT_PRIVATE_KEY":         "0xpaperagent",
		"HYPERLIQUID_PAPER_ACCOUNT_ADDRESS":           "0xpaperacct",
		"HYPERLIQUID_LIVE_AGENT_PRIVATE_KEY":          "0xliveagent",
		"HYPERLIQUID_LIVE_ACCOUNT_ADDRESS":            "0xliveacct",
		"HYPERLIQUID_LIVE_VAULT_ADDRESS":              "0xlivevault",
		"HYPERLIQUID_PAPER_VAULT_1_AGENT_PRIVATE_KEY": "0xnamedagent",
		"HYPERLIQUID_PAPER_VAULT_1_ACCOUNT_ADDRESS":   "0xnamedacct",
		"HYPERLIQUID_PAPER_VAULT_1_VAULT_ADDRESS":     "0xnamedvault",
	}
	store := LoadFrom(nil, func(k string) string { return env[k] })

	gotPaper, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "default"}, spec.MarketPerp)
	if err != nil {
		t.Fatalf("HYPERLIQUID paper default: %v", err)
	}
	if gotPaper.HLAgentPrivateKey != "0xpaperagent" || gotPaper.HLAccountAddress != "0xpaperacct" || gotPaper.HLVaultAddress != "" {
		t.Fatalf("unexpected HL paper default creds: %#v", gotPaper)
	}

	gotLive, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDHyperliquid, AccountID: "default"}, spec.MarketSpot)
	if err != nil {
		t.Fatalf("HYPERLIQUID live default: %v", err)
	}
	if gotLive.HLAgentPrivateKey != "0xliveagent" || gotLive.HLAccountAddress != "0xliveacct" || gotLive.HLVaultAddress != "0xlivevault" {
		t.Fatalf("unexpected HL live default creds: %#v", gotLive)
	}

	gotNamed, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "vault_1"}, "")
	if err != nil {
		t.Fatalf("HYPERLIQUID named account: %v", err)
	}
	if gotNamed.HLAgentPrivateKey != "0xnamedagent" || gotNamed.HLAccountAddress != "0xnamedacct" || gotNamed.HLVaultAddress != "0xnamedvault" {
		t.Fatalf("unexpected HL named creds: %#v", gotNamed)
	}

	if _, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDHyperliquid, AccountID: "vault_1"}, spec.MarketPerp); err == nil {
		t.Fatal("expected HL live vault_1 not to fall back to paper or default")
	}
	if _, err := store.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "default"}, spec.MarketEquity); err == nil {
		t.Fatal("expected HL MarketEquity to fail")
	}
}

func TestResolveVenueCredsSecurityAndValidation(t *testing.T) {
	dir := t.TempDir()
	validFile := filepath.Join(dir, "valid.env")
	body := strings.Join([]string{
		"KIS_PAPER_APP_KEY=file-kis-key",
		"KIS_PAPER_APP_SECRET=file-kis-secret",
		"KIS_PAPER_ACCOUNT_NO=file-kis-acct",
		"BINANCE_LIVE_PERP_API_KEY=file-bin-key",
		"BINANCE_LIVE_PERP_API_SECRET=file-bin-sec",
	}, "\n") + "\n"
	if err := os.WriteFile(validFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(validFile, 0o600); err != nil {
		t.Fatal(err)
	}

	validStore := LoadFrom([]string{validFile}, nil)
	gotKIS, err := validStore.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketEquity)
	if err != nil || gotKIS.KISAppKey != "file-kis-key" {
		t.Fatalf("0600 file KRX resolve: got %#v err=%v", gotKIS, err)
	}
	gotBin, err := validStore.ResolveVenueCreds(spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketPerp)
	if err != nil || gotBin.BinanceAPIKey != "file-bin-key" {
		t.Fatalf("0600 file BINANCE resolve: got %#v err=%v", gotBin, err)
	}

	wideFile := filepath.Join(dir, "wide.env")
	if err := os.WriteFile(wideFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wideFile, 0o644); err != nil {
		t.Fatal(err)
	}
	wideStore := LoadFrom([]string{wideFile}, nil)
	if _, err := wideStore.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketEquity); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions for 0644 file, got %v", err)
	}

	symFile := filepath.Join(dir, "sym.env")
	if err := os.Symlink(validFile, symFile); err != nil {
		t.Fatal(err)
	}
	symStore := LoadFrom([]string{symFile}, nil)
	if _, err := symStore.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketEquity); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("expected ErrInsecurePermissions for symlinked file, got %v", err)
	}

	var nilStore *Store
	if _, err := nilStore.ResolveVenueCreds(spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketEquity); err == nil {
		t.Fatal("expected nil Store ResolveVenueCreds to fail closed")
	}

	for _, bad := range []struct {
		realm spec.Realm
		mt    spec.MarketType
	}{
		{spec.Realm{}, spec.MarketEquity},
		{spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "default"}, spec.MarketEquity},
		{spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDUS, AccountID: "default"}, spec.MarketEquity},
		{spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "BadUpper"}, spec.MarketEquity},
		{spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "_bad"}, spec.MarketEquity},
	} {
		if _, err := validStore.ResolveVenueCreds(bad.realm, bad.mt); err == nil {
			t.Fatalf("expected invalid realm %+v to fail closed", bad.realm)
		}
	}

	if _, err := normalizeRealmAccount(""); err == nil {
		t.Fatal("expected normalizeRealmAccount empty to error")
	}
	if _, err := normalizeRealmAccount("bad-dash"); err == nil {
		t.Fatal("expected normalizeRealmAccount invalid char to error")
	}
}
