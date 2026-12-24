package routing_test

import (
	"testing"

	"github.com/trebi-ai/trebi/internal/routing"
)

func TestRuleFits(t *testing.T) {
	t.Parallel()
	m := routing.Message{From: "Ann@Stripe.com", Subject: "Invoice 42", Text: "Please pay", Room: "INBOX"}
	tests := []struct {
		field, value string
		want         bool
	}{
		{routing.RuleSenderIs, "ann@stripe.com", true},
		{routing.RuleSenderIs, "stripe.com", false},
		{routing.RuleSenderEnds, "@STRIPE.com", true},
		{routing.RuleSenderEnds, "@x.io", false},
		{routing.RuleSubjectHas, "invoice", true},
		{routing.RuleSubjectHas, "pay", false},
		{routing.RuleTextHas, "PAY", true},
		{routing.RuleRoomIs, "INBOX", true},
		{routing.RuleRoomIs, "inbox", false},
		{"", "x", false},
	}
	for _, tc := range tests {
		if got := (routing.Rule{Field: tc.field, Value: tc.value}).Fits(m); got != tc.want {
			t.Errorf("%s %q = %v", tc.field, tc.value, got)
		}
	}
}
