package job_test

import (
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

// TestCommandRender: each form of a {{ }} part gives the literal value when
// the rendered command runs, whatever quotes and special characters the value
// holds.
func TestCommandRender(t *testing.T) {
	t.Parallel()
	const value = "he'llo \"q\" $(id) `id`\nnext line"
	v := job.CommandValues{
		Inputs: map[string]string{"x": value},
		Steps:  map[string]map[string]any{"a": {"n": int64(3)}},
		Run:    map[string]string{"id": "r1"},
		Item:   map[string]any{"org": value},
	}
	cases := []struct {
		name, cmd, want string
	}{
		{"bare", "printf %s {{ inputs.x }}", value},
		{"in double quotes", `printf %s "{{ inputs.x }}"`, value},
		{"glued to text", "printf %s pre-{{ inputs.x }}-post", "pre-" + value + "-post"},
		{"glued in double quotes", `printf %s "pre-{{ inputs.x }}-post"`, "pre-" + value + "-post"},
		{"two parts", "printf %s {{ inputs.x }}{{ inputs.x }}", value + value},
		{"an output of a step", "printf %s {{ steps.a.n }}", "3"},
		{"a value of the run", "printf %s {{ run.id }}", "r1"},
		{"a field of the item", "printf %s {{ item.org }}", value},
		{"an empty input", "printf [%s] {{ inputs.none }}", "[]"},
		{"no part", "printf %s plain", "plain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := job.Command(tc.cmd).Render(v)
			if err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("sh", "-c", got.Script).Output()
			if err != nil || string(out) != tc.want {
				t.Fatalf("sh -c %q gave %q (err %v), want %q", got.Script, out, err, tc.want)
			}
			if got.Env == nil || got.SecretEnv == nil || len(got.Env) > 0 {
				t.Fatalf("env of a command with no secret: %v %v", got.Env, got.SecretEnv)
			}
		})
	}
	bare, _ := job.Command("printf %s {{ inputs.x }}").Render(v)
	if !strings.HasPrefix(bare.Script, "printf %s 'he'\\''llo") {
		t.Fatalf("a bare value is not in single quotes: %q", bare.Script)
	}
	if _, err := job.Command(`'echo {{ inputs.x }}'`).Render(v); !errors.Is(err, job.ErrCommandQuote) {
		t.Fatalf("a part in single quotes: err = %v, want ErrCommandQuote", err)
	}
}

// TestCommandRenderSecret: a secret is the env key that holds it, in both
// quote contexts. The env holds the reference and the name, and the script
// holds no reference and no value.
func TestCommandRenderSecret(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, cmd, secret, key, want string
	}{
		{"bare", "echo {{ secrets.db-pass }}", "db-pass", "TREBI_SECRET_DB_PASS", `echo "${TREBI_SECRET_DB_PASS}"`},
		{"in double quotes", `curl -H "auth: {{ secrets.db-pass }}" x`, "db-pass", "TREBI_SECRET_DB_PASS", `curl -H "auth: ${TREBI_SECRET_DB_PASS}" x`},
		{"a name with a dot", "echo {{ secrets.a.b }}", "a.b", "TREBI_SECRET_A_B", `echo "${TREBI_SECRET_A_B}"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := job.Command(tc.cmd).Render(job.CommandValues{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Script != tc.want {
				t.Fatalf("script = %q, want %q", got.Script, tc.want)
			}
			if strings.Contains(got.Script, "secret:") {
				t.Fatalf("the script holds a secret reference: %q", got.Script)
			}
			if !reflect.DeepEqual(got.Env, map[string]string{tc.key: "secret:" + tc.secret}) || !reflect.DeepEqual(got.SecretEnv, map[string]string{tc.key: tc.secret}) {
				t.Fatalf("env = %v, secret env = %v, want the reference and the name of %s under %s", got.Env, got.SecretEnv, tc.secret, tc.key)
			}
		})
	}
}

// TestCommandRenderMissing: a value that is not there stops the render, and
// the error names the reference.
func TestCommandRenderMissing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, cmd, ref string
		v              job.CommandValues
	}{
		{"no step", "echo {{ steps.a.x }}", "steps.a.x", job.CommandValues{}},
		{"a step without the field", "echo {{ steps.a.x }}", "steps.a.x", job.CommandValues{Steps: map[string]map[string]any{"a": {"y": int64(1)}}}},
		{"a nil value", "echo {{ steps.a.x }}", "steps.a.x", job.CommandValues{Steps: map[string]map[string]any{"a": {"x": nil}}}},
		{"no item", "echo {{ item }}", "item", job.CommandValues{}},
		{"an item without the field", "echo {{ item.x }}", "item.x", job.CommandValues{Item: map[string]any{"y": 1}}},
		{"a field of a plain item", "echo {{ item.x }}", "item.x", job.CommandValues{Item: "Acme"}},
		{"an unknown scope", "echo {{ foo.x }}", "foo.x", job.CommandValues{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := job.Command(tc.cmd).Render(tc.v)
			if !errors.Is(err, job.ErrCommandRef) || !strings.Contains(err.Error(), tc.ref) {
				t.Fatalf("err = %v, want ErrCommandRef that names %s", err, tc.ref)
			}
			if got.Script != "" {
				t.Fatalf("a command that does not render gave a script: %q", got.Script)
			}
		})
	}
}

func TestCommandRefs(t *testing.T) {
	t.Parallel()
	const quoteFault = "step_quote/single quotes stop the value; remove the quotes, Trebi quotes the value"
	const unknownFault = "{{ foo.x }} is not a value that a step can read; use inputs.<name>, steps.<id>.<field>, run.<key>, item.<field>, or secrets.<name>"
	cases := []struct {
		name   string
		text   string
		want   []job.CommandRef
		faults []string // code/message
	}{
		{"bare", "echo {{ inputs.x }}", []job.CommandRef{{Scope: "inputs", Path: "x", Start: 5, End: 19, Quote: job.QuoteNone}}, nil},
		{"double quotes", `"x {{ inputs.x }}"`, []job.CommandRef{{Scope: "inputs", Path: "x", Start: 3, End: 17, Quote: job.QuoteDouble}}, nil},
		{"single quotes", `'{{ inputs.x }}'`, []job.CommandRef{{Scope: "inputs", Path: "x", Start: 1, End: 15, Quote: job.QuoteSingle}}, []string{quoteFault}},
		{"escaped quote", `\'{{ inputs.x }}`, []job.CommandRef{{Scope: "inputs", Path: "x", Start: 2, End: 16, Quote: job.QuoteNone}}, nil},
		{"a backslash is plain text in single quotes", `'a\'{{ inputs.x }}`, []job.CommandRef{{Scope: "inputs", Path: "x", Start: 4, End: 18, Quote: job.QuoteNone}}, nil},
		{"an escaped quote in double quotes", `"a\" {{ inputs.x }}"`, []job.CommandRef{{Scope: "inputs", Path: "x", Start: 5, End: 19, Quote: job.QuoteDouble}}, nil},
		{
			"scope and path", `rclone copy {{ steps.dump.size }} "{{ inputs.x }}" {{ secrets.key }}`,
			[]job.CommandRef{
				{Scope: "steps", Path: "dump.size", Start: 12, End: 33, Quote: job.QuoteNone},
				{Scope: "inputs", Path: "x", Start: 35, End: 49, Quote: job.QuoteDouble},
				{Scope: "secrets", Path: "key", Start: 51, End: 68, Quote: job.QuoteNone},
			}, nil,
		},
		{"unclosed quote", `echo "hi`, nil, []string{"step_invalid/a quote does not close"}},
		{"unknown scope", "echo {{ foo.x }}", []job.CommandRef{{Scope: "foo", Path: "x", Start: 5, End: 16, Quote: job.QuoteNone}}, []string{"step_ref/" + unknownFault}},
		{"a bare name", "echo {{ a }}", []job.CommandRef{{Scope: "a", Start: 5, End: 12, Quote: job.QuoteNone}}, []string{"step_ref/{{ a }} is not a value that a step can read; use inputs.<name>, steps.<id>.<field>, run.<key>, item.<field>, or secrets.<name>"}},
		{"escaped brace", `echo \{{ a }}`, nil, nil},
		{"unclosed part", "echo {{ inputs.x ", nil, []string{"step_invalid/a {{ }} part does not close"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refs, issues := job.Command(tc.text).Refs()
			if !reflect.DeepEqual(refs, tc.want) {
				t.Fatalf("refs = %+v\nwant %+v", refs, tc.want)
			}
			var faults []string
			for _, is := range issues {
				if is.Severity != job.SeverityError || is.Path != "" {
					t.Fatalf("issue = %+v, want an error with no path", is)
				}
				faults = append(faults, is.Code+"/"+is.Message)
			}
			if !reflect.DeepEqual(faults, tc.faults) {
				t.Fatalf("faults = %v\nwant %v", faults, tc.faults)
			}
			for _, r := range refs {
				if part := tc.text[r.Start:r.End]; !strings.HasPrefix(part, "{{") || !strings.HasSuffix(part, "}}") {
					t.Fatalf("part = %q", part)
				}
			}
		})
	}
}
