package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSummarizeToolArgs(t *testing.T) {
	tests := []struct {
		name, tool, args, want string
	}{
		{"contact", "contact_create", `{"type":"customer","name":"Acme Oy"}`, "Acme Oy (customer)"},
		{"purchase", "purchase_invoice_create", `{"supplier_name":"GitHub Inc","vat_treatment":"reverse_charge","lines":[{"unit_price_cents":4900}]}`,
			"GitHub Inc · 49.00 € · reverse_charge"},
		{"search", "docs_search", `{"query":"reverse charge"}`, `"reverse charge"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := SummarizeToolArgs(test.tool, json.RawMessage(test.args))
			if got != test.want {
				t.Fatalf("summary %q, want %q", got, test.want)
			}
		})
	}
	long := SummarizeToolArgs("generic", json.RawMessage(`{"value":"`+strings.Repeat("x", 200)+`"}`))
	if utf8.RuneCountInString(long) > 90 || strings.Contains(long, "{") {
		t.Fatalf("generic summary should be compact plain text: %q", long)
	}
}
