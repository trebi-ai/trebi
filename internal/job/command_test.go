package job_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestCommandRefs(t *testing.T) {
	t.Parallel()
	const quoteFault = "step_quote/single quotes stop the value; remove the quotes, Trebi quotes the value"
	const unknownFault = "{{ foo.x }} is not a value that a step can read; use inputs.<name>, steps.<id>.<field>, run.<key>, or secrets.<name>"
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
		{"a bare name", "echo {{ a }}", []job.CommandRef{{Scope: "a", Start: 5, End: 12, Quote: job.QuoteNone}}, []string{"step_ref/{{ a }} is not a value that a step can read; use inputs.<name>, steps.<id>.<field>, run.<key>, or secrets.<name>"}},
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
