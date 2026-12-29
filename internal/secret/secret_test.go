package secret

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSealedValuesOpenOnlyWithTheirKeyAndName(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no file: %v", err)
	}
	box, err := Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Create(dir); !errors.Is(err, os.ErrExist) {
		t.Errorf("a key file was replaced: %v", err)
	}
	sealed := box.Seal("one", []byte("sample-secret"))
	if bytes.Contains(sealed, []byte("sample")) || bytes.Equal(sealed, box.Seal("one", []byte("sample-secret"))) {
		t.Error("the sealed value shows something")
	}
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := again.Open("one", sealed); err != nil || string(plain) != "sample-secret" {
		t.Errorf("opened %q, %v", plain, err)
	}
	other, err := Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(sealed)
	changed[len(changed)-1] ^= 1
	version := bytes.Clone(sealed)
	version[0] = 9
	for what, try := range map[string]func() ([]byte, error){
		"another name":    func() ([]byte, error) { return box.Open("two", sealed) },
		"another key":     func() ([]byte, error) { return other.Open("one", sealed) },
		"a changed value": func() ([]byte, error) { return box.Open("one", changed) },
		"a cut value":     func() ([]byte, error) { return box.Open("one", sealed[:20]) },
		"nothing":         func() ([]byte, error) { return box.Open("one", nil) },
		"another version": func() ([]byte, error) { return box.Open("one", version) },
	} {
		if plain, err := try(); !errors.Is(err, ErrWrongKey) || plain != nil {
			t.Errorf("%s: %q, %v", what, plain, err)
		}
	}
	newer, err := Rotate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := newer.Open("one", sealed); err != nil || string(plain) != "sample-secret" || !newer.Stale(sealed) {
		t.Errorf("after a new key: %q, %v", plain, err)
	}
}

func TestKeyFileIsForTheUserAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits")
	}
	dir := t.TempDir()
	if _, err := Create(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, KeyFile)
	mode := func() os.FileMode {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if mode() != 0o600 {
		t.Errorf("made with mode %o", mode())
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err != nil || mode() != 0o600 {
		t.Errorf("a file open to others: %v, mode %o", err, mode())
	}
}

func TestDamagedKeyFile(t *testing.T) {
	for _, text := range []string{"", "1", "1 short", "0 " + strings.Repeat("A", 43) + "=", "x y z", "1 " + strings.Repeat("A", 43) + "=\n1 " + strings.Repeat("A", 43) + "="} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, KeyFile), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); !errors.Is(err, ErrBadKey) || err != nil && text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestPasswords(t *testing.T) {
	hash := HashPassword("sample-secret")
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") || strings.Contains(hash, "sample") || hash == HashPassword("sample-secret") {
		t.Errorf("hash %s", hash)
	}
	for password, want := range map[string]bool{"sample-secret": true, "sample-secreT": false, "": false} {
		if ok, err := CheckPassword(hash, password); err != nil || ok != want {
			t.Errorf("%q: %v, %v", password, ok, err)
		}
	}
	for _, bad := range []string{"", "plain", strings.Replace(hash, "m=19456", "m=4294967295", 1), strings.Replace(hash, "t=2", "t=9999", 1)} {
		if ok, err := CheckPassword(bad, "sample-secret"); ok || !errors.Is(err, ErrBadHash) {
			t.Errorf("%q: %v, %v", bad, ok, err)
		}
	}
}

func TestSetupTokenWorksOnce(t *testing.T) {
	s := NewSetup()
	if s.Use("") || s.Use("wrong") || !s.Check(s.Token()) || !s.Use(s.Token()) || s.Use(s.Token()) || s.Check(s.Token()) {
		t.Error("the token is not used up by its first use")
	}
	if len(NewToken()) < 43 || NewToken() == NewToken() {
		t.Error("tokens are short or repeat")
	}
}
