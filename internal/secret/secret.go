// Package secret holds what keeps secrets safe: encryption of stored
// credentials with a key file in the data folder, password hashing and random
// tokens.
package secret

import (
	"bufio"
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
)

// KeyFile is the name of the key file inside the data folder. It is not part of
// a database backup.
const KeyFile = "secret.key"

var (
	// ErrNoKey says that the data folder has no key file.
	ErrNoKey = errors.New("the key file " + KeyFile + " is missing from the data folder")
	// ErrBadKey says that the key file cannot be read as one.
	ErrBadKey = errors.New("the key file " + KeyFile + " is damaged")
	// ErrWrongKey says that a stored secret cannot be opened with the key file.
	ErrWrongKey = errors.New("the key file " + KeyFile + " does not fit this secret: it is another installation's key, or the stored value was changed")
)

// Box encrypts and decrypts stored secrets. It is safe for concurrent use.
//
// A sealed value is one byte of key version, a 24-byte nonce and the
// XChaCha20-Poly1305 output. The name of the secret is authenticated with it,
// so a value copied to another name does not open.
type Box struct {
	keys    map[byte]cipher.AEAD
	current byte
}

// Exists reports whether the data folder has a key file.
func Exists(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, KeyFile))
	return err == nil
}

// Load reads the key file of the data folder.
func Load(dataDir string) (*Box, error) {
	path := filepath.Join(dataDir, KeyFile)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	// Windows has no permission bits of this kind.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("the key file %s can be read by other users and its mode cannot be changed: %w", KeyFile, err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	keys, err := parseKeys(raw)
	if err != nil {
		return nil, err
	}
	b := &Box{keys: map[byte]cipher.AEAD{}}
	for version, key := range keys {
		aead, err := chacha20poly1305.NewX(key)
		if err != nil {
			return nil, ErrBadKey
		}
		b.keys[version] = aead
		b.current = max(b.current, version)
	}
	return b, nil
}

// Create writes a new key file and loads it. It never replaces one. Use it only
// when the database holds no secrets yet: a new key cannot open old values.
func Create(dataDir string) (*Box, error) {
	path := filepath.Join(dataDir, KeyFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	_, err = f.WriteString(keyLine(1, newKey()))
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("key file: %w", err)
	}
	return Load(dataDir)
}

// Rotate adds a new key to the key file. Old keys stay, so old values still
// open; seal them again where Stale says so.
func Rotate(dataDir string) (*Box, error) {
	b, err := Load(dataDir)
	if err != nil {
		return nil, err
	}
	if b.current == 255 {
		return nil, errors.New("the key file has no key version left")
	}
	path := filepath.Join(dataDir, KeyFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		raw = append(raw, '\n')
	}
	raw = append(raw, keyLine(b.current+1, newKey())...)
	// Written beside and renamed, so a crash cannot lose the old keys.
	tmp, err := os.CreateTemp(dataDir, KeyFile+".*")
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return nil, fmt.Errorf("key file: %w", err)
	}
	return Load(dataDir)
}

// Seal encrypts a secret under its name.
func (b *Box) Seal(name string, plain []byte) []byte {
	aead := b.keys[b.current]
	out := make([]byte, 1+aead.NonceSize(), 1+aead.NonceSize()+len(plain)+aead.Overhead())
	out[0] = b.current
	_, _ = rand.Read(out[1:]) // never fails
	return aead.Seal(out, out[1:], plain, bound(b.current, name))
}

// Open decrypts a value that Seal made under the same name.
func (b *Box) Open(name string, sealed []byte) ([]byte, error) {
	if len(sealed) < 1 {
		return nil, ErrWrongKey
	}
	aead, ok := b.keys[sealed[0]]
	if !ok {
		return nil, fmt.Errorf("%w (it has no key version %d)", ErrWrongKey, sealed[0])
	}
	if len(sealed) < 1+aead.NonceSize()+aead.Overhead() {
		return nil, ErrWrongKey
	}
	nonce, data := sealed[1:1+aead.NonceSize()], sealed[1+aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, data, bound(sealed[0], name))
	if err != nil {
		return nil, ErrWrongKey
	}
	return plain, nil
}

// Stale reports whether a sealed value uses an older key than the newest.
func (b *Box) Stale(sealed []byte) bool { return len(sealed) > 0 && sealed[0] != b.current }

func bound(version byte, name string) []byte { return append([]byte{version}, name...) }

func newKey() []byte {
	key := make([]byte, chacha20poly1305.KeySize)
	_, _ = rand.Read(key) // never fails
	return key
}

// The key file has one line per key: the version and the key in base64.
func keyLine(version byte, key []byte) string {
	return strconv.Itoa(int(version)) + " " + base64.StdEncoding.EncodeToString(key) + "\n"
}

func parseKeys(raw []byte) (map[byte][]byte, error) {
	keys := map[byte][]byte{}
	lines := bufio.NewScanner(bytes.NewReader(raw))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 2 {
			return nil, ErrBadKey
		}
		version, err := strconv.ParseUint(fields[0], 10, 8)
		if err != nil || version == 0 {
			return nil, ErrBadKey
		}
		key, err := base64.StdEncoding.DecodeString(fields[1])
		if err != nil || len(key) != chacha20poly1305.KeySize || keys[byte(version)] != nil {
			return nil, ErrBadKey
		}
		keys[byte(version)] = slices.Clone(key)
	}
	if lines.Err() != nil || len(keys) == 0 {
		return nil, ErrBadKey
	}
	return keys, nil
}
