// Package home owns ~/.trebi paths and TREBI_HOME override for tests.
package home

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

//nolint:gochecknoglobals // process-wide home override; the exported function API needs shared state
var (
	mu   sync.RWMutex
	base string // empty → derive from env / user home
)

// Base returns the trebi home directory (default ~/.trebi).
func Base() string {
	mu.RLock()
	if base != "" {
		b := base
		mu.RUnlock()
		return b
	}
	mu.RUnlock()
	if env := os.Getenv("TREBI_HOME"); env != "" {
		return env
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".trebi"
	}
	return filepath.Join(h, ".trebi")
}

// SetBase overrides Base for tests. Pass "" to clear.
func SetBase(dir string) {
	mu.Lock()
	base = dir
	mu.Unlock()
}

// Paths under home.
func DBPath() string         { return filepath.Join(Base(), "trebi.db") }
func ConfigPath() string     { return filepath.Join(Base(), "config.yaml") }
func APIJSONPath() string    { return filepath.Join(Base(), "api.json") }
func DaemonLockPath() string { return filepath.Join(Base(), "daemon.lock") }

// AppOnlyPath is the marker of the choice "Only the app". The window shell reads it.
func AppOnlyPath() string { return filepath.Join(Base(), "app-only") }

// UpdateStatePath holds the state of the app update. The window shell reads
// it. The lock of the update is the same path plus ".lock".
func UpdateStatePath() string { return filepath.Join(Base(), "update.json") }

// RelayLoopbackPath holds the phone tokens of the relaytest loopback.
func RelayLoopbackPath() string { return filepath.Join(Base(), "relay-loopback.json") }

func ContextPath() string { return filepath.Join(Base(), "context") }
func LinkedWorkspacesPath() string {
	return filepath.Join(Base(), "linked-workspaces.yaml")
}
func SecretsDir() string { return filepath.Join(Base(), "secrets") }

// SecretsPendingDir holds the secret values that wait for the user (mode 0700).
func SecretsPendingDir() string { return filepath.Join(SecretsDir(), ".pending") }
func SkillsDir() string         { return filepath.Join(Base(), "skills") }

// TemplatesDir holds the global agent templates, one folder for each.
func TemplatesDir() string { return filepath.Join(Base(), "templates") }

// CloudLinkPendingPath holds the open link request (cloudlink, link by email).
func CloudLinkPendingPath() string { return filepath.Join(Base(), "cloud", "pending.json") }

// HarnessDir is the home of one harness. The visor owns it.
func HarnessDir(name string) string {
	return filepath.Join(VisorDir(), "harness", name)
}

// MoveHarnessDirs moves each harness home of an older build from
// OldHarnessDir to HarnessDir once and returns the names that moved. A home
// that is there already stays, and the old one stays next to it.
func MoveHarnessDirs() ([]string, error) {
	old := filepath.Join(Base(), "harness")
	entries, err := os.ReadDir(old)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var moved []string
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dst := HarnessDir(e.Name())
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return moved, err
		}
		if err := os.Rename(OldHarnessDir(e.Name()), dst); err != nil {
			errs = append(errs, err)
			continue
		}
		moved = append(moved, e.Name())
	}
	_ = os.Remove(old) // only an empty folder goes
	return moved, errors.Join(errs...)
}

// OldHarnessDir is the harness home of a build before agent-visor.
func OldHarnessDir(name string) string { return filepath.Join(Base(), "harness", name) }

func BinDir() string { return filepath.Join(Base(), "bin") }

// ConnectorCommandsDir holds one link for each command of an installed
// connector. A user adds it to the PATH of the shell once.
func ConnectorCommandsDir() string { return filepath.Join(BinDir(), "connectors") }

// CheckedCommandsDir holds the stub commands of one connection that sends
// through Trebi. A run puts it on its PATH, so a raw command refuses.
func CheckedCommandsDir(id string) string { return filepath.Join(BinDir(), "checked", id) }

// SelfBinDir holds the trebi and toolbed links that a run puts on PATH.
func SelfBinDir() string { return filepath.Join(BinDir(), "self") }

// SelfExe returns the resolved path of the running executable.
func SelfExe() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		return real
	}
	return exe
}

// ToolbedDir is the home of toolbed: TOOLBED_HOME when set, else
// <Base>/toolbed when Base is not ~/.trebi (a test or a second daemon), else
// ~/.toolbed, the folder that the standalone binary also reads.
func ToolbedDir() string {
	if env := os.Getenv("TOOLBED_HOME"); env != "" {
		return env
	}
	h, err := os.UserHomeDir()
	if err != nil || filepath.Clean(Base()) != filepath.Join(h, ".trebi") {
		return filepath.Join(Base(), "toolbed")
	}
	return filepath.Join(h, ".toolbed")
}

func LibexecDir() string { return filepath.Join(Base(), "libexec") }
func LogsDir() string    { return filepath.Join(Base(), "logs") }
func RunsLogDir() string { return filepath.Join(Base(), "logs", "runs") }
func RunsDir() string    { return filepath.Join(Base(), "runs") }

// PhoneLogPath is the health log that the app of one phone sends.
func PhoneLogPath(clientID string) string {
	return filepath.Join(LogsDir(), "phones", clientID+".jsonl")
}

// RunDir holds the input files of one run, such as the events.json of a
// batch run.
func RunDir(id string) string { return filepath.Join(RunsDir(), id) }

// RunLogDir holds the files of the tries of the steps of one run.
func RunLogDir(runID string) string { return filepath.Join(RunsLogDir(), runID) }

// RunStepLogPath is the log (stderr) of one try of a step.
func RunStepLogPath(runID, stepID string, try int) string {
	return filepath.Join(RunLogDir(runID), stepID+"."+strconv.Itoa(try)+".log")
}

// RunStepOutPath is the printed output (stdout) of one try of a step.
func RunStepOutPath(runID, stepID string, try int) string {
	return filepath.Join(RunLogDir(runID), stepID+"."+strconv.Itoa(try)+".out")
}

// RunStepDir holds the spec, the result, the input and the raw printed output
// of each try of the steps of one run, and the token file.
func RunStepDir(runID string) string { return filepath.Join(RunDir(runID), "steps") }

// RequestsDir holds the report snapshots of requests, one folder per id.
func RequestsDir() string { return filepath.Join(Base(), "requests") }

// ArtifactsDir holds the artifact store.
func ArtifactsDir() string { return filepath.Join(Base(), "artifacts") }

// ArtifactLinkKeyPath is the key that signs content links.
func ArtifactLinkKeyPath() string { return filepath.Join(ArtifactsDir(), "link.key") }

// ArtifactBlobsDir holds the artifact bytes, named by their sha256.
func ArtifactBlobsDir() string { return filepath.Join(ArtifactsDir(), "blobs", "sha256") }

// AppsDir holds one folder for each app: the install of its versions, and its data.
func AppsDir() string { return filepath.Join(Base(), "apps") }

// AppDir is the folder of one app, named by the id of its artifact.
func AppDir(id string) string { return filepath.Join(AppsDir(), id) }

// AppDataDir holds the data of one app. It stays across versions.
func AppDataDir(id string) string { return filepath.Join(AppDir(id), "data") }

// AppChatDir is the empty working folder of the chat of one app.
func AppChatDir(id string) string { return filepath.Join(AppDir(id), "chat") }

// AppPointsDir holds the restore points of one app. Its service cannot write there.
func AppPointsDir(id string) string { return filepath.Join(AppDir(id), "points") }

// AppDesignDir holds the icon files of one look of an app.
func AppDesignDir(id, hash string) string { return filepath.Join(AppDir(id), "design", hash) }

// AppVersionDir is the install folder of version n of one app.
func AppVersionDir(id string, n int) string { return filepath.Join(AppDir(id), "v"+strconv.Itoa(n)) }

// AppRenderDir holds the screenshots of version n of one app.
func AppRenderDir(id string, n int) string {
	return filepath.Join(AppDir(id), "renders", "v"+strconv.Itoa(n))
}

// AppRenderStagingDir holds the screenshots of one save of an app.
func AppRenderStagingDir(name string) string { return AppStagingDir(name + ".render") }

// AppTrashDir holds an install folder that a new install replaces, until that install ends.
func AppTrashDir(id string) string { return filepath.Join(AppDir(id), ".trash") }

// AppStagingRoot holds the staging folders of the saves of apps.
func AppStagingRoot() string { return filepath.Join(AppsDir(), ".staging") }

// AppStagingDir is the staging folder of one save of an app.
func AppStagingDir(name string) string { return filepath.Join(AppStagingRoot(), name) }

// AppTmpDir holds the temporary files of the service of one app.
func AppTmpDir(id string) string { return filepath.Join(AppDir(id), "tmp") }

// AppLogPath is the stream log of the service of one app.
func AppLogPath(id string) string { return filepath.Join(AppDir(id), "logs", "service.jsonl") }

// AppTrebiLogPath is the log of what Trebi does for one app.
func AppTrebiLogPath(id string) string { return filepath.Join(AppDir(id), "logs", "trebi.jsonl") }

// AppPageLogPath is the log of the pages of one app.
func AppPageLogPath(id string) string { return filepath.Join(AppDir(id), "logs", "page.jsonl") }

// AppProcessPath records the process group of the last started service of one app.
func AppProcessPath(id string) string { return filepath.Join(AppDir(id), "process.json") }

// UVCacheDir holds the package cache of uv for the runs.
func UVCacheDir() string { return filepath.Join(Base(), "uv", "cache") }

// UVPythonDir holds the Python installs that uv makes for the runs.
func UVPythonDir() string { return filepath.Join(Base(), "uv", "python") }

// BunDir holds the caches of Bun and the lint config of the apps. Only Trebi uses it.
func BunDir() string { return filepath.Join(Base(), "bun") }

// SpeechDir holds the speech model.
func SpeechDir() string { return filepath.Join(Base(), "speech") }

// UploadsDir holds the images that a person adds to a message, one folder
// per workspace.
func UploadsDir() string { return filepath.Join(Base(), "uploads") }

// ConnectionsDir holds one folder per connection, named by its id.
func ConnectionsDir() string { return filepath.Join(Base(), "connectors") }

// ConnectionDir is the folder of one connection: the unit of backup and
// restore.
func ConnectionDir(id string) string { return filepath.Join(ConnectionsDir(), id) }

// PackagesDir holds the unpacked catalog packages, shared by type.
func PackagesDir() string { return filepath.Join(Base(), "packages", "connectors") }

// PackageDir is the unpacked snapshot of one connector type at one version.
func PackageDir(typ, version string) string { return filepath.Join(PackagesDir(), typ, version) }

// ConnectorStagingRoot holds the folders that a link check fetched.
func ConnectorStagingRoot() string { return filepath.Join(PackagesDir(), ".staging") }

// ConnectorStagingDir is the folder of one link check.
func ConnectorStagingDir(id string) string { return filepath.Join(ConnectorStagingRoot(), id) }

// TemplatePackagesDir holds the installed templates, one folder per name.
func TemplatePackagesDir() string { return filepath.Join(Base(), "packages", "templates") }

// TemplatePackageDir is one installed version of a template.
func TemplatePackageDir(name, version string) string {
	return filepath.Join(TemplatePackagesDir(), name, version)
}

// TemplateStagingRoot holds the folders of the template checks.
func TemplateStagingRoot() string { return filepath.Join(TemplatePackagesDir(), ".staging") }

// TemplateStagingDir is the folder of one template check.
func TemplateStagingDir(id string) string { return filepath.Join(TemplateStagingRoot(), id) }

// VisorDir is the home of the agent-visor of this machine: its store, its
// socket, its sessions, and its harness installs.
func VisorDir() string { return filepath.Join(Base(), "visor") }

// VisorSocket is the socket of the agent-visor.
func VisorSocket() string { return filepath.Join(VisorDir(), "visor.sock") }

func DaemonLogPath() string { return filepath.Join(Base(), "logs", "trebid.log") }

// EnsureDirs creates the standard directory tree.
func EnsureDirs() error {
	dirs := []string{
		Base(),
		SkillsDir(),
		TemplatesDir(),
		filepath.Join(VisorDir(), "harness"),
		BinDir(),
		SelfBinDir(),
		LibexecDir(),
		LogsDir(),
		RunsLogDir(),
		RunsDir(),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return ensureSecretsDir()
}

// ensureSecretsDir creates the secrets dir at 0700 and fixes a wrong mode.
func ensureSecretsDir() error {
	d := SecretsDir()
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(d)
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return os.MkdirAll(SecretsPendingDir(), 0o700)
}

// WriteAtomic writes data to path through a temp file and a rename, so a
// crash or a second writer never leaves half a file. The folder must exist.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".trebi-write-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Chmod(mode), tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name()) // best effort; the write already failed
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name()) // best effort; the write already failed
		return err
	}
	return nil
}
