package job

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/notify"
	"gopkg.in/yaml.v3"
)

// WriteAtomic writes data to path with mode 0644 through a temp file and a
// rename.
func WriteAtomic(path string, data []byte) error {
	return home.WriteAtomic(path, data, 0o644)
}

// SetDisabled toggles disabled: in frontmatter via line-level mutate (preserves comments).
func SetDisabled(path string, disabled bool) error {
	val := "false"
	if disabled {
		val = "true"
	}
	return setScalarField(path, "disabled", val)
}

// SetArchived writes archived_at, or removes the key when at is zero. An
// archive keeps the first time when the key is already there.
func SetArchived(path string, at time.Time) error {
	if at.IsZero() {
		return setTopLevelField(path, "archived_at", "")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if scanKey(data, "archived_at") != "" {
		return nil
	}
	return setTopLevelField(path, "archived_at", at.UTC().Format(time.RFC3339))
}

// KeepArchived writes prev back when the file at path lost its archived_at
// after a full-text write. An empty prev does nothing.
func KeepArchived(path, prev string) error {
	if prev == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if scanKey(data, "archived_at") != "" {
		return nil
	}
	return setTopLevelField(path, "archived_at", prev)
}

// SetName writes the optional identity `name:` field. Callers own the
// file/folder consistency check.
func SetName(path, name string) error {
	return setScalarField(path, "name", strconv.Quote(name))
}

// patchScalars are the top-level frontmatter fields a patch may set.
// harness, model, and effort are handled together by applyHarnessPatch because
// they share one YAML node that can be a scalar or a map.
var patchScalars = []string{"title", "connectors", "description", "working_dir", "continue_prompt", "thread"} //nolint:gochecknoglobals // static field list, never mutated

// patchHarnessFields are keys of the nested harness: node.
var patchHarnessFields = map[string]bool{"harness": true, "model": true, "effort": true, "backup": true} //nolint:gochecknoglobals // static key set, never mutated

// patchSessionFields map a dotted session key to its frontmatter field.
var patchSessionFields = map[string]string{ //nolint:gochecknoglobals // static field table, never mutated
	"session.max_duration": "max_duration",
	"session.idle_timeout": "idle_timeout",
	"session.keep_alive":   "keep_alive",
	"session.nudge":        "nudge",
	"session.resumable":    "resumable",
	"session.if_running":   "if_running",
	"session.continue":     "continue",
}

// MergePatchFrontmatter applies a JSON-merge-patch of known scalar frontmatter fields.
// Supports: disabled, harness, title, connectors, description,
// working_dir, env_file, keep_runs, related, memory, continue_prompt, thread, folder, on_fail,
// and session.* scalars; connectors is always a list. The inputs, outputs, triggers, and steps
// blocks take a full list; a null value removes the key. A nested "session" map is flattened
// to session.idle_timeout etc. via line rewrite. An unknown key is an error:
// a silent success would tell the caller a change landed when it did not.
//
// The steps run on a scratch copy with the same base name, and the result
// replaces path in one write. A refused patch leaves path as it was.
func MergePatchFrontmatter(path string, patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, _, err := locateFrontmatter(orig); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	out, err := mergePatchBytes(orig, filepath.Base(path), patch)
	if err != nil {
		return err
	}
	return WriteAtomic(path, out)
}

// MergePatchBytes is MergePatchFrontmatter on the bytes of a JOB.md. It
// writes nothing to a job path.
func MergePatchBytes(data []byte, patch map[string]any) ([]byte, error) {
	if len(patch) == 0 {
		return data, nil
	}
	if _, _, err := locateFrontmatter(data); err != nil {
		return nil, err
	}
	return mergePatchBytes(data, "JOB.md", patch)
}

// mergePatchBytes runs the patch steps on a scratch copy of data, a file of
// the base name name, and gives the new bytes.
func mergePatchBytes(data []byte, name string, patch map[string]any) ([]byte, error) {
	dir, err := os.MkdirTemp("", "trebi-patch-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }() // scratch dir; nothing to report
	scratch := filepath.Join(dir, name)
	if err := os.WriteFile(scratch, data, 0o600); err != nil {
		return nil, err
	}
	if err := mergePatchSteps(scratch, patch); err != nil {
		return nil, err
	}
	return os.ReadFile(scratch)
}

func mergePatchSteps(path string, patch map[string]any) error {
	flattenSessionPatch(patch)
	flattenTeamPatch(patch)
	if err := checkPatchKeys(patch); err != nil {
		return err
	}
	if isAgentFile(path) {
		if err := CheckAgentPatch(patch); err != nil {
			return err
		}
	}
	folder, folderSet, err := folderPatch(path, patch)
	if err != nil {
		return err
	}
	steps := []func(string, map[string]any) error{
		applyDisabledPatch, applyTeamPatch, applyEnvFilePatch, applyKeepRunsPatch, applyRelatedPatch,
		applyMemoryPatch, applyScalarPatch, applyHarnessPatch, applyRoutePatch, applyContactsPatch,
		applyContactsOtherPatch, applyChatPowerPatch, applyOnFailPatch, applyBlockPatch,
	}
	for _, step := range steps {
		if err := step(path, patch); err != nil {
			return err
		}
	}
	if folderSet {
		if err := setTopLevelField(path, "folder", folder); err != nil {
			return err
		}
	}
	return applySessionPatch(path, patch)
}

// checkPatchKeys rejects a key the writer does not honor.
func checkPatchKeys(patch map[string]any) error {
	if _, ok := patch["contact"]; ok {
		return errors.New("contact is removed: each person has an order (trebi notify person)")
	}
	known := map[string]bool{"disabled": true, "harness": true, "alerts": true, "notify": true, "contacts": true, "contacts_other": true, "folder": true, "env_file": true, "keep_runs": true, "related": true, "chat_power": true, "inputs": true, "outputs": true, "triggers": true, "steps": true, "on_fail": true, "team.handoff": true, "memory": true}
	for k := range patchHarnessFields {
		known[k] = true
	}
	for _, k := range patchScalars {
		known[k] = true
	}
	for k := range patchSessionFields {
		known[k] = true
	}
	unknown := make([]string, 0, len(patch))
	for k := range patch {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	valid := append([]string{"disabled", "harness", "model", "effort", "backup"}, patchScalars...)
	valid = append(valid, "alerts", "notify", "contacts", "contacts_other", "folder", "env_file", "keep_runs", "related", "chat_power", "memory", "inputs", "outputs", "triggers", "steps", "on_fail", "session", "team.handoff")
	return fmt.Errorf("unknown patch field(s) %s; valid fields are %s",
		strings.Join(unknown, ", "), strings.Join(valid, ", "))
}

// CheckAgentPatch checks the chat_power and the description of an AGENT.md
// patch. A null description is refused, because an agent needs one.
func CheckAgentPatch(patch map[string]any) error {
	switch patch["chat_power"].(type) {
	case nil, bool:
	default:
		return errors.New("chat_power: must be true, false, or null")
	}
	v, ok := patch["description"]
	if !ok {
		return nil
	}
	if v == nil {
		v = ""
	}
	return CheckAgentDescription(fmt.Sprint(v))
}

// folderPatch checks the folder value before any write and returns it as
// YAML text. An empty or null value removes the key.
func folderPatch(path string, patch map[string]any) (text string, set bool, err error) {
	v, ok := patch["folder"]
	if !ok {
		return "", false, nil
	}
	s, isStr := v.(string)
	if v != nil && !isStr {
		return "", false, errors.New("folder: must be a string")
	}
	folder, err := NormalizeFolder(s)
	if err != nil {
		return "", false, fmt.Errorf("folder: %w", err)
	}
	if folder == "" {
		return "", true, nil
	}
	if isAgentFile(path) {
		return "", false, errors.New("folder: applies only to a job")
	}
	out, err := yaml.Marshal(folder)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(out)), true, nil
}

// flattenSessionPatch lifts a nested session map into dotted session.* keys.
func flattenSessionPatch(patch map[string]any) {
	if sess, ok := patch["session"].(map[string]any); ok {
		for k, v := range sess {
			patch["session."+k] = v
		}
		delete(patch, "session")
	}
}

// flattenTeamPatch lifts a nested team map into dotted team.* keys.
func flattenTeamPatch(patch map[string]any) {
	if team, ok := patch["team"].(map[string]any); ok {
		for k, v := range team {
			patch["team."+k] = v
		}
		delete(patch, "team")
	}
}

// applyTeamPatch writes team.handoff as true or false. A null value removes
// the key, so the trigger of the run decides. A job has no other team key.
func applyTeamPatch(path string, patch map[string]any) error {
	v, ok := patch["team.handoff"]
	if !ok {
		return nil
	}
	if isAgentFile(path) {
		return errors.New("team.handoff: applies only to a job")
	}
	text := ""
	switch b := v.(type) {
	case nil:
	case bool:
		text = "\n  handoff: " + strconv.FormatBool(b)
	default:
		return errors.New("team.handoff: must be true, false or null")
	}
	delete(patch, "team.handoff")
	return setTopLevelField(path, "team", text)
}

// applyEnvFilePatch writes env_file as true or false. A null value removes
// the key, so the launch takes the kit value or the default.
func applyEnvFilePatch(path string, patch map[string]any) error {
	v, ok := patch["env_file"]
	if !ok {
		return nil
	}
	text := ""
	switch b := v.(type) {
	case nil:
	case bool:
		text = strconv.FormatBool(b)
	case string:
		if b != "true" && b != "false" {
			return errors.New("env_file: must be true, false, or null")
		}
		text = b
	default:
		return errors.New("env_file: must be true, false, or null")
	}
	delete(patch, "env_file")
	return setTopLevelField(path, "env_file", text)
}

// applyKeepRunsPatch sets keep_runs (a whole number, 0 keeps all); null
// removes the key, so defaults.keep_runs applies.
func applyKeepRunsPatch(path string, patch map[string]any) error {
	v, ok := patch["keep_runs"]
	if !ok {
		return nil
	}
	text := ""
	switch n := v.(type) {
	case nil:
	case float64:
		if n < 0 || n != math.Trunc(n) {
			return errors.New("keep_runs: must be a whole number >= 0, or null")
		}
		text = strconv.FormatInt(int64(n), 10)
	case int:
		if n < 0 {
			return errors.New("keep_runs: must be a whole number >= 0, or null")
		}
		text = strconv.Itoa(n)
	default:
		return errors.New("keep_runs: must be a whole number >= 0, or null")
	}
	delete(patch, "keep_runs")
	return setTopLevelField(path, "keep_runs", text)
}

// applyRelatedPatch sets related (true or false); null removes the key, so
// the key of the owner agent, then defaults.related.enabled, applies.
func applyRelatedPatch(path string, patch map[string]any) error {
	v, ok := patch["related"]
	if !ok {
		return nil
	}
	text := ""
	switch b := v.(type) {
	case nil:
	case bool:
		text = strconv.FormatBool(b)
	default:
		return errors.New("related: must be true, false, or null")
	}
	delete(patch, "related")
	return setTopLevelField(path, "related", text)
}

// applyChatPowerPatch sets chat_power (true or false); null removes the key.
// Only an AGENT.md holds the key. CheckAgentPatch checks the type.
func applyChatPowerPatch(path string, patch map[string]any) error {
	v, ok := patch["chat_power"]
	if !ok {
		return nil
	}
	if !isAgentFile(path) {
		return errors.New("chat_power: belongs in AGENT.md")
	}
	text := ""
	if v != nil {
		text = fmt.Sprint(v)
	}
	return setTopLevelField(path, "chat_power", text)
}

// applyMemoryPatch sets memory (true or false); null removes the key. The
// map form stays a file edit.
func applyMemoryPatch(path string, patch map[string]any) error {
	v, ok := patch["memory"]
	if !ok {
		return nil
	}
	text := ""
	switch b := v.(type) {
	case nil:
	case bool:
		text = strconv.FormatBool(b)
	case string:
		if b != "true" && b != "false" {
			return errors.New("memory: want true, false, or null")
		}
		text = b
	default:
		return errors.New("memory: want true, false, or null")
	}
	delete(patch, "memory")
	return setTopLevelField(path, "memory", text)
}

// applyDisabledPatch handles the bool-typed disabled key and removes it from patch.
func applyDisabledPatch(path string, patch map[string]any) error {
	v, ok := patch["disabled"]
	if !ok {
		return nil
	}
	switch b := v.(type) {
	case bool:
		if err := SetDisabled(path, b); err != nil {
			return err
		}
	case string:
		if err := SetDisabled(path, b == "true" || b == "1"); err != nil {
			return err
		}
	}
	delete(patch, "disabled")
	return nil
}

// applyScalarPatch writes the known top-level scalar fields present in patch.
func applyScalarPatch(path string, patch map[string]any) error {
	for _, k := range patchScalars {
		v, ok := patch[k]
		if !ok || v == nil {
			continue
		}
		set := setScalarField
		if patchBlockFields[k] {
			set = setTopLevelField
		}
		text, err := patchFieldText(k, v)
		if err != nil {
			return err
		}
		if err := set(path, k, text); err != nil {
			return err
		}
	}
	return nil
}

// patchBlockFields can hold a list or a text of more lines. A patch replaces
// only the top-level key, with the lines under it, so kit.connectors stays.
var patchBlockFields = map[string]bool{"connectors": true, "title": true, "description": true} //nolint:gochecknoglobals // static key set, never mutated

// patchFieldText renders one patch value as frontmatter text. connectors is
// a flow sequence; an item with a send mode is a {name, send} map. title and
// description are text of a person, so they get quotes. Every other field is
// a plain scalar.
func patchFieldText(key string, v any) (string, error) {
	switch key {
	case "connectors":
	case "title", "description":
		return strconv.Quote(strings.TrimSpace(fmt.Sprint(v))), nil
	default:
		return fmt.Sprint(v), nil
	}
	names, send, err := connectorEntries("connectors", v)
	if err != nil {
		return "", err
	}
	items := make([]string, len(names))
	for i, n := range names {
		items[i] = n
		if mode, ok := send[n]; ok {
			items[i] = "{name: " + n + ", send: " + string(mode) + "}"
		}
	}
	return "[" + strings.Join(items, ", ") + "]", nil
}

// applyBlockPatch replaces the inputs block, the outputs block, the triggers
// list, and the steps list. Each value is the full list. A null value removes
// the key. A value that does not parse is an error before any write. Only a
// JOB.md holds an outputs block.
func applyBlockPatch(path string, patch map[string]any) error {
	if v, ok := patch["outputs"]; ok && v != nil && isAgentFile(path) {
		return errors.New("outputs: belongs in a JOB.md")
	}
	writers := map[string]func(any) (string, error){"inputs": inputsPatchText, "outputs": outputsPatchText, "triggers": triggersPatchText, "steps": stepsPatchText}
	for _, k := range []string{"inputs", "outputs", "triggers", "steps"} {
		v, ok := patch[k]
		if !ok {
			continue
		}
		text, err := writers[k](v)
		if err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
		if err := setTopLevelField(path, k, text); err != nil {
			return err
		}
	}
	return nil
}

// applyOnFailPatch writes on_fail as agent or alert. A null value removes the
// key, so the job default applies.
func applyOnFailPatch(path string, patch map[string]any) error {
	v, ok := patch["on_fail"]
	if !ok {
		return nil
	}
	text, isStr := v.(string)
	if v != nil && (!isStr || OnFail(text) != OnFailAgent && OnFail(text) != OnFailAlert) {
		return errors.New("on_fail: must be agent, alert, or null")
	}
	delete(patch, "on_fail")
	return setTopLevelField(path, "on_fail", text)
}

func inputsPatchText(v any) (string, error) { return fieldsPatchText(v, fieldInput) }

func outputsPatchText(v any) (string, error) { return fieldsPatchText(v, fieldOutput) }

// fieldsPatchText renders a JSON list of fields as the inputs or the outputs
// block. The YAML round trip checks each entry as the file does.
func fieldsPatchText(v any, k fieldKind) (string, error) {
	if v == nil {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var list []Input
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", errors.New("want a list of " + k.noun() + "s with name, type, and label")
	}
	if len(list) == 0 {
		return "", nil
	}
	for _, in := range list {
		switch {
		case in.Name == "":
			return "", errors.New("each " + k.noun() + " needs a name")
		case k == fieldOutput && in.Default != nil:
			return "", fmt.Errorf("outputs.%s: an output has no default", in.Name)
		}
	}
	block, err := yaml.Marshal(Inputs(list))
	if err != nil {
		return "", err
	}
	var check []Input
	if k == fieldOutput {
		err = yaml.Unmarshal(block, (*Outputs)(&check))
	} else {
		err = yaml.Unmarshal(block, (*Inputs)(&check))
	}
	if err != nil {
		return "", err
	}
	for _, in := range check {
		if err := in.Validate(); err != nil {
			return "", err
		}
	}
	return blockText(block), nil
}

func triggersPatchText(v any) (string, error) {
	if v == nil {
		return "", nil
	}
	// The YAML keys of a trigger are the patch keys, so a YAML round trip
	// decodes the JSON value.
	src, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	var list []TriggerYAML
	if err := yaml.Unmarshal(src, &list); err != nil {
		return "", errors.New("want a list of triggers")
	}
	if len(list) == 0 {
		return "", nil
	}
	if _, err := normalizeTriggers(list); err != nil {
		return "", err
	}
	block, err := yaml.Marshal(list)
	if err != nil {
		return "", err
	}
	return blockText(block), nil
}

// stepsPatchText renders the steps of a patch, a JSON list, as the steps block.
func stepsPatchText(v any) (string, error) {
	if v == nil {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var list Steps
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", errors.New(`want a list of steps; each step input is {"ref": …} or {"value": …}`)
	}
	if len(list) == 0 {
		return "", nil
	}
	block, err := yaml.Marshal(list)
	if err != nil {
		return "", err
	}
	return blockText(block), nil
}

// blockText indents a YAML block to sit under a top-level key.
func blockText(block []byte) string {
	lines := strings.Split(strings.TrimRight(string(block), "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return "\n" + strings.Join(lines, "\n")
}

// applyRoutePatch writes notify as a flow sequence and alerts as a flow map.
// A null value removes the key, so the file inherits the route or the
// alerts. An empty alerts map removes the key too.
func applyRoutePatch(path string, patch map[string]any) error {
	for _, k := range []string{"alerts", "notify"} {
		v, ok := patch[k]
		if !ok {
			continue
		}
		text := ""
		if v != nil {
			var err error
			if text, err = routeFieldText(k, v); err != nil {
				return err
			}
		}
		if err := setTopLevelField(path, k, text); err != nil {
			return err
		}
	}
	return nil
}

// applyContactsPatch writes the top-level contacts list. A null value
// removes the key.
func applyContactsPatch(path string, patch map[string]any) error {
	v, ok := patch["contacts"]
	if !ok {
		return nil
	}
	if v == nil {
		return setTopLevelField(path, "contacts", "")
	}
	var lines []string
	switch list := v.(type) {
	case []string:
		lines = list
	case []any:
		for _, e := range list {
			str, isStr := e.(string)
			if !isStr {
				return fmt.Errorf("contacts must be a list of strings")
			}
			lines = append(lines, str)
		}
	default:
		return fmt.Errorf("contacts must be a list of strings")
	}
	list, err := contacts.Parse(lines)
	if err != nil {
		return err
	}
	items := make([]string, 0, len(list))
	for _, e := range list.Strings() {
		items = append(items, strconv.Quote(e))
	}
	return setTopLevelField(path, "contacts", "["+strings.Join(items, ", ")+"]")
}

// applyContactsOtherPatch writes the top-level contacts_other value. A null
// value removes the key. Only an AGENT.md holds the key.
func applyContactsOtherPatch(path string, patch map[string]any) error {
	v, ok := patch["contacts_other"]
	if !ok {
		return nil
	}
	if !isAgentFile(path) {
		return errors.New("contacts_other: belongs in AGENT.md")
	}
	if v == nil {
		return setTopLevelField(path, "contacts_other", "")
	}
	text, isStr := v.(string)
	if !isStr {
		return errors.New("contacts_other: use ask or block")
	}
	other, err := contacts.ParseOther(text)
	if err != nil {
		return err
	}
	return setTopLevelField(path, "contacts_other", string(other))
}

// routeFieldText validates an alerts or notify value and renders it. An
// empty alerts value renders as "", which removes the key.
func routeFieldText(key string, v any) (string, error) {
	if key == "alerts" {
		alerts, _, err := notify.ParseAlerts(v)
		if err != nil || alerts.Empty() {
			return "", err
		}
		return alerts.Text(), nil
	}
	var items []string
	steps, err := notify.ParseSteps(v)
	if err != nil {
		return "", err
	}
	for _, st := range steps {
		item := "{via: " + strconv.Quote(st.Via)
		if st.To != "" {
			item += ", to: " + strconv.Quote(st.To)
		}
		items = append(items, item+"}")
	}
	return "[" + strings.Join(items, ", ") + "]", nil
}

// applySessionPatch writes session.* keys under the session: block.
func applySessionPatch(path string, patch map[string]any) error {
	for patchKey, field := range patchSessionFields {
		v, ok := patch[patchKey]
		if !ok || v == nil {
			continue
		}
		if err := setSessionField(path, field, fmt.Sprint(v)); err != nil {
			return err
		}
	}
	return nil
}

// backupPatch reads the backup patch value. False is the opt-out and is the
// only value that the file keeps: true and null remove the key, so the owner
// agent value applies.
func backupPatch(patch map[string]any) (b *bool, set bool, err error) {
	v, ok := patch["backup"]
	if !ok {
		return nil, false, nil
	}
	switch t := v.(type) {
	case nil:
		return nil, true, nil
	case bool:
		b = &t
	case string:
		if t != "true" && t != "false" {
			return nil, false, errors.New("backup: must be true, false, or null")
		}
		v := t == "true"
		b = &v
	default:
		return nil, false, errors.New("backup: must be true, false, or null")
	}
	if *b {
		return nil, true, nil
	}
	return b, true, nil
}

// applyHarnessPatch writes harness/model/effort/backup into the one harness:
// node. The node stays a plain scalar while no override is set, so files that
// only name a harness keep their one-line form. A null or empty value clears
// the field; with no field left, the node goes and the owner agent value
// applies.
func applyHarnessPatch(path string, patch map[string]any) error {
	backup, backupSet, err := backupPatch(patch)
	if err != nil {
		return err
	}
	field := func(key string) *string {
		v, ok := patch[key]
		if !ok {
			return nil
		}
		s := ""
		if v != nil {
			s = fmt.Sprint(v)
		}
		return &s
	}
	name, model, effort := field("harness"), field("model"), field("effort")
	if name == nil && model == nil && effort == nil && !backupSet {
		return nil
	}
	return setHarnessSpec(path, name, model, effort, backup, backupSet)
}

// harnessSpecValue is the mutable scalar view of the harness node.
type harnessSpecValue struct {
	Name   string
	Model  string
	Effort string
	Backup *bool
}

// findHarnessNode finds the harness key in the frontmatter lines. It returns
// the line index (-1 when absent), the count of child lines, and the value.
func findHarnessNode(fmLines []string) (idx, children int, cur harnessSpecValue) {
	idx = -1
	for i, line := range fmLines {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "harness:") {
			continue
		}
		idx = i
		raw := strings.TrimSpace(strings.TrimPrefix(trim, "harness:"))
		if raw != "" {
			cur = parseHarnessScalar(raw)
			break
		}
		// Block form: consume indented child lines.
		for j := i + 1; j < len(fmLines); j++ {
			child := fmLines[j]
			if child == "" {
				break
			}
			if child[0] != ' ' && child[0] != '\t' {
				break
			}
			children++
			k, v, ok := strings.Cut(strings.TrimSpace(child), ":")
			if !ok {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			switch strings.TrimSpace(k) {
			case "name":
				cur.Name = v
			case "model":
				cur.Model = v
			case "effort":
				cur.Effort = v
			case "backup":
				if b, err := strconv.ParseBool(v); err == nil {
					cur.Backup = &b
				}
			}
		}
		break
	}
	return idx, children, cur
}

// setHarnessSpec writes the harness node. A nil name, model, or effort keeps
// the value; backupSet with a nil backup removes the backup key.
func setHarnessSpec(path string, name, model, effort *string, backup *bool, backupSet bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmStart, fmEnd, err := locateFrontmatter(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fmContent := string(data[fmStart:fmEnd])
	var fmLines []string
	if fmContent != "" {
		fmLines = strings.Split(strings.TrimRight(fmContent, "\n"), "\n")
	}

	idx, children, cur := findHarnessNode(fmLines)

	apply := func(dst *string, src *string) {
		if src != nil {
			*dst = *src
		}
	}
	apply(&cur.Name, name)
	apply(&cur.Model, model)
	apply(&cur.Effort, effort)
	if backupSet {
		cur.Backup = backup
	}

	var block []string
	if cur != (harnessSpecValue{}) {
		block = renderHarnessSpec(cur)
	}
	if idx < 0 {
		fmLines = append(block, fmLines...)
	} else {
		tail := append([]string{}, fmLines[idx+1+children:]...)
		fmLines = append(fmLines[:idx], block...)
		fmLines = append(fmLines, tail...)
	}

	newFm := strings.Join(fmLines, "\n") + "\n"
	out := make([]byte, 0, len(data)+64)
	out = append(out, data[:fmStart]...)
	out = append(out, newFm...)
	out = append(out, data[fmEnd:]...)
	return WriteAtomic(path, out)
}

// parseHarnessScalar reads a scalar or flow-map harness value.
func parseHarnessScalar(raw string) harnessSpecValue {
	if strings.HasPrefix(raw, "{") {
		var spec HarnessSpec
		if err := yaml.Unmarshal([]byte(raw), &spec); err == nil {
			return harnessSpecValue(spec)
		}
	}
	return harnessSpecValue{Name: strings.Trim(raw, `"'`)}
}

// renderHarnessSpec returns the harness node lines: a scalar when only the
// name is set, otherwise a two-space-indented block.
func renderHarnessSpec(v harnessSpecValue) []string {
	if v.Model == "" && v.Effort == "" && v.Backup == nil {
		return []string{"harness: " + v.Name}
	}
	out := []string{"harness:"}
	if v.Name != "" {
		out = append(out, "  name: "+v.Name)
	}
	if v.Model != "" {
		out = append(out, "  model: "+v.Model)
	}
	if v.Effort != "" {
		out = append(out, "  effort: "+v.Effort)
	}
	if v.Backup != nil {
		out = append(out, "  backup: "+strconv.FormatBool(*v.Backup))
	}
	return out
}

// setScalarField writes one top-level scalar field.
func setScalarField(path, key, value string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmStart, fmEnd, err := locateFrontmatter(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fmContent := string(data[fmStart:fmEnd])
	var fmLines []string
	if fmContent != "" {
		fmLines = strings.Split(strings.TrimRight(fmContent, "\n"), "\n")
	}
	newLines := setFieldInBlock(fmLines, key, value)
	var newFm string
	if len(newLines) > 0 {
		newFm = strings.Join(newLines, "\n") + "\n"
	}
	out := make([]byte, 0, len(data)+64)
	out = append(out, data[:fmStart]...)
	out = append(out, newFm...)
	out = append(out, data[fmEnd:]...)
	return WriteAtomic(path, out)
}

func locateFrontmatter(data []byte) (start, end int, err error) {
	if len(data) < 4 || string(data[0:3]) != "---" {
		return 0, 0, fmt.Errorf("no frontmatter")
	}
	nl := strings.IndexByte(string(data), '\n')
	if nl < 0 {
		return 0, 0, fmt.Errorf("malformed frontmatter")
	}
	start = nl + 1
	rest := data[start:]
	idx := 0
	for idx < len(rest) {
		lineEnd := idx
		for lineEnd < len(rest) && rest[lineEnd] != '\n' {
			lineEnd++
		}
		line := string(rest[idx:lineEnd])
		if strings.TrimRight(line, " \t\r") == "---" {
			return start, start + idx, nil
		}
		if lineEnd >= len(rest) {
			break
		}
		idx = lineEnd + 1
	}
	return 0, 0, fmt.Errorf("unclosed frontmatter")
}

func setFieldInBlock(fm []string, key, value string) []string {
	prefix := key + ":"
	for i, line := range fm {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, prefix) && (len(trim) == len(prefix) || trim[len(prefix)] == ' ') {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			fm[i] = indent + key + ": " + value
			return fm
		}
	}
	return append(fm, key+": "+value)
}

// setTopLevelField sets a top-level key and drops the block items under it.
// An empty value removes the key.
func setTopLevelField(path, key, value string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmStart, fmEnd, err := locateFrontmatter(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var fmLines []string
	if fm := strings.TrimRight(string(data[fmStart:fmEnd]), "\n"); fm != "" {
		fmLines = strings.Split(fm, "\n")
	}
	newLines := setTopLevelInBlock(fmLines, key, value)
	out := make([]byte, 0, len(data)+64)
	out = append(out, data[:fmStart]...)
	out = append(out, strings.Join(newLines, "\n")+"\n"...)
	out = append(out, data[fmEnd:]...)
	return WriteAtomic(path, out)
}

func setTopLevelInBlock(fm []string, key, value string) []string {
	prefix := key + ":"
	for i, line := range fm {
		if !strings.HasPrefix(line, prefix) || (len(line) > len(prefix) && line[len(prefix)] != ' ') {
			continue
		}
		end := i + 1
		for end < len(fm) && (fm[end] == "" || fm[end][0] == ' ' || fm[end][0] == '\t' || fm[end][0] == '-') {
			end++
		}
		out := append([]string{}, fm[:i]...)
		if value != "" {
			out = append(out, topLevelLine(key, value))
		}
		return append(out, fm[end:]...)
	}
	if value == "" {
		return fm
	}
	return append(fm, topLevelLine(key, value))
}

// topLevelLine is the text of key and value. A value that starts with a
// line break is a block under the key.
func topLevelLine(key, value string) string {
	if strings.HasPrefix(value, "\n") {
		return key + ":" + value
	}
	return key + ": " + value
}

// setSessionField sets a key under the session: mapping in frontmatter.
func setSessionField(path, key, value string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmStart, fmEnd, err := locateFrontmatter(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fmLines := strings.Split(strings.TrimRight(string(data[fmStart:fmEnd]), "\n"), "\n")
	// Find session: block
	sessIdx := -1
	for i, line := range fmLines {
		if strings.TrimSpace(line) == "session:" || strings.HasPrefix(strings.TrimSpace(line), "session:") {
			sessIdx = i
			break
		}
	}
	entry := "  " + key + ": " + value
	if sessIdx < 0 {
		fmLines = append(fmLines, "session:", entry)
	} else {
		fmLines = setInSessionBlock(fmLines, sessIdx, key, entry)
	}
	newFm := strings.Join(fmLines, "\n") + "\n"
	out := make([]byte, 0, len(data)+64)
	out = append(out, data[:fmStart]...)
	out = append(out, newFm...)
	out = append(out, data[fmEnd:]...)
	return WriteAtomic(path, out)
}

// setInSessionBlock replaces key in the session child lines or inserts entry
// after the last child.
func setInSessionBlock(fmLines []string, sessIdx int, key, entry string) []string {
	prefix := key + ":"
	insertAt := sessIdx + 1
	for i := sessIdx + 1; i < len(fmLines); i++ {
		trim := strings.TrimSpace(fmLines[i])
		if trim == "" {
			insertAt = i + 1
			continue
		}
		// next top-level key (no indent)
		if len(fmLines[i]) > 0 && fmLines[i][0] != ' ' && fmLines[i][0] != '\t' {
			break
		}
		insertAt = i + 1
		if strings.HasPrefix(trim, prefix) && (len(trim) == len(prefix) || trim[len(prefix)] == ' ') {
			fmLines[i] = entry
			return fmLines
		}
	}
	// insert after session header / last child
	tail := append([]string{}, fmLines[insertAt:]...)
	fmLines = append(fmLines[:insertAt], entry)
	return append(fmLines, tail...)
}

// Spec is a structured job definition. The server composes the front matter,
// so a client does not write YAML by hand. Content, when set, wins over every
// other field.
type Spec struct {
	// ID is written as the first key. Render adds it to Content too when
	// Content has no valid id.
	ID          string
	Content     string
	Title       string
	Prompt      string
	Harness     string
	Model       string
	Effort      string
	Description string
	Folder      string
	Contacts    []string
	// ContactsOther is written only when it is block: ask is the default.
	ContactsOther string
	Cron          string
	Every         string
	// Inputs and Outputs are the inputs and the outputs block in order.
	Inputs  Inputs
	Outputs []Input
	// Steps is the steps block in order. StepJob makes a job that runs steps,
	// also when it has none. Notes is the body of a step job.
	Steps   Steps
	StepJob bool
	Notes   string
	OnFail  OnFail
	Session SessionYAML
	Env     map[string]string
	// WorkingDir is working_dir. EnvFile is env_file. Backup is the backup
	// flag of the harness.
	WorkingDir string
	EnvFile    *bool
	Backup     *bool
	// Skills, Connectors, Memory, and State are the keys of a job that an
	// extraction copies from its source job, as the file holds them.
	Skills, Connectors, Memory, State any
	// Alerts nil or empty leaves the key out.
	Alerts *notify.Alerts
	// Notify nil leaves the key out; an empty list writes notify: [].
	Notify []notify.Step
}

// Render composes JOB.md text. It returns Content unchanged when set.
func (s Spec) Render() (string, error) {
	folder, err := NormalizeFolder(s.Folder)
	if err != nil {
		return "", fmt.Errorf("folder: %w", err)
	}
	if strings.TrimSpace(s.Content) != "" {
		if folder != "" {
			return "", errors.New("folder: set the folder key in the content")
		}
		if s.ID == "" || LooksLikeID(scanID([]byte(s.Content))) {
			return s.Content, nil
		}
		out, err := WithID([]byte(s.Content), s.ID)
		return string(out), err
	}
	steps := s.StepJob || len(s.Steps) > 0
	if !steps && strings.TrimSpace(s.Prompt) == "" {
		return "", errors.New("prompt or content is required")
	}
	if steps && (s.Prompt != "" || s.Harness != "" || s.Model != "" || s.Effort != "") {
		return "", errors.New("a step job has no prompt and no harness; set them on a prompt step")
	}
	body := s.Prompt
	if steps {
		body = s.Notes
	}
	fm := Frontmatter{
		ID:          s.ID,
		WorkingDir:  s.WorkingDir,
		EnvFile:     s.EnvFile,
		Harness:     HarnessSpec{Name: s.Harness, Model: s.Model, Effort: s.Effort, Backup: s.Backup},
		Title:       s.Title,
		Memory:      s.Memory,
		State:       s.State,
		Description: s.Description,
		Folder:      folder,
		Contacts:    s.Contacts,
		Session:     s.Session,
		Env:         s.Env,
		Skills:      s.Skills,
		Connectors:  s.Connectors,
		Triggers:    s.triggers(),
		Inputs:      s.Inputs,
		Outputs:     Outputs(s.Outputs),
		Steps:       s.Steps,
		OnFail:      string(s.OnFail),
	}
	if steps {
		fm.Runtime = RuntimeSteps
	}
	other, err := contacts.ParseOther(s.ContactsOther)
	if err != nil {
		return "", err
	}
	if other == contacts.OtherBlock {
		fm.ContactsOther = string(other)
	}
	if s.Alerts != nil {
		alerts, _, err := notify.ParseAlerts(s.Alerts)
		if err != nil {
			return "", err
		}
		if !alerts.Empty() {
			if err := fm.Alerts.Encode(alerts); err != nil {
				return "", err
			}
		}
	}
	if s.Notify != nil {
		if err := notify.ValidateSteps(s.Notify); err != nil {
			return "", err
		}
		if err := fm.Notify.Encode(s.Notify); err != nil {
			return "", err
		}
	}
	block, err := yaml.Marshal(fm)
	if err != nil {
		return "", err
	}
	// A step job with no step keeps the steps key: ParseBytes reads runtime:
	// steps with no steps as a step job that waits for its first step.
	if steps && len(s.Steps) == 0 {
		block = bytes.Replace(block, []byte("runtime: "+RuntimeSteps+"\n"), []byte("runtime: "+RuntimeSteps+"\nsteps: []\n"), 1)
	}
	out := "---\n" + string(block) + "---\n"
	if strings.TrimSpace(body) != "" {
		out += "\n" + strings.TrimSpace(body) + "\n"
	}
	return out, nil
}

func (s Spec) triggers() []TriggerYAML {
	var out []TriggerYAML
	if s.Cron != "" {
		out = append(out, TriggerYAML{Cron: s.Cron})
	}
	if s.Every != "" {
		out = append(out, TriggerYAML{Every: s.Every})
	}
	return out
}
