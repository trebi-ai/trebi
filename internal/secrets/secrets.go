// Package secrets owns ~/.trebi/secrets (0600 write-only values).
package secrets

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/trebi-ai/trebi/internal/home"
)

// Secret redacts in logs.
type Secret string

// LogValue implements slog.LogValuer — never prints the value.
func (s Secret) LogValue() slog.Value {
	return slog.StringValue("[secret]")
}

// A secret name is one file name: no separator, and no leading dot. The "@"
// is for the secrets of a workspace connector instance (name@ws_NAME).
var nameRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,127}$`)

// ErrBadName is a secret name that cannot be a plain file name.
var ErrBadName = errors.New("secret name must match " + nameRE.String())

// ErrReserved is a user write to a name that Trebi owns.
var ErrReserved = errors.New("secret name is reserved for Trebi")

// ReservedPrefix starts the names that Trebi owns: the OAuth logins of
// connections. List hides them, and a user cannot write them.
const ReservedPrefix = "oauth."

// BackupKeyName is the file of the recovery key of the backups. Get, Set and
// Delete refuse it, so no run, connector or tool can name it. Only the
// BackupKey methods reach it.
const BackupKeyName = "backup.key"

// CheckName refuses a name that could reach outside the secrets directory.
func CheckName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrBadName, name)
	}
	return nil
}

// Reserved reports whether Trebi owns a secret name.
func Reserved(name string) bool {
	return strings.HasPrefix(name, ReservedPrefix) || isBackupKey(name)
}

// CheckUserName refuses a name that CheckName refuses, or a reserved one.
func CheckUserName(name string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	if Reserved(name) {
		return fmt.Errorf("%w: %q", ErrReserved, name)
	}
	return nil
}

// OwnerKind names the part of Trebi that writes a secret.
type OwnerKind string

// Owner kinds.
const (
	OwnerHarness   OwnerKind = "harness"
	OwnerCloud     OwnerKind = "cloud"
	OwnerMobile    OwnerKind = "mobile"
	OwnerMachine   OwnerKind = "machine"
	OwnerAssistant OwnerKind = "assistant"
	OwnerSharing   OwnerKind = "sharing"
)

// Owner is the part of Trebi that writes a secret. Link is a UI path.
type Owner struct {
	Kind  OwnerKind `json:"kind"`
	Label string    `json:"label"`
	Link  string    `json:"link"`
}

// OwnerOf reports the part of Trebi that writes name. The names come from
// the harness env, cloudlink, mobile, machines, the assistant key, and the
// saved passwords of shares.
// harnessLabel gives the display name of a harness id.
func OwnerOf(name string, harnessLabel func(id string) string) (Owner, bool) {
	switch {
	case strings.HasPrefix(name, "harness."):
		rest := strings.TrimPrefix(name, "harness.")
		i := strings.LastIndex(rest, ".")
		if i <= 0 {
			return Owner{}, false
		}
		id := rest[:i]
		return Owner{Kind: OwnerHarness, Label: harnessLabel(id), Link: "/settings/harnesses?configure=" + url.QueryEscape(id)}, true
	case name == "cloud_device_key":
		return Owner{Kind: OwnerCloud, Label: "Trebi account", Link: "/settings/account"}, true
	case strings.HasPrefix(name, "mobile_"):
		return Owner{Kind: OwnerMobile, Label: "Phones and tablets", Link: "/settings/phones"}, true
	case strings.HasPrefix(name, "machine_link_"):
		return Owner{Kind: OwnerMachine, Label: "Machines", Link: "/settings/machines"}, true
	case name == "assistant.api_key":
		return Owner{Kind: OwnerAssistant, Label: "Assistant", Link: "/settings/assistant"}, true
	case strings.HasPrefix(name, "share_password_"):
		return Owner{Kind: OwnerSharing, Label: "Saved passwords", Link: "/settings/sharing"}, true
	}
	return Owner{}, false
}

// Dir is one secrets directory. The package functions use the home one.
type Dir string

// HomeDir is the secrets directory of this home.
func HomeDir() Dir { return Dir(home.SecretsDir()) }

// Set writes a secret file 0600.
func (d Dir) Set(name, value string) error {
	if err := d.check(name); err != nil {
		return err
	}
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(string(d), name), []byte(value), 0o600)
}

// Get reads a secret value.
func (d Dir) Get(name string) (Secret, error) {
	if err := d.check(name); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(string(d), name))
	if err != nil {
		return "", fmt.Errorf("secret %s: %w", name, err)
	}
	return Secret(b), nil
}

// Has reports whether the secret exists.
func (d Dir) Has(name string) bool {
	if d.check(name) != nil {
		return false
	}
	_, err := os.Stat(filepath.Join(string(d), name))
	return err == nil
}

// Delete removes a secret.
func (d Dir) Delete(name string) error {
	if err := d.check(name); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(string(d), name)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// BackupKey reads the text of the recovery key.
func (d Dir) BackupKey() (Secret, error) {
	b, err := os.ReadFile(filepath.Join(string(d), BackupKeyName))
	if err != nil {
		return "", fmt.Errorf("recovery key: %w", err)
	}
	return Secret(b), nil
}

// SetBackupKey writes the recovery key 0600.
func (d Dir) SetBackupKey(v string) error {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	return home.WriteAtomic(filepath.Join(string(d), BackupKeyName), []byte(v), 0o600)
}

// BackupKeyForms gives the recovery key as a text can show it, with and
// without its dashes. It is empty when this machine has no key.
func (d Dir) BackupKeyForms() map[string]Secret {
	k, err := d.BackupKey()
	if err != nil {
		return nil
	}
	return map[string]Secret{BackupKeyName: k, BackupKeyName + ".short": Secret(strings.ReplaceAll(string(k), "-", ""))}
}

// HasBackupKey reports whether this machine has the recovery key.
func (d Dir) HasBackupKey() bool {
	_, err := os.Stat(filepath.Join(string(d), BackupKeyName))
	return err == nil
}

// List returns the names in the directory. It hides the reserved names.
func (d Dir) List() ([]string, error) {
	entries, err := os.ReadDir(string(d))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !Reserved(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// check refuses a name that is not a file name, and the recovery key.
func (d Dir) check(name string) error {
	if isBackupKey(name) {
		return fmt.Errorf("%w: %q", ErrReserved, name)
	}
	return CheckName(name)
}

// Set writes a secret file 0600.
func Set(name, value string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	if err := home.EnsureDirs(); err != nil {
		return err
	}
	return HomeDir().Set(name, value)
}

// Delete removes a secret.
func Delete(name string) error { return HomeDir().Delete(name) }

// List names only. It hides the reserved names.
func List() ([]string, error) { return HomeDir().List() }

// Get reads a secret value (for internal resolution only).
func Get(name string) (Secret, error) { return HomeDir().Get(name) }

// isBackupKey ignores case, because the disk of a Mac does.
func isBackupKey(name string) bool { return strings.EqualFold(name, BackupKeyName) }
