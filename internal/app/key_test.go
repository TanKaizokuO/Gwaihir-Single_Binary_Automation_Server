package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
)

// otherKey is the key file of another installation, and its box.
func otherKey(t *testing.T) ([]byte, *secret.Box) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, secret.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	return raw, box
}

func putKey(t *testing.T, dir string, raw []byte) {
	t.Helper()
	path := filepath.Join(dir, secret.KeyFile)
	if raw == nil {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, dir string, says ...string) {
	t.Helper()
	a, err := Open(context.Background(), dir, Options{})
	if err == nil {
		_ = a.Close()
		t.Fatal("the folder was opened with a key that is not its own")
	}
	if !errors.Is(err, secret.ErrWrongKey) {
		t.Errorf("error = %v", err)
	}
	for _, s := range append(says, secret.KeyFile) {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("the message does not say %q: %v", s, err)
		}
	}
}

// keyed makes a folder with a credential and a mail password, and returns it
// with its key file.
func keyed(t *testing.T) (string, []byte) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	a := openApp(t, dir)
	if err := a.SetCredential(ctx, "one", "sample-secret"); err != nil {
		t.Fatal(err)
	}
	sealed, err := a.sealText(keyMailPassword, "sample-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetSettings(ctx, map[string]string{keyMailPassword: sealed}); err != nil {
		t.Fatal(err)
	}
	own, err := os.ReadFile(filepath.Join(dir, secret.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	return dir, own
}

// forget makes the database one from before the check value of the key.
func forget(t *testing.T, dir string) {
	t.Helper()
	a := openApp(t, dir)
	if err := a.store.SetSettings(context.Background(), map[string]string{"key_check": ""}); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
}

func TestDatabaseWithoutCheckValueGetsOne(t *testing.T) {
	ctx := context.Background()
	dir, own := keyed(t)
	foreign, _ := otherKey(t)
	forget(t, dir)
	// Another key opens nothing here, so it must not become the folder's key.
	putKey(t, dir, foreign)
	refused(t, dir, "one", "mail password")

	putKey(t, dir, own)
	a := openApp(t, dir)
	if v, err := a.store.Setting(ctx, "key_check"); err != nil || v == "" {
		t.Fatalf("no check value: %q, %v", v, err)
	}
	// With it, the key is known even when nothing is sealed any more.
	if err := a.DeleteCredential(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetSettings(ctx, map[string]string{keyMailPassword: ""}); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	putKey(t, dir, foreign)
	refused(t, dir)
}

func TestKeyThatOpensOnlyPartIsRefused(t *testing.T) {
	ctx := context.Background()
	dir, own := keyed(t)
	_, box := otherKey(t)
	a := openApp(t, dir)
	if err := a.store.SetCredential(ctx, "two", box.Seal("credential:two", []byte("sample-secret"))); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	forget(t, dir)
	refused(t, dir, "two")

	// The way the message gives: without the key, delete what it names.
	putKey(t, dir, nil)
	a = openApp(t, dir)
	if err := a.DeleteCredential(ctx, "two"); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	putKey(t, dir, own)
	if text, _, err := openApp(t, dir).credential(ctx, "one"); err != nil || text != "sample-secret" {
		t.Errorf("after that: %q, %v", text, err)
	}
}

func TestLostKeyCanBeReplaced(t *testing.T) {
	ctx := context.Background()
	dir, _ := keyed(t)
	putKey(t, dir, nil)
	a := openApp(t, dir)
	if err := a.DeleteCredential(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetSettings(ctx, map[string]string{keyMailPassword: ""}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetCredential(ctx, "one", "sample-secret-new"); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	if text, _, err := openApp(t, dir).credential(ctx, "one"); err != nil || text != "sample-secret-new" {
		t.Errorf("after a restart: %q, %v", text, err)
	}
}

func TestForeignKeyPutInWhileRunningIsNotUsed(t *testing.T) {
	ctx := context.Background()
	dir, _ := keyed(t)
	a := openApp(t, dir)
	if err := a.DeleteCredential(ctx, "one"); err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetSettings(ctx, map[string]string{keyMailPassword: ""}); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	putKey(t, dir, nil)
	a = openApp(t, dir) // nothing has loaded a key yet
	foreign, _ := otherKey(t)
	putKey(t, dir, foreign)
	if err := a.SetCredential(ctx, "two", "sample-secret"); err == nil {
		t.Error("a credential was sealed with a key from elsewhere")
	}
}
