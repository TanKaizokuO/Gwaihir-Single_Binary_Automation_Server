package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Credential is a stored secret without its value.
type Credential struct {
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
	UsedBy    []Ref
}

var credentialTag = regexp.MustCompile(`\{%-?\s*credential\s+(.*?)\s*-?%\}`)

// CredentialNames returns the credentials that the options of an agent type
// name, each once.
func CredentialNames(kind, options string) []string {
	if !strings.Contains(options, "credential") {
		return nil
	}
	var out []string
	if strings.TrimPrefix(kind, "Agents::") == "LlmAgent" {
		// This type has an option for the name itself.
		var o struct {
			Credential any `json:"credential"`
		}
		_ = json.Unmarshal([]byte(options), &o)
		if name, _ := o.Credential.(string); strings.TrimSpace(name) != "" && !strings.Contains(name, "{") {
			out = append(out, strings.TrimSpace(name))
		}
	}
	dec := json.NewDecoder(strings.NewReader(options))
	dec.UseNumber()
	for {
		t, err := dec.Token()
		if err != nil {
			return out
		}
		text, ok := t.(string)
		if !ok {
			continue
		}
		for _, m := range credentialTag.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
}

func scanText(r row) (string, error) {
	var t string
	err := r.Scan(&t)
	return t, err
}

// credentialUse returns the agents that name each credential.
func (s *Store) credentialUse(ctx context.Context) (map[string][]Ref, error) {
	type use struct {
		Ref
		options string
	}
	list, err := query(ctx, s.read, func(r row) (u use, err error) {
		err = r.Scan(&u.ID, &u.Name, &u.Type, &u.options)
		return u, err
	}, `SELECT id, name, type, options FROM agents WHERE placeholder = 0 AND instr(options, 'credential') > 0 ORDER BY name COLLATE NOCASE, id`)
	out := map[string][]Ref{}
	for _, u := range list {
		for _, name := range CredentialNames(u.Type, u.options) {
			out[name] = append(out[name], u.Ref)
		}
	}
	return out, err
}

// Credentials lists the credentials by name with the agents that use them.
func (s *Store) Credentials(ctx context.Context) ([]Credential, error) {
	list, err := query(ctx, s.read, func(r row) (c Credential, err error) {
		var created, updated sql.NullInt64
		err = r.Scan(&c.Name, &created, &updated)
		c.CreatedAt, c.UpdatedAt = when(created), when(updated)
		return c, err
	}, `SELECT name, created_at, updated_at FROM credentials ORDER BY name`)
	if err != nil {
		return nil, err
	}
	use, err := s.credentialUse(ctx)
	for i := range list {
		list[i].UsedBy = use[list[i].Name]
	}
	return list, err
}

// Credential returns the encrypted value of a credential.
func (s *Store) Credential(ctx context.Context, name string) ([]byte, error) {
	return one(ctx, s.read, func(r row) (v []byte, err error) {
		err = r.Scan(&v)
		return v, err
	}, `SELECT value FROM credentials WHERE name = ?`, name)
}

// SetCredential adds or replaces a credential. The value is already encrypted.
func (s *Store) SetCredential(ctx context.Context, name string, value []byte) error {
	if name = strings.TrimSpace(name); name == "" {
		return errors.New("the credential needs a name")
	}
	if value == nil {
		value = []byte{}
	}
	_, err := s.write.ExecContext(ctx, `INSERT INTO credentials (name, value, created_at, updated_at) VALUES (?1, ?2, ?3, ?3)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, name, value, time.Now().UnixNano())
	return err
}

// DeleteCredential removes a credential.
func (s *Store) DeleteCredential(ctx context.Context, name string) error {
	return must(s.write.ExecContext(ctx, `DELETE FROM credentials WHERE name = ?`, name))
}

// MissingCredentials returns the names that agents use but that are not
// stored, each with those agents.
func (s *Store) MissingCredentials(ctx context.Context) (map[string][]Ref, error) {
	use, err := s.credentialUse(ctx)
	if err != nil {
		return nil, err
	}
	have, err := query(ctx, s.read, scanText, `SELECT name FROM credentials`)
	for _, n := range have {
		delete(use, n)
	}
	return use, err
}
