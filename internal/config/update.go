package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/yintamaa/gh-assistant/internal/state"
)

// ErrChanged means the config file changed since the version the caller
// read; reload it and apply the edit again.
var ErrChanged = errors.New("the config file changed since it was read")

// AnyVersion skips the version check in Update.
const AnyVersion = "*"

// Version identifies the content of a config file ("" for a missing one).
func Version(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// ReadVersion returns the config file's content and its version.
func ReadVersion(path string) ([]byte, string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return data, Version(data), nil
}

// updateMu serialises updates within this process; across processes the
// version check catches concurrent edits.
var updateMu sync.Mutex

// Update applies fn to the config file at path (creating it if missing) and
// writes the result atomically, but only if the file is still at version
// (unless version is AnyVersion) and the result validates. Settings fn does
// not touch are preserved. It returns the new version.
func Update(path, version string, fn func(*Config) error) (string, error) {
	updateMu.Lock()
	defer updateMu.Unlock()
	data, current, out, _, err := apply(path, version, fn)
	if err != nil {
		return "", err
	}
	if bytes.Equal(out, data) {
		return current, nil
	}
	if err := state.AtomicWrite(path, out, 0o600); err != nil {
		return "", err
	}
	return Version(out), nil
}

// Preview returns what Update would produce (validated, with its warnings)
// without writing anything.
func Preview(path, version string, fn func(*Config) error) (*Loaded, error) {
	_, _, _, l, err := apply(path, version, fn)
	if l != nil {
		l.Path, l.Exists = path, true
	}
	return l, err
}

func apply(path, version string, fn func(*Config) error) (data []byte, current string, out []byte, l *Loaded, err error) {
	data, current, err = ReadVersion(path)
	if err != nil {
		return
	}
	if version != AnyVersion && version != current {
		err = ErrChanged
		return
	}
	cfg, err := decode(data)
	if err != nil {
		return
	}
	if err = fn(&cfg); err != nil {
		return
	}
	if cfg.Repos == nil {
		cfg.Repos = []string{}
	}
	out, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return
	}
	out = append(out, '\n')
	l, err = Parse(out)
	return
}

// ProfileEdit changes the fields of a bound profile that are safe to edit
// outside the config file: scan hints, verify commands and the claim
// template. Nil fields are left as they are.
type ProfileEdit struct {
	ScanPaths     *[]string `json:"scanPaths,omitempty"`
	ScanKeywords  *[]string `json:"scanKeywords,omitempty"`
	Verify        *[]string `json:"verify,omitempty"`
	ClaimTemplate *string   `json:"claimTemplate,omitempty"`
}

// EditProfile applies edit to profile id in cfg. Only the edited keys of
// the stored profile change, so defaults it does not override stay
// defaults.
func EditProfile(cfg *Config, id string, edit ProfileEdit) error {
	raw, ok := cfg.Profiles[id]
	if !ok {
		return fmt.Errorf("no profile %q", id)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("profile %s: %w", id, err)
	}
	set := func(obj map[string]json.RawMessage, key string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		obj[key] = b
		return nil
	}
	sub := func(key string) (map[string]json.RawMessage, error) {
		obj := map[string]json.RawMessage{}
		if b, ok := fields[key]; ok && string(b) != "null" {
			if err := json.Unmarshal(b, &obj); err != nil {
				return nil, fmt.Errorf("profile %s: %s: %w", id, key, err)
			}
		}
		return obj, nil
	}
	clean := func(list []string) []string {
		out := []string{}
		for _, s := range list {
			if s = trimLine(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if edit.ScanPaths != nil || edit.ScanKeywords != nil {
		scan, err := sub("scan")
		if err != nil {
			return err
		}
		if edit.ScanPaths != nil {
			if err := set(scan, "paths", clean(*edit.ScanPaths)); err != nil {
				return err
			}
		}
		if edit.ScanKeywords != nil {
			if err := set(scan, "keywords", clean(*edit.ScanKeywords)); err != nil {
				return err
			}
		}
		if err := set(fields, "scan", scan); err != nil {
			return err
		}
	}
	if edit.Verify != nil {
		if err := set(fields, "verify", clean(*edit.Verify)); err != nil {
			return err
		}
	}
	if edit.ClaimTemplate != nil {
		claim, err := sub("claim")
		if err != nil {
			return err
		}
		if err := set(claim, "template", *edit.ClaimTemplate); err != nil {
			return err
		}
		if err := set(fields, "claim", claim); err != nil {
			return err
		}
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	cfg.Profiles[id] = b
	return nil
}

// trimLine trims spaces and drops anything after a line break, so one list
// entry can never become two commands.
func trimLine(s string) string {
	for i, r := range s {
		if r == '\n' || r == '\r' {
			s = s[:i]
			break
		}
	}
	return string(bytes.TrimSpace([]byte(s)))
}
