package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// SummarizeToolArgs returns a compact plain-text summary suitable for a tool row.
func SummarizeToolArgs(toolName string, raw json.RawMessage) string {
	var args map[string]any
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return "Arguments unavailable"
	}
	var summary string
	switch toolName {
	case "contact_create", "contact_update":
		name, _ := args["name"].(string)
		kind, _ := args["type"].(string)
		if name != "" && kind != "" {
			summary = name + " (" + kind + ")"
		} else {
			summary = name
		}
	case "purchase_invoice_create":
		supplier, _ := args["supplier_name"].(string)
		treatment, _ := args["vat_treatment"].(string)
		amount := ""
		if lines, ok := args["lines"].([]any); ok {
			var cents float64
			for _, rawLine := range lines {
				line, ok := rawLine.(map[string]any)
				if !ok {
					continue
				}
				price, _ := line["unit_price_cents"].(float64)
				quantity, _ := line["qty_milli"].(float64)
				if quantity == 0 {
					quantity = 1000
				}
				cents += price * quantity / 1000
			}
			if cents != 0 {
				amount = fmt.Sprintf("%.2f €", cents/100)
			}
		}
		summary = strings.Join(nonEmpty(supplier, amount, treatment), " · ")
	case "docs_search", "web_search":
		query, _ := args["query"].(string)
		if query != "" {
			summary = `"` + query + `"`
		}
	}
	if summary == "" {
		keys := make([]string, 0, len(args))
		for key := range args {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, key := range keys {
			value, err := json.Marshal(args[key])
			if err != nil {
				continue
			}
			text := strings.Trim(string(value), `"`)
			pairs = append(pairs, key+"="+text)
		}
		summary = strings.Join(pairs, ", ")
	}
	if summary == "" {
		summary = "No arguments"
	}
	summary = strings.Join(strings.Fields(summary), " ")
	runes := []rune(summary)
	if len(runes) > 90 {
		summary = string(runes[:87]) + "..."
	}
	if !utf8.ValidString(summary) {
		return ""
	}
	return summary
}

func nonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}
