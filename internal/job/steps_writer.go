package job

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// StepPos says where a new or a moved step goes. After and Before name a step
// at the top or in a loop, and the step goes into the list of that step. To is
// "first" or "last" in the list of the loop In, or at the top when In is
// empty. The zero value is last at the top.
type StepPos struct {
	After, Before, To, In string
}

// StepsDoc is one JOB.md and the YAML node of its steps: sequence. start and
// end bound the bytes of the steps block: from its key line to the end of
// its last line.
type StepsDoc struct {
	data     []byte
	start    int
	end      int
	key, seq *yaml.Node
}

// StepEdit is one change to the steps of a job file.
type StepEdit struct {
	Op         string
	Step       string
	Definition map[string]any
	Set        map[string]any
	Pos        StepPos
	Patch      map[string]any
	Content    []byte
}

// StepEditResult says what a StepEdit changed.
type StepEditResult struct {
	Step  string
	Index int // add, remove, and move: the 1-based position of the step
	// Changed lists the keys that a set changed. Steps lists the ids of
	// the steps whose text or position changed.
	Changed []string
	Steps   []string
}

// The ops of a StepEdit.
const (
	StepOpAdd    = "add"
	StepOpSet    = "set"
	StepOpRemove = "remove"
	StepOpMove   = "move"
	StepOpPatch  = "patch" // a merge patch of the front matter
	StepOpFile   = "file"  // the whole new file
)

// Errors of the steps block editor.
var (
	ErrNotStepJob  = errors.New("job has no steps")
	ErrUnknownStep = errors.New("unknown step")
	ErrStepExists  = errors.New("a step with this id is already in the job")
	ErrStepEdit    = errors.New("bad step edit")
)

// ParseStepsDoc reads the steps block of a step job. A file with no
// top-level steps key gives ErrNotStepJob.
func ParseStepsDoc(data []byte) (*StepsDoc, error) {
	fmStart, fmEnd, err := locateFrontmatter(data)
	if err != nil {
		return nil, err
	}
	fm := data[fmStart:fmEnd]
	var doc yaml.Node
	if err := yaml.Unmarshal(fm, &doc); err != nil {
		return nil, err
	}
	root := doc.Content[0]
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, ErrNotStepJob
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, seq := root.Content[i], root.Content[i+1]
		if key.Value != "steps" {
			continue
		}
		if seq.Kind == yaml.ScalarNode && seq.Tag == "!!null" {
			seq = &yaml.Node{Kind: yaml.SequenceNode}
		}
		if seq.Kind != yaml.SequenceNode {
			return nil, errors.New("steps: want a list of steps")
		}
		next := 0
		if i+2 < len(root.Content) {
			next = root.Content[i+2].Line
		}
		start, end := blockRange(fm, key.Line, next)
		return &StepsDoc{data: data, start: fmStart + start, end: fmStart + end, key: key, seq: seq}, nil
	}
	return nil, ErrNotStepJob
}

// NewStepID makes a step id of a name: lower case, each run of other
// characters as _, and at most 40 characters. A taken id gets _2, _3, and
// so on. The result follows the id rule of a step.
func NewStepID(name string, taken []string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if space && b.Len() > 0 {
				b.WriteByte('_')
			}
			space = false
			b.WriteRune(r)
			continue
		}
		space = b.Len() > 0
	}
	id := b.String()
	switch {
	case id == "" || id == StepWhenID:
		id = "step"
	case id[0] >= '0' && id[0] <= '9':
		id = "step_" + id
	}
	if id = cut(id, 40); !slices.Contains(taken, id) {
		return id
	}
	for n := 2; ; n++ {
		suffix := "_" + strconv.Itoa(n)
		if cand := cut(id, 40-len(suffix)) + suffix; !slices.Contains(taken, cand) {
			return cand
		}
	}
}

// Validate gives ErrStepEdit when more than one of After, Before, and To is
// set, when In comes with After or Before, or when To has another value than
// first and last.
func (p StepPos) Validate() error {
	set := 0
	for _, s := range []string{p.After, p.Before, p.To} {
		if s != "" {
			set++
		}
	}
	switch {
	case set > 1:
		return fmt.Errorf("%w: give only one of after, before, and to", ErrStepEdit)
	case p.In != "" && p.After+p.Before != "":
		return fmt.Errorf("%w: after and before give the place in a loop too; remove in", ErrStepEdit)
	case p.To != "" && p.To != "first" && p.To != "last":
		return fmt.Errorf("%w: to must be first or last", ErrStepEdit)
	}
	return nil
}

// IDs lists the ids of the steps and of the steps in each loop, in file order.
func (d *StepsDoc) IDs() []string {
	out := make([]string, 0, len(d.seq.Content))
	for _, item := range d.seq.Content {
		out = append(out, idText(mapValue(item, "id")))
		if inner := stepsOf(item); inner != nil {
			for _, n := range inner.Content {
				out = append(out, idText(mapValue(n, "id")))
			}
		}
	}
	return out
}

// find gives the list that has the step id, at the top or in a loop, and the
// position of the step in it. seq is nil for an unknown step.
func (d *StepsDoc) find(id string) (seq *yaml.Node, i int) {
	if _, i, ok := seqGet(d.seq.Content, id); ok {
		return d.seq, i
	}
	for _, item := range d.seq.Content {
		if inner := stepsOf(item); inner != nil {
			if _, i, ok := seqGet(inner.Content, id); ok {
				return inner, i
			}
		}
	}
	return nil, -1
}

// place gives the list and the position where pos puts a step.
func (d *StepsDoc) place(pos StepPos) (seq *yaml.Node, i int, err error) {
	if ref := cmp.Or(pos.After, pos.Before); ref != "" {
		seq, i = d.find(ref)
		if seq == nil {
			return nil, 0, fmt.Errorf("%w: %s", ErrUnknownStep, ref)
		}
		if pos.After != "" {
			i++
		}
		return seq, i, nil
	}
	seq = d.seq
	if pos.In != "" {
		item, _, ok := seqGet(d.seq.Content, pos.In)
		if !ok {
			return nil, 0, fmt.Errorf("%w: %s", ErrUnknownStep, pos.In)
		}
		if parseStep("", 0, item).Type() != StepEach {
			return nil, 0, fmt.Errorf("%w: %s is not a For each step", ErrStepEdit, pos.In)
		}
		if seq = stepsOf(item); seq == nil {
			seq = &yaml.Node{Kind: yaml.SequenceNode}
			if i := mapIndex(item, "steps"); i >= 0 {
				item.Content[i+1] = seq
			} else if _, err := appendKey(item, "steps", seq); err != nil {
				return nil, 0, err
			}
		}
	}
	if pos.To == "first" {
		return seq, 0, nil
	}
	return seq, len(seq.Content), nil
}

// noLoop refuses a loop that goes into the list of another loop.
func (d *StepsDoc) noLoop(st Step, seq *yaml.Node) error {
	if seq != d.seq && st.Type() == StepEach {
		return fmt.Errorf("%w: a For each step cannot be in another one", ErrStepEdit)
	}
	return nil
}

// Add puts one step at pos. A definition with no id gets the id of its
// name, also in the steps of a loop. index is the 1-based position of the new
// step in its list.
func (d *StepsDoc) Add(def map[string]any, pos StepPos) (id string, index int, err error) {
	if err = pos.Validate(); err != nil {
		return "", 0, err
	}
	node, err := valueNode(def)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %v", ErrStepEdit, err)
	}
	if node.Kind != yaml.MappingNode {
		return "", 0, fmt.Errorf("%w: a step is a map of keys such as id and run", ErrStepEdit)
	}
	st := parseStep("", len(d.seq.Content), node)
	taken := d.IDs()
	for _, s := range (Steps{st}).All() {
		if len(s.faults) > 0 {
			return "", 0, fmt.Errorf("%w: %s", ErrStepEdit, faultText(s.faults[0]))
		}
	}
	if err := st.newID(&taken); err != nil {
		return "", 0, err
	}
	for i := range st.Steps {
		if err := st.Steps[i].newID(&taken); err != nil {
			return "", 0, err
		}
	}
	seq, at, err := d.place(pos)
	if err == nil {
		err = d.noLoop(st, seq)
	}
	if err != nil {
		return "", 0, err
	}
	item, err := st.yamlNode()
	if err != nil {
		return "", 0, err
	}
	seq.Content = slices.Insert(seq.Content, at, item)
	return st.ID, at + 1, nil
}

// newID checks the id of a new step, or makes one of its name. taken are the
// ids of the job; the id goes into it.
func (s *Step) newID(taken *[]string) error {
	if s.ID == "" {
		s.ID = NewStepID(s.Name, *taken)
	}
	if !stepIDRe.MatchString(s.ID) {
		return fmt.Errorf("%w: the id must start with a lowercase letter, use lowercase letters, digits, and _ only, and have at most 40 characters", ErrStepEdit)
	}
	if slices.Contains(*taken, s.ID) {
		return fmt.Errorf("%w: %s", ErrStepExists, s.ID)
	}
	*taken = append(*taken, s.ID)
	return nil
}

// Set changes the keys of one step in place. A key is a top-level key of a
// step or a dotted key: retry.<k>, inputs.<name>, or env.<name>. A nil value
// removes the key. It gives the keys whose value changed, in name order.
func (d *StepsDoc) Set(id string, set map[string]any) ([]string, error) {
	seq, i := d.find(id)
	if seq == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownStep, id)
	}
	item := seq.Content[i]
	changed := []string{}
	for _, key := range slices.Sorted(maps.Keys(set)) {
		did, err := setStepKey(item, key, set[key])
		if err != nil {
			return changed, fmt.Errorf("%w: %s: %v", ErrStepEdit, key, err)
		}
		if did {
			changed = append(changed, key)
		}
	}
	return changed, nil
}

// Remove takes one step out of its list.
func (d *StepsDoc) Remove(id string) error {
	seq, i := d.find(id)
	if seq == nil {
		return fmt.Errorf("%w: %s", ErrUnknownStep, id)
	}
	seq.Content = slices.Delete(seq.Content, i, i+1)
	return nil
}

// Move puts an existing step at pos. index is its 1-based position in its list.
func (d *StepsDoc) Move(id string, pos StepPos) (int, error) {
	seq, i := d.find(id)
	if seq == nil {
		return 0, fmt.Errorf("%w: %s", ErrUnknownStep, id)
	}
	if err := pos.Validate(); err != nil {
		return 0, err
	}
	if pos.After == id || pos.Before == id {
		return 0, fmt.Errorf("%w: a step cannot move after or before itself", ErrStepEdit)
	}
	item := seq.Content[i]
	to, at, err := d.place(pos)
	if err == nil {
		err = d.noLoop(parseStep("", 0, item), to)
	}
	if err != nil {
		return 0, err
	}
	seq.Content = slices.Delete(seq.Content, i, i+1)
	if to == seq && at > i {
		at--
	}
	to.Content = slices.Insert(to.Content, at, item)
	return at + 1, nil
}

// Bytes gives the file with the steps block of the doc in place. The bytes
// outside the block are those of the parsed file. An empty list writes
// `steps: []`.
func (d *StepsDoc) Bytes() ([]byte, error) {
	head := "steps:"
	if c := strings.TrimSpace(d.key.LineComment); c != "" {
		if !strings.HasPrefix(c, "#") {
			c = "# " + c
		}
		head += " " + c
	}
	if len(d.seq.Content) == 0 {
		return splice(d.data, d.start, d.end, head+" []\n"), nil
	}
	seq := *d.seq
	seq.Style = 0 // a list that was in braces is written as a block
	tidyFeet(&seq)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	wrap := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "steps"}, &seq}}
	if err := enc.Encode(wrap); err != nil {
		return nil, err
	}
	return splice(d.data, d.start, d.end, head+"\n"+string(buf.Bytes()[len("steps:\n"):])), nil
}

// Apply gives the file after the edit. For patch and file, Steps lists the
// step ids that differ between the two files.
func (e StepEdit) Apply(data []byte) (after []byte, res StepEditResult, err error) {
	switch e.Op {
	case StepOpPatch:
		if after, err = MergePatchBytes(data, e.Patch); err != nil {
			return nil, res, err
		}
		res.Steps = changedSteps(data, after)
		return after, res, nil
	case StepOpFile:
		res.Steps = changedSteps(data, e.Content)
		return bytes.Clone(e.Content), res, nil
	case StepOpAdd, StepOpSet, StepOpRemove, StepOpMove:
	default:
		return nil, res, fmt.Errorf("%w: unknown op %q", ErrStepEdit, e.Op)
	}
	d, err := ParseStepsDoc(data)
	if err != nil {
		return nil, res, err
	}
	res.Step = e.Step
	switch e.Op {
	case StepOpAdd:
		res.Step, res.Index, err = d.Add(e.Definition, e.Pos)
	case StepOpSet:
		res.Changed, err = d.Set(e.Step, e.Set)
	case StepOpRemove:
		_, i := d.find(e.Step)
		res.Index, err = i+1, d.Remove(e.Step)
	case StepOpMove:
		res.Index, err = d.Move(e.Step, e.Pos)
	}
	if err != nil {
		return nil, res, err
	}
	if after, err = d.Bytes(); err != nil {
		return nil, res, err
	}
	res.Steps = []string{}
	if res.Step != "" && (e.Op != StepOpSet || len(res.Changed) > 0) {
		res.Steps = []string{res.Step}
	}
	return after, res, nil
}

// blockRange gives the bytes of a top-level block in fm: from the line of
// its key to the end of its last line. next is the line of the next
// top-level key, or 0 for the end of the front matter. Blank lines and
// comments before next stay out: they belong to the next key.
func blockRange(fm []byte, keyLine, next int) (start, end int) {
	starts := []int{0}
	for i, c := range fm {
		if c == '\n' && i+1 < len(fm) {
			starts = append(starts, i+1)
		}
	}
	starts = append(starts, len(fm))
	start, end = starts[keyLine-1], len(fm)
	if next > 0 {
		end = starts[next-1]
	}
	for i := sort.SearchInts(starts, end); i > keyLine; i-- {
		line := strings.TrimSpace(string(fm[starts[i-1]:end]))
		if line != "" && !strings.HasPrefix(line, "#") {
			break
		}
		end = starts[i-1]
	}
	return start, end
}

// splice puts block in the place of data[start:end].
func splice(data []byte, start, end int, block string) []byte {
	out := append([]byte(nil), data[:start]...)
	out = append(out, block...)
	return append(out, data[end:]...)
}

// tidyFeet keeps each comment after a value in one place. The parser puts
// it on the key, on the value, and on the mapping that holds them; the
// encoder would then write it more than once.
func tidyFeet(n *yaml.Node) {
	for _, c := range n.Content {
		tidyFeet(c)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if v.FootComment == "" {
			v.FootComment = k.FootComment
		}
		k.FootComment = ""
	}
	if n.FootComment != "" && hasFoot(n, n.FootComment) {
		n.FootComment = ""
	}
}

// hasFoot reports whether a node under n carries the foot comment.
func hasFoot(n *yaml.Node, foot string) bool {
	for _, c := range n.Content {
		if c.FootComment == foot || hasFoot(c, foot) {
			return true
		}
	}
	return false
}

// cut shortens s to n bytes.
func cut(s string, n int) string {
	return s[:min(len(s), n)]
}

// seqGet gives the position of the step id in a list of step nodes.
func seqGet(content []*yaml.Node, id string) (*yaml.Node, int, bool) {
	for i, item := range content {
		if idText(mapValue(item, "id")) == id {
			return item, i, true
		}
	}
	return nil, -1, false
}

// stepsOf gives the list of the steps of a loop, or nil.
func stepsOf(item *yaml.Node) *yaml.Node {
	if n := mapValue(item, "steps"); n != nil && n.Kind == yaml.SequenceNode {
		return n
	}
	return nil
}

// setStepKey sets one key of a step mapping and reports whether the value
// changed.
func setStepKey(item *yaml.Node, key string, v any) (bool, error) {
	if key == "id" {
		return false, errors.New("a step id never changes")
	}
	if parent, child, dotted := strings.Cut(key, "."); dotted {
		return setChild(item, parent, child, v)
	}
	if !slices.Contains(stepKeys, key) {
		return false, unknownKey()
	}
	// A nil value only removes the key: the parser need not read it.
	if v != nil {
		if err := checkValue(map[string]any{key: v}); err != nil {
			return false, err
		}
	}
	return putChild(item, key, v)
}

// setChild sets one entry of a map key of a step: retry, inputs, or env.
func setChild(item *yaml.Node, parent, child string, v any) (bool, error) {
	if !slices.Contains([]string{"retry", "inputs", "env"}, parent) {
		return false, unknownKey()
	}
	if err := checkValue(map[string]any{parent: map[string]any{child: v}}); err != nil {
		return false, err
	}
	i := mapIndex(item, parent)
	if i < 0 {
		if v == nil {
			return false, nil
		}
		// A step that sets only the attempts keeps the short form retry: 3.
		if parent == "retry" && child == "attempts" {
			return putChild(item, parent, v)
		}
		val, err := valueNode(map[string]any{child: v})
		if err != nil {
			return false, err
		}
		return appendKey(item, parent, val)
	}
	cur := item.Content[i+1]
	if cur.Kind != yaml.MappingNode {
		if parent != "retry" || cur.Kind != yaml.ScalarNode {
			return false, fmt.Errorf("%s is not a map", parent)
		}
		// retry: 3 is retry.attempts; any other key turns it into a map.
		if child == "attempts" {
			return putScalar(item, i, v)
		}
		cur = &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: "attempts"}, cur}}
		item.Content[i+1] = cur
	}
	did, err := putChild(cur, child, v)
	// The removal of the last child removes the parent.
	if err == nil && v == nil && len(cur.Content) == 0 {
		return removeKey(item, i)
	}
	return did, err
}

// putChild sets one key of a mapping node. A nil value removes the key.
func putChild(m *yaml.Node, key string, v any) (bool, error) {
	i := mapIndex(m, key)
	if i < 0 {
		if v == nil {
			return false, nil
		}
		val, err := valueNode(v)
		if err != nil {
			return false, err
		}
		return appendKey(m, key, val)
	}
	if v == nil {
		return removeKey(m, i)
	}
	return replaceNode(m.Content[i+1], v)
}

// putScalar replaces or removes the scalar value at i of a mapping.
func putScalar(m *yaml.Node, i int, v any) (bool, error) {
	if v == nil {
		return removeKey(m, i)
	}
	return replaceNode(m.Content[i+1], v)
}

// mapIndex gives the position of a key in a mapping, or -1.
func mapIndex(m *yaml.Node, key string) int {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// appendKey adds a key and its value to a mapping. A step mapping keeps
// the order of stepKeys.
func appendKey(m *yaml.Node, key string, val *yaml.Node) (bool, error) {
	pair := []*yaml.Node{{Kind: yaml.ScalarNode, Value: key}, val}
	if order := slices.Index(stepKeys, key); order >= 0 {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if slices.Index(stepKeys, m.Content[i].Value) > order {
				m.Content = slices.Insert(m.Content, i, pair...)
				return true, nil
			}
		}
	}
	m.Content = append(m.Content, pair...)
	return true, nil
}

// removeKey takes a key and its value out of a mapping.
func removeKey(m *yaml.Node, i int) (bool, error) {
	m.Content = slices.Delete(m.Content, i, i+2)
	return true, nil
}

// replaceNode puts a new value in the place of old and keeps its comments.
// It reports whether the value changed.
func replaceNode(old *yaml.Node, v any) (bool, error) {
	fresh, err := valueNode(v)
	if err != nil {
		return false, err
	}
	if reflect.DeepEqual(nodeValue(old), nodeValue(fresh)) {
		return false, nil
	}
	fresh.HeadComment, fresh.LineComment, fresh.FootComment = old.HeadComment, old.LineComment, old.FootComment
	*old = *fresh
	return true, nil
}

// unknownKey is the error of a key that a step does not have.
func unknownKey() error {
	return fmt.Errorf("unknown key; the keys are %s, and retry.attempts, retry.delay, retry.backoff, retry.on_exit, inputs.<name>, env.<name>",
		strings.Join(stepKeys, ", "))
}

// checkValue gives an error when a step cannot hold the key with that kind
// of value.
func checkValue(m map[string]any) error {
	n, err := valueNode(m)
	if err != nil {
		return err
	}
	for _, st := range (Steps{parseStep("", 0, n)}).All() {
		if len(st.faults) > 0 {
			return errors.New(faultText(st.faults[0]))
		}
	}
	return nil
}

// faultText drops the step label of the message of a fault.
func faultText(is Issue) string {
	_, msg, _ := strings.Cut(is.Message, ": ")
	return msg
}

// idText gives the id of a value node.
func idText(n *yaml.Node) string {
	if n != nil && n.Kind == yaml.ScalarNode {
		return n.Value
	}
	return ""
}

// valueNode encodes a Go value as one YAML node.
func valueNode(v any) (*yaml.Node, error) {
	n := &yaml.Node{}
	if err := n.Encode(v); err != nil {
		return nil, err
	}
	if n.Kind == yaml.DocumentNode {
		n = n.Content[0]
	}
	return n, nil
}

// nodeValue decodes one node as a Go value.
func nodeValue(n *yaml.Node) any {
	var v any
	_ = n.Decode(&v)
	return v
}

// nodeText encodes one node as YAML.
func nodeText(n *yaml.Node) string {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	_ = enc.Encode(n)
	return buf.String()
}

// changedSteps lists the ids of the steps whose text or loop differs between
// two files, in the order of the new file. A change in a step of a loop does
// not list the loop. A file that is no step job counts
// as a file with no steps.
func changedSteps(before, after []byte) []string {
	old, new := stepTexts(before), stepTexts(after)
	out := []string{}
	for _, id := range stepOrder(after) {
		if old[id] != new[id] {
			out = append(out, id)
		}
	}
	for _, id := range stepOrder(before) {
		if _, ok := new[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// stepOrder lists the ids of the steps of a file in file order.
func stepOrder(data []byte) []string {
	d, err := ParseStepsDoc(data)
	if err != nil {
		return nil
	}
	return d.IDs()
}

// stepTexts gives the YAML text of each step of a file by id. The text of a
// loop has none of its steps, and the text of a step in a loop starts with
// the id of the loop.
func stepTexts(data []byte) map[string]string {
	out := map[string]string{}
	d, err := ParseStepsDoc(data)
	if err != nil {
		return out
	}
	add := func(loop string, s Step) {
		s.Steps = nil
		if node, err := s.yamlNode(); err == nil {
			out[s.ID] = loop + "\n" + nodeText(node)
		}
	}
	for _, s := range parseSteps("", d.seq) {
		add("", s)
		for _, n := range s.Steps {
			add(s.ID, n)
		}
	}
	return out
}
