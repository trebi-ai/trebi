package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/urfave/cli/v3"
)

// jobStepsReply is GET /v1/jobs/{name}/steps.
type jobStepsReply struct {
	Job    string         `json:"job"`
	Hash   string         `json:"hash"`
	Steps  []job.StepView `json:"steps"`
	Issues job.IssueList  `json:"issues"`
}

// stepSend sends a write to the steps. With --json it gives the reply as the
// daemon sent it, else as a stepWriteReply.
func stepSend(c *cli.Command, client *APIClient, req request.HTTPRequest) (stepWriteReply, map[string]any, error) {
	if c.Bool("json") {
		var raw map[string]any
		return stepWriteReply{}, raw, stepWriteErr(c, client.DoHTTP(req, &raw))
	}
	var out stepWriteReply
	return out, nil, stepWriteErr(c, client.DoHTTP(req, &out))
}

// stepWriteReply is the reply of a write to the steps.
type stepWriteReply struct {
	Job     string        `json:"job"`
	Step    string        `json:"step"`
	Changed []string      `json:"changed"`
	Index   int           `json:"index"`
	Hash    string        `json:"hash"`
	Issues  job.IssueList `json:"issues"`
}

// jobStepSubcommand is `trebi job step`: the steps of a job that runs steps.
func jobStepSubcommand() *cli.Command {
	return &cli.Command{
		Name:  "step",
		Usage: "list and change the steps of a job that runs steps",
		Commands: []*cli.Command{
			{
				Name: "list", Usage: "list the steps of a job", ArgsUsage: "<job>",
				Flags: stepReadFlags(), Action: runJobStepList,
			},
			{
				Name: "show", Usage: "show one step of a job", ArgsUsage: "<job> <step>",
				Flags: stepReadFlags(), Action: runJobStepShow,
			},
			{
				Name: "add", Usage: "add a step to a job", ArgsUsage: "<job> [<id>]",
				// A value, an option and a one-of type can hold a comma.
				DisableSliceFlagSeparator: true,
				Flags:                     stepAddFlags(), Action: runJobStepAdd,
			},
			{
				Name: "set", Usage: "change keys of one step; an empty value or null removes a key", ArgsUsage: "<job> <step> KEY=VALUE…",
				Flags: stepWriteFlags(false), Action: runJobStepSet,
			},
			{
				Name: "remove", Aliases: []string{"rm"}, Usage: "remove a step from a job", ArgsUsage: "<job> <step>",
				Flags: stepWriteFlags(true), Action: runJobStepRemove,
			},
			{
				Name: "move", Usage: "move a step", ArgsUsage: "<job> <step> (--after <step> | --before <step> | --in <step> | --first | --last)",
				Flags: stepMoveFlags(), Action: runJobStepMove,
			},
			{
				Name: "changes", Usage: "list the changes of a job that an agent or the assistant made", ArgsUsage: "<job>",
				Flags: stepChangeFlags(true), Action: runJobStepChanges,
			},
			{
				Name: "keep", Usage: "keep one change of a job", ArgsUsage: "<job> [<change>]",
				Flags: stepChangeFlags(false), Action: runJobStepKeep,
			},
			{
				Name: "undo", Usage: "put the job file back as it was before a change", ArgsUsage: "<job> [<change>]",
				Flags: stepChangeFlags(false), Action: runJobStepUndo,
			},
			{
				Name: "test", Usage: "run one step with the values you give, the values of a past run, or after the steps before it",
				ArgsUsage: "<job> <step>",
				// A typed value can hold a comma, as a list does: each --input is one value.
				DisableSliceFlagSeparator: true,
				Flags:                     stepTestFlags(), Action: runJobStepTest,
			},
			{
				Name: "extract", Usage: "move a Prompt step into a new job of the same agent", ArgsUsage: "<job> <step> --to <name>",
				Flags:  append(stepWriteFlags(false), &cli.StringFlag{Name: "to", Usage: "the short name of the new job"}),
				Action: runJobStepExtract,
			},
		},
	}
}

// stepTestFlags are the flags of a step test.
func stepTestFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringSliceFlag{Name: "input", Usage: "a value of the step: an input name of the step, steps.<id>.<field>, item.<field> in a --for-each step, or an input name of the job, as KEY=VALUE (repeatable)"},
		&cli.StringFlag{Name: "from-run", Usage: "take the steps before this step from this run"},
		&cli.IntFlag{Name: "item", Usage: "the item of --from-run, for a step of a --for-each step; the first by default"},
		&cli.BoolFlag{Name: "run-earlier", Usage: "run the steps before this step first"},
		&cli.BoolFlag{Name: "show", Usage: "print what the step starts with; nothing runs"},
		&cli.BoolFlag{Name: "follow", Aliases: []string{"f"}, Usage: "after the start: print progress until the test ends; the exit code follows runs watch"},
		&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
		&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
	}
}

// stepReadFlags are the flags of the step reads.
func stepReadFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
		&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
	}
}

// stepWriteFlags are the flags of a step write. confirm adds the force flag
// of a destructive write.
func stepWriteFlags(confirm bool) []cli.Flag {
	flags := []cli.Flag{
		&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
		&cli.StringFlag{Name: "note", Usage: "why the step changed"},
		&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		ifMatchFlag(),
	}
	if confirm {
		flags = append(flags, forceFlag("required; removes the step"))
	}
	return flags
}

// stepMoveFlags are the flags of a step move.
func stepMoveFlags() []cli.Flag {
	return append(stepWriteFlags(false),
		&cli.StringFlag{Name: "after", Usage: "put the step after this step"},
		&cli.StringFlag{Name: "before", Usage: "put the step before this step"},
		&cli.BoolFlag{Name: "first", Usage: "put the step first"},
		&cli.BoolFlag{Name: "last", Usage: "put the step last"},
		stepInFlag(),
	)
}

// stepInFlag is the For each step that a step goes into.
func stepInFlag() cli.Flag {
	return &cli.StringFlag{Name: "in", Usage: "put the step into this --for-each step: last, or first with --first"}
}

// stepChangeFlags are the flags of the change commands. status adds the
// filter of the list.
func stepChangeFlags(status bool) []cli.Flag {
	flags := []cli.Flag{&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"}}
	if status {
		flags = append(flags, &cli.StringFlag{Name: "status", Usage: "open (default), kept, undone, or all"})
	}
	return append(flags, &cli.BoolFlag{Name: "json", Usage: "emit JSON"})
}

// stepAddFlags are the flags of a step add.
func stepAddFlags() []cli.Flag {
	return append(stepWriteFlags(false),
		&cli.StringFlag{Name: "name", Usage: "the name that a person reads"},
		&cli.StringFlag{Name: "run", Usage: "the command of a command step"},
		&cli.StringFlag{Name: "check", Usage: "the command of a check step; needs --match. To check a value with no command, give only --match"},
		&cli.StringFlag{Name: "match", Usage: "the check: with --check it reads event.exit, event.stdout, event.stderr, or event.lines; alone it reads the earlier steps, for example 'steps.keep.count > 0'"},
		&cli.StringFlag{Name: "extract", Usage: "read the outputs from what the command wrote"},
		&cli.StringFlag{Name: "prompt", Usage: "the prompt of a prompt step; the agent of the job runs it"},
		&cli.StringFlag{Name: "prompt-file", Usage: "a file of the job folder with the prompt"},
		&cli.StringFlag{Name: "job", Usage: "a job of the workspace that the step starts and waits for"},
		&cli.StringFlag{Name: "ask", Usage: "the question of a step that asks a person and waits; each --input shows with it"},
		&cli.StringSliceFlag{Name: "option", Usage: "an answer to pick from, for --ask; give at least two (repeatable)"},
		&cli.StringFlag{Name: "options-from", Usage: "the list of an earlier step with the options of --ask: steps.<id>.<list>"},
		&cli.StringFlag{Name: "items", Usage: "the list of an earlier step: the person approves or rejects each item of --ask"},
		&cli.StringFlag{Name: "label", Usage: "the name of an item of --items or --for-each, for example '{{ item.title }}'"},
		&cli.StringFlag{Name: "for-each", Usage: "the list of an earlier step, or run.events: run --steps for each item, one after the other"},
		&cli.StringFlag{Name: "steps", Usage: "the steps of --for-each as a JSON list; they can read item.<field>. Add more with --in"},
		&cli.IntFlag{Name: "max", Usage: "the most items of --for-each that one run takes, 1 to 500; 50 by default"},
		&cli.StringFlag{Name: "on-item-fail", Usage: "continue (default) or stop: what --for-each does when an item fails"},
		&cli.StringSliceFlag{Name: "field", Usage: "a text that the person can change, name or name=label: of each item of --items, or the --input with this name (repeatable)"},
		&cli.StringSliceFlag{Name: "long-field", Usage: "a --field with more than one line, name or name=label (repeatable)"},
		&cli.StringFlag{Name: "answer", Usage: "text: the person types the answer to --ask; the default is approve or reject"},
		&cli.StringFlag{Name: "no-answer", Usage: "stop (default) or reject: what the step does when no answer comes in time"},
		&cli.StringFlag{Name: "while-waiting", Usage: "hold (default) or release: release lets the next runs of the job start while --ask waits"},
		&cli.StringFlag{Name: "connection", Usage: "the connection of a step that does an action, or email, or notify (the people of the job), or records (the tables of the job); needs --action"},
		&cli.StringFlag{Name: "action", Usage: "the action of --connection: an operation of the connection, a tool of its MCP server, or send; for records: keep_new, find, or save"},
		&cli.StringFlag{Name: "harness", Usage: "the agent tool of a prompt step"},
		&cli.StringFlag{Name: "model", Usage: "the model of a prompt step"},
		&cli.StringSliceFlag{Name: "input", Usage: "step input, name=reference or name=value; with --connection also a JSON list or map (repeatable)"},
		&cli.StringSliceFlag{Name: "output", Usage: "step output, name=type; types: string, number, integer, boolean, list, line, text, one-of:a,b,c (repeatable)"},
		&cli.StringFlag{Name: "required", Usage: "the outputs that must have a value, comma-separated"},
		&cli.IntFlag{Name: "retry", Usage: "the number of tries of the step, 1 to 10"},
		&cli.StringFlag{Name: "retry-delay", Usage: "the time between two tries, for example 30s"},
		&cli.Float64Flag{Name: "retry-backoff", Usage: "each next wait is this times longer"},
		&cli.StringFlag{Name: "retry-on-exit", Usage: "retry only these exit codes, comma-separated"},
		&cli.StringFlag{Name: "allow-exit", Usage: "the exit codes that count as success, comma-separated"},
		&cli.StringFlag{Name: "timeout", Usage: "the time limit of the step, for example 20m; the longest wait of --ask, 24h by default"},
		&cli.StringFlag{Name: "if", Usage: "a condition that reads the steps before it"},
		&cli.StringFlag{Name: "on-fail", Usage: "stop, continue, or agent"},
		&cli.StringFlag{Name: "repairs", Usage: "an earlier step with --on-fail continue: this step runs only when that step fails, and gives the same outputs"},
		&cli.StringFlag{Name: "cwd", Usage: "the folder of the command"},
		&cli.StringSliceFlag{Name: "env", Usage: "an environment value of the command, NAME=value (repeatable)"},
		&cli.StringFlag{Name: "after", Usage: "put the step after this step"},
		&cli.StringFlag{Name: "before", Usage: "put the step before this step"},
		&cli.BoolFlag{Name: "first", Usage: "put the step first"},
		stepInFlag(),
	)
}

// stepOpts reads the guards of a step write from the flags.
func stepOpts(c *cli.Command) request.StepWriteOpts {
	return request.StepWriteOpts{IfMatch: c.String("if-match"), Note: c.String("note")}
}

// stepDone prints the result of a step write: text, or the reply as JSON.
func stepDone(c *cli.Command, out stepWriteReply, raw map[string]any, text string) error {
	if raw != nil {
		return encodeJSON(c, raw)
	}
	fmt.Fprintln(outWriter(c), text)
	return issueNotes(c, out.Issues)
}

func runJobStepList(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job step list <job>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildJobStepsListPath(name, workspaceFlag(c))
	if c.Bool("json") {
		var raw map[string]any
		if err := client.GetJSON(path, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var body jobStepsReply
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	tbl := newTable(outWriter(c), []string{"#", "ID", "Type", "Name", "Rules"})
	var add func(prefix string, steps []job.StepView)
	add = func(prefix string, steps []job.StepView) {
		for _, s := range steps {
			num := prefix + strconv.Itoa(s.Index)
			tbl.AppendRow(table.Row{num, s.ID, dash(string(s.Type)), dash(s.Name), dash(s.Rules)})
			add(num+".", s.Steps)
		}
	}
	add("", body.Steps)
	renderTable(tbl)
	return nil
}

// runJobStepShow shows one step: each key that is set, then the steps that
// read a value of it.
func runJobStepShow(_ context.Context, c *cli.Command) error {
	name, step := c.Args().Get(0), c.Args().Get(1)
	if name == "" || step == "" {
		return fmt.Errorf("usage: trebi job step show <job> <step>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildJobStepGetPath(name, workspaceFlag(c), step)
	if c.Bool("json") {
		var raw map[string]any
		if err := client.GetJSON(path, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var s job.StepView
	if err := client.GetJSON(path, &s); err != nil {
		return err
	}
	w := outWriter(c)
	for _, line := range stepShowLines(s) {
		fmt.Fprintf(w, "%s: %s\n", line[0], line[1])
	}
	if uses := stepUsedBy(s); uses != "" {
		fmt.Fprintf(w, "Used by: %s\n", uses)
	}
	return nil
}

// stepShowLines gives each key of the step that is set, with its value.
func stepShowLines(s job.StepView) [][2]string {
	lines := [][2]string{
		{"id", s.ID}, {"index", strconv.Itoa(s.Index)}, {"name", s.Name}, {"type", string(s.Type)}, {"run", s.Run},
		{"match", s.Match}, {"extract", s.Extract}, {"prompt", s.Prompt}, {"prompt_file", s.PromptFile}, {"job", s.Job},
		{"job_agent", s.JobAgent}, {"ask", s.Ask}, {"items", s.Items}, {"for_each", s.ForEach}, {"label", s.Label}, {"max", itemsMax(s)}, {"on_item_fail", string(s.OnItemFail)}, {"steps", strings.Join(stepNames(s.Steps), ", ")}, {"fields", jsonText(s.Fields)}, {"options", jsonText(s.Options)}, {"options_from", s.OptionsFrom},
		{"answer", s.Answer}, {"no_answer", string(s.NoAnswer)}, {"while_waiting", string(s.WhileWaiting)}, {"connection", s.Connection}, {"action", s.Action}, {"harness", s.Harness}, {"model", s.Model}, {"timeout", s.Timeout},
		{"on_fail", string(s.OnFail)}, {"if", s.If}, {"repairs", s.Repairs}, {"rules", s.Rules},
	}
	in := [2]string{"inputs", jsonText(s.Inputs)}
	if s.Type == job.StepAction {
		in = [2]string{"input_values", jsonText(s.InputValues)}
	}
	lines = append(lines, [][2]string{in, {"outputs", jsonText(s.Outputs)}, {"retry", jsonText(s.Retry)}}...)
	out := lines[:0]
	for _, line := range lines {
		// stop is the default of on_fail and no_answer, and hold is the default
		// of while_waiting; an empty block is not set.
		if line[1] != "" && line[1] != "stop" && line != [2]string{"while_waiting", "hold"} && line[1] != "{}" && line[1] != "[]" && line[1] != "null" {
			out = append(out, line)
		}
	}
	return out
}

// itemsMax is the most items of a For each step, or "".
func itemsMax(s job.StepView) string {
	if s.Max == 0 {
		return ""
	}
	return strconv.Itoa(s.Max)
}

// stepNames lists the ids of the steps.
func stepNames(steps []job.StepView) []string {
	ids := make([]string, len(steps))
	for i, s := range steps {
		ids[i] = s.ID
	}
	return ids
}

// stepUsedBy lists the steps that read a value of the step, with the fields.
func stepUsedBy(s job.StepView) string {
	uses := make([]string, len(s.UsedBy))
	for i, u := range s.UsedBy {
		uses[i] = u.Step + " (" + strings.Join(u.Fields, ", ") + ")"
	}
	return strings.Join(uses, ", ")
}

// jsonText writes a value as JSON, or "" for nil.
func jsonText(v any) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// runJobStepAdd adds a step to a job.
func runJobStepAdd(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job step add <job> [<id>]")
	}
	def, err := stepDefinition(c)
	if err != nil {
		return err
	}
	pos, err := stepPos(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	out, raw, err := stepSend(c, client, request.BuildJobStepAdd(name, workspaceFlag(c), def, pos, stepOpts(c)))
	if err != nil {
		return err
	}
	if raw != nil {
		return encodeJSON(c, raw)
	}
	var steps jobStepsReply
	if err := client.GetJSON(request.BuildJobStepsListPath(name, workspaceFlag(c)), &steps); err != nil {
		return err
	}
	list, in := steps.Steps, ""
	for _, s := range steps.Steps {
		if slices.Contains(stepNames(s.Steps), out.Step) {
			list, in = s.Steps, " of step "+s.ID
		}
	}
	fmt.Fprintf(outWriter(c), "Added step %s (%d of %d%s).\n", out.Step, out.Index, len(list), in)
	outputs := sortedKeys(def["outputs"])
	if def["ask"] != nil || def["for_each"] != nil || def["connection"] == job.RecordsConnector {
		st := job.Step{Ask: c.String("ask"), ForEach: c.String("for-each"), Items: c.String("items"), Fields: askFields(c), Connection: c.String("connection"), Action: c.String("action")}
		for _, out := range st.Gives() {
			outputs = append(outputs, out.Name)
		}
	}
	if len(outputs) > 0 {
		fmt.Fprintf(outWriter(c), "Outputs: %s.\n", strings.Join(outputs, ", "))
	}
	return issueNotes(c, out.Issues)
}

// stepPos reads the position flags of a step add or move.
func stepPos(c *cli.Command) (request.StepPos, error) {
	pos := request.StepPos{After: c.String("after"), Before: c.String("before"), In: c.String("in")}
	switch {
	case c.Bool("first"):
		pos.To = "first"
	case c.Bool("last"):
		pos.To = "last"
	}
	return pos, job.StepPos(pos).Validate()
}

// stepDefinition reads the flags of a step add into the definition object.
func stepDefinition(c *cli.Command) (map[string]any, error) {
	def := map[string]any{}
	if id := c.Args().Get(1); id != "" {
		def["id"] = id
	}
	for flag, key := range map[string]string{
		"name": "name", "run": "run", "match": "match", "extract": "extract", "prompt": "prompt",
		"prompt-file": "prompt_file", "job": "job", "harness": "harness", "model": "model", "timeout": "timeout",
		"if": "if", "on-fail": "on_fail", "cwd": "cwd", "ask": "ask", "answer": "answer", "no-answer": "no_answer",
		"items": "items", "label": "label", "options-from": "options", "while-waiting": "while_waiting",
		"connection": "connection", "action": "action", "repairs": "repairs", "for-each": "for_each", "on-item-fail": "on_item_fail",
	} {
		if v := c.String(flag); v != "" {
			def[key] = v
		}
	}
	if c.IsSet("max") {
		def["max"] = c.Int("max")
	}
	if text := c.String("steps"); text != "" {
		var steps []any
		if err := json.Unmarshal([]byte(text), &steps); err != nil {
			return nil, fmt.Errorf("--steps: want a JSON list of steps: %w", err)
		}
		def["steps"] = steps
	}
	if check := c.String("check"); check != "" {
		if def["match"] == nil {
			return nil, fmt.Errorf("--check needs --match: the condition that must be true")
		}
		def["run"] = check
	}
	for key, flag := range map[string]string{"inputs": "input", "env": "env"} {
		kv, err := parseKeyValues(c.StringSlice(flag))
		if err != nil {
			return nil, err
		}
		if len(kv) > 0 {
			def[key] = kv
		}
	}
	if in, ok := def["inputs"].(map[string]string); ok && def["connection"] != nil {
		values := make(map[string]any, len(in))
		for k, v := range in {
			values[k] = v
			if strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{") {
				values[k] = request.StepSetValue(k, v)
			}
		}
		def["inputs"] = values
	}
	outputs, err := stepOutputs(c)
	if err != nil {
		return nil, err
	}
	if len(outputs) > 0 {
		def["outputs"] = outputs
	}
	if options := c.StringSlice("option"); len(options) > 0 {
		if def["options"] != nil {
			return nil, fmt.Errorf("give --option or --options-from, not the two")
		}
		def["options"] = options
	}
	if fields := askFields(c); len(fields) > 0 {
		def["fields"] = fields
	}
	if v := c.String("allow-exit"); v != "" {
		if def["allow_exit"], err = exitCodes(v, "--allow-exit"); err != nil {
			return nil, err
		}
	}
	retry, err := stepRetry(c)
	if err != nil {
		return nil, err
	}
	if retry != nil {
		def["retry"] = retry
	}
	return def, nil
}

// askFields reads the --field and the --long-field flags.
func askFields(c *cli.Command) []job.AskField {
	var out []job.AskField
	for _, flag := range []string{"field", "long-field"} {
		for _, v := range c.StringSlice(flag) {
			name, label, _ := strings.Cut(v, "=")
			out = append(out, job.AskField{Name: strings.TrimSpace(name), Label: strings.TrimSpace(label), Multiline: flag == "long-field"})
		}
	}
	return out
}

// stepOutputs reads the --output flags, with the required names.
func stepOutputs(c *cli.Command) (map[string]any, error) {
	outs := map[string]any{}
	for _, spec := range c.StringSlice("output") {
		name, _, _ := strings.Cut(spec, "=")
		out, err := request.ParseStepOutput(spec)
		if err != nil {
			return nil, err
		}
		outs[strings.TrimSpace(name)] = out
	}
	for _, name := range strings.Split(c.String("required"), ",") {
		out, ok := outs[strings.TrimSpace(name)].(map[string]any)
		if name = strings.TrimSpace(name); name != "" && !ok {
			return nil, fmt.Errorf("--required names %q, which is not an --output", name)
		}
		if ok {
			out["required"] = true
		}
	}
	return outs, nil
}

// sortedKeys lists the keys of a map in order. A nil map gives nil.
func sortedKeys(m any) []string {
	v, _ := m.(map[string]any)
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// exitCodes reads a comma-separated list of whole numbers. flag names the
// flag in the error.
func exitCodes(v, flag string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(v, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("%s %q: want whole numbers, comma-separated", flag, v)
		}
		out = append(out, n)
	}
	return out, nil
}

// stepRetry reads the retry flags: one number when only the attempts are
// set, else a map.
func stepRetry(c *cli.Command) (any, error) {
	attempts, delay, backoff, onExit := c.Int("retry"), c.String("retry-delay"), c.Float64("retry-backoff"), c.String("retry-on-exit")
	retry := map[string]any{}
	if c.IsSet("retry") {
		if attempts < 1 || attempts > 10 {
			return nil, fmt.Errorf("--retry must be a number from 1 to 10")
		}
		retry["attempts"] = attempts
	}
	if delay != "" {
		retry["delay"] = delay
	}
	if backoff != 0 {
		retry["backoff"] = backoff
	}
	if onExit != "" {
		codes, err := exitCodes(onExit, "--retry-on-exit")
		if err != nil {
			return nil, err
		}
		retry["on_exit"] = codes
	}
	if _, ok := retry["attempts"]; ok && len(retry) == 1 {
		return attempts, nil
	}
	if len(retry) == 0 {
		return nil, nil
	}
	return retry, nil
}

// runJobStepSet changes keys of one step.
func runJobStepSet(_ context.Context, c *cli.Command) error {
	name, step := c.Args().Get(0), c.Args().Get(1)
	if name == "" || step == "" || c.NArg() < 3 {
		return fmt.Errorf("usage: trebi job step set <job> <step> KEY=VALUE…")
	}
	fields, err := parseKeyValues(c.Args().Slice()[2:])
	if err != nil {
		return err
	}
	set := make(map[string]any, len(fields))
	for k, v := range fields {
		set[k] = request.StepSetValue(k, v)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	out, raw, err := stepSend(c, client, request.BuildJobStepSet(name, workspaceFlag(c), step, set, stepOpts(c)))
	if err != nil {
		return err
	}
	if len(out.Changed) == 0 {
		return stepDone(c, out, raw, "No change to step "+step+".")
	}
	return stepDone(c, out, raw, "Changed "+strings.Join(out.Changed, ", ")+" of step "+step+".")
}

// runJobStepRemove removes a step.
func runJobStepRemove(_ context.Context, c *cli.Command) error {
	name, step := c.Args().Get(0), c.Args().Get(1)
	if name == "" || step == "" {
		return fmt.Errorf("usage: trebi job step remove <job> <step>")
	}
	confirm, err := confirmed(c, "removes step "+step+" from job "+name)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	out, raw, err := stepSend(c, client, request.BuildJobStepRemove(name, workspaceFlag(c), step, confirm, stepOpts(c)))
	if err != nil {
		return err
	}
	return stepDone(c, out, raw, "Removed step "+step+" from job "+name+".")
}

// runJobStepMove moves a step.
func runJobStepMove(_ context.Context, c *cli.Command) error {
	name, step := c.Args().Get(0), c.Args().Get(1)
	if name == "" || step == "" {
		return fmt.Errorf("usage: trebi job step move <job> <step> (--after <step> | --before <step> | --in <step> | --first | --last)")
	}
	pos, err := stepPos(c)
	if err != nil || pos == (request.StepPos{}) {
		return fmt.Errorf("give one of --after, --before, --first, or --last")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	out, raw, err := stepSend(c, client, request.BuildJobStepMove(name, workspaceFlag(c), step, pos, stepOpts(c)))
	if err != nil {
		return err
	}
	return stepDone(c, out, raw, "Moved step "+step+" to position "+strconv.Itoa(out.Index)+".")
}

// runJobStepExtract moves a Prompt step into a new job of the same agent.
func runJobStepExtract(_ context.Context, c *cli.Command) error {
	name, step, to := c.Args().Get(0), c.Args().Get(1), c.String("to")
	if name == "" || step == "" {
		return fmt.Errorf("usage: trebi job step extract <job> <step> --to <name>")
	}
	if to == "" {
		return fmt.Errorf("--to is required: give the short name of the new job")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	req := request.BuildJobStepExtract(name, step, to, c.String("note"), c.String("if-match"), workspaceFlag(c))
	if c.Bool("json") {
		var raw map[string]any
		if err := stepWriteErr(c, client.DoHTTP(req, &raw)); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var out struct {
		Warnings []string `json:"warnings"`
	}
	if err := stepWriteErr(c, client.DoHTTP(req, &out)); err != nil {
		return err
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Made job %s from step %s. Step %s now runs it.\n", to, step, step)
	for _, warning := range out.Warnings {
		fmt.Fprintln(w, warning)
	}
	return nil
}

// runJobStepChanges lists the changes of a job, newest first. Check is the
// result of the first run after the change.
func runJobStepChanges(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job step changes <job>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildJobChangesPath(name, workspaceFlag(c), c.String("status"), "", 0)
	if c.Bool("json") {
		var raw map[string]any
		if err := client.GetJSON(path, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var body struct {
		Changes []jobchanges.Change `json:"changes"`
	}
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	tbl := newTable(outWriter(c), []string{"ID", "When", "Who", "Steps", "Status", "Check"})
	for _, ch := range body.Changes {
		tbl.AppendRow(table.Row{ch.ID, ch.CreatedAt.Local().Format("2006-01-02 15:04"), dash(ch.Author.Name),
			dash(strings.Join(ch.StepIDs, " ")), ch.Status, checkText(ch.CheckRun)})
	}
	renderTable(tbl)
	return nil
}

// checkText is the Check column of the changes table: the result of the check
// run of a change.
func checkText(cr *jobchanges.CheckRun) string {
	if cr == nil {
		return "– no run yet"
	}
	switch runs.Status(cr.Status) {
	case runs.StatusComplete:
		return "✓ Complete"
	case runs.StatusFailed:
		return "✕ Failed"
	}
	return cr.Status
}

// runJobStepKeep keeps one change of a job. The change is the argument, or
// the newest open one.
func runJobStepKeep(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job step keep <job> [<change>]")
	}
	return show(c, request.BuildJobChangeKeep(name, workspaceFlag(c), c.Args().Get(1)), func(w io.Writer, ch jobchanges.Change) error {
		fmt.Fprintf(w, "Kept change %s of %s.\n", ch.ID, name)
		return nil
	})
}

// runJobStepUndo puts the job file back as it was before one change. The
// change is the argument, or the newest open one.
func runJobStepUndo(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job step undo <job> [<change>]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Change jobchanges.Change `json:"change"`
		Hash   string            `json:"hash"`
	}
	if err := client.DoHTTP(request.BuildJobChangeUndo(name, workspaceFlag(c), c.Args().Get(1)), &body); err != nil {
		return undoErr(err)
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	if len(body.Change.StepIDs) > 0 {
		fmt.Fprintf(outWriter(c), "Undid change %s. Steps %s are back as they were.\n", body.Change.ID, strings.Join(body.Change.StepIDs, ", "))
	} else {
		fmt.Fprintf(outWriter(c), "Undid change %s of %s.\n", body.Change.ID, name)
	}
	return nil
}

// undoErr turns the 409 of a blocked undo into one line that names the
// changes to undo first.
func undoErr(err error) error {
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusConflict {
		return err
	}
	var body struct {
		Error struct {
			Details struct {
				BlockedBy []string `json:"blocked_by"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(se.Body, &body) != nil || len(body.Error.Details.BlockedBy) == 0 {
		return err
	}
	return fmt.Errorf("the job changed after this change; undo these first: %s", strings.Join(body.Error.Details.BlockedBy, ", "))
}

// stepPreviewReply is the show reply of a step test.
type stepPreviewReply struct {
	Step       string          `json:"step"`
	Type       string          `json:"type"`
	Command    string          `json:"command"`
	Stdin      json.RawMessage `json:"stdin"`
	Prompt     string          `json:"prompt"`
	Job        string          `json:"job"`
	Env        []string        `json:"env"`
	WorkingDir string          `json:"working_dir"`
	If         string          `json:"if"`
	IfResult   *bool           `json:"if_result"`
	Missing    []string        `json:"missing"`

	Connection  string         `json:"connection"`
	Action      string         `json:"action"`
	ActionLabel string         `json:"action_label"`
	ReadOnly    bool           `json:"readonly"`
	State       string         `json:"state"`
	Inputs      map[string]any `json:"inputs"`
}

// runJobStepTest tests one saved step of a job. A test runs the step for
// real; show prints what the step starts with and runs nothing.
func runJobStepTest(ctx context.Context, c *cli.Command) error {
	name, step := c.Args().Get(0), c.Args().Get(1)
	if name == "" || step == "" {
		return fmt.Errorf("usage: trebi job step test <job> <step> [--input KEY=VALUE]…")
	}
	if c.String("from-run") != "" && c.Bool("run-earlier") {
		return fmt.Errorf("give --from-run or --run-earlier, not both")
	}
	kv, err := parseKeyValues(c.StringSlice("input"))
	if err != nil {
		return err
	}
	inputs := make(map[string]any, len(kv))
	for k, v := range kv {
		inputs[k] = request.StepSetValue(k, v)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	t := request.StepTest{Inputs: inputs, FromRun: c.String("from-run"), Item: c.Int("item"), RunEarlier: c.Bool("run-earlier"), Show: c.Bool("show")}
	req := request.BuildJobStepTest(name, workspaceFlag(c), step, t)
	if t.Show {
		return stepTestPreview(c, client, req)
	}
	var out map[string]any
	if err := client.DoHTTP(req, &out); err != nil {
		return stepTestRefused(c, err)
	}
	if c.Bool("json") && !c.Bool("follow") {
		return encodeJSON(c, out)
	}
	run, _ := out["run"].(map[string]any)
	runID := mapStr(run, "id")
	if !c.Bool("json") {
		fmt.Fprintf(outWriter(c), "Started test %s of step %s.\n", runID, step)
		t.Show = true
		var v stepPreviewReply // only a note: the test runs with no preview too
		if err := client.DoHTTP(request.BuildJobStepTest(name, workspaceFlag(c), step, t), &v); err == nil && v.Action != "" && !v.ReadOnly {
			fmt.Fprintf(outWriter(c), "It does the action for real: %s on %s.\n", cmp.Or(v.ActionLabel, v.Action), v.Connection)
		}
	}
	if c.Bool("follow") && runID != "" {
		w := &runWatch{client: client, out: outWriter(c), json: c.Bool("json")}
		return w.watch(ctx, runID)
	}
	return nil
}

// stepTestPreview prints what the step starts with: as text, or as the
// reply of the daemon with --json.
func stepTestPreview(c *cli.Command, client *APIClient, req request.HTTPRequest) error {
	if c.Bool("json") {
		var raw map[string]any
		if err := client.DoHTTP(req, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var v stepPreviewReply
	if err := client.DoHTTP(req, &v); err != nil {
		return stepTestRefused(c, err)
	}
	stepTestShow(c, v)
	stepTestMissing(c, v.Missing)
	return nil
}

// stepTestShow prints what the step starts with.
func stepTestShow(c *cli.Command, v stepPreviewReply) {
	w := outWriter(c)
	fmt.Fprintf(w, "step %s (%s)\n", v.Step, v.Type)
	for _, line := range [][2]string{{"command", v.Command}, {"prompt", v.Prompt}, {"job", v.Job}} {
		if line[1] != "" {
			fmt.Fprintf(w, "%s %s\n", line[0], line[1])
		}
	}
	switch {
	case v.Action != "":
		fmt.Fprintf(w, "connection %s\naction %s %s\ninputs %s\n", v.Connection, v.Action, actionNote(v), jsonText(v.Inputs))
	case len(v.Stdin) != 0 && string(v.Stdin) != "null":
		fmt.Fprintf(w, "stdin %s\n", v.Stdin)
	}
	if len(v.Env) > 0 {
		fmt.Fprintf(w, "env %s\n", strings.Join(v.Env, " "))
	}
	if v.WorkingDir != "" {
		fmt.Fprintf(w, "working dir %s\n", v.WorkingDir)
	}
	if v.If != "" {
		result := "not known, a value is missing"
		if v.IfResult != nil {
			result = strconv.FormatBool(*v.IfResult)
		}
		fmt.Fprintf(w, "if %s → %s\n", v.If, result)
	}
	fmt.Fprintln(w, "(--show: nothing runs)")
}

// actionNote says what a call of the action of a step does.
func actionNote(v stepPreviewReply) string {
	note := "changes data"
	switch {
	case v.State == "":
		return "(not found)"
	case v.ReadOnly:
		note = "only reads"
	}
	return "(" + note + ", " + v.State + ")"
}

// stepTestRefused turns the refusal of a test that lacks a value into the
// hint of the command and exit 1. Each other error stays as it is.
func stepTestRefused(c *cli.Command, err error) error {
	se, ok := err.(*StatusError)
	if !ok {
		return err
	}
	var body struct {
		Error struct {
			Details struct {
				Missing []string `json:"missing"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(se.Body, &body) != nil || len(body.Error.Details.Missing) == 0 {
		return err
	}
	stepTestMissing(c, body.Error.Details.Missing)
	return cli.Exit("", 1)
}

// stepTestMissing prints the values that the step needs and that no source
// gives.
func stepTestMissing(c *cli.Command, missing []string) {
	if len(missing) == 0 {
		return
	}
	fmt.Fprintf(errWriter(c), "Missing: %s. Use --input, --from-run or --run-earlier.\n", strings.Join(missing, ", "))
}

// issueNotes prints each warning issue of a write of a job file.
func issueNotes(c *cli.Command, issues job.IssueList) error {
	for _, is := range issues {
		if is.Severity != job.SeverityError {
			fmt.Fprintf(errWriter(c), "warning: %s\n", issueText(is))
		}
	}
	return nil
}

// issueText is one issue as "path: message".
func issueText(is job.Issue) string {
	if is.Path == "" {
		return is.Message
	}
	return is.Path + ": " + is.Message
}

// stepWriteErr turns a refused step write into one error line for each
// error issue of its details.
func stepWriteErr(c *cli.Command, err error) error {
	se, ok := err.(*StatusError)
	if !ok || se.Code != http.StatusBadRequest {
		return err
	}
	var body struct {
		Error struct {
			Details struct {
				Issues job.IssueList `json:"issues"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(se.Body, &body) != nil || len(body.Error.Details.Issues) == 0 {
		return err
	}
	w := errWriter(c)
	for _, is := range body.Error.Details.Issues {
		if is.Severity == job.SeverityError {
			fmt.Fprintln(w, "error: "+issueText(is))
		}
	}
	return cli.Exit("", 1)
}
