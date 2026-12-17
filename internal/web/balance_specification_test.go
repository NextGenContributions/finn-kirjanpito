package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

func TestBalanceSpecificationWebMCPAndExports(t *testing.T) {
	s, db, cookie, token := booksTestServer(t)
	const party = "=Private customer Oy"
	const base = "/year-end/2025/balance-specification"
	in := ledger.OpeningInput{
		CutoverDate: "2025-04-01", SourceNote: "Signed external closing",
		Balances: []ledger.OpeningAccountLine{{AccountCode: "1700", AmountCents: 54321}, {AccountCode: "2080", AmountCents: 54321}},
		Receivables: []ledger.OpeningReceivable{{Customer: party, InvoiceNumber: "INTERNAL-AR-123",
			Date: "2025-03-20", DueDate: "2025-04-15", AmountCents: 54321}},
	}
	var admin int64
	if err := db.QueryRow(`SELECT id FROM users WHERE role = 'admin'`).Scan(&admin); err != nil {
		t.Fatal(err)
	}
	if _, err := invoicing.PostOpening(t.Context(), db, invoicing.OpeningRequest{Input: &in, ExpectedDigest: ledger.OpeningDigest(in)}, &admin); err != nil {
		t.Fatal(err)
	}
	filingState := func() [5]int {
		t.Helper()
		var counts [5]int
		if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM statutory_filing_events), (SELECT COUNT(*) FROM vat_return_submissions),
			(SELECT COUNT(*) FROM deadlines WHERE status='done'), (SELECT COUNT(*) FROM fiscal_year_seals),
			(SELECT COUNT(*) FROM audit_log)`).Scan(&counts[0], &counts[1], &counts[2], &counts[3], &counts[4]); err != nil {
			t.Fatal(err)
		}
		return counts
	}
	before := filingState()
	if w := getBooks(s, "", base); w.Code == http.StatusOK || strings.Contains(w.Body.String(), party) {
		t.Fatalf("private report accessible without a session: %d", w.Code)
	}
	data, rpcErr := callMCPReportTool(t, s, token, "balance_specification_get", `{"year":2025}`)
	var tool struct {
		Spec reports.BalanceSpecification `json:"balance_specification"`
	}
	if err := json.Unmarshal(data, &tool); rpcErr != nil || err != nil || !tool.Spec.Private || !tool.Spec.Reconciled ||
		len(tool.Spec.AR.Items) != 1 || tool.Spec.AR.Items[0].Party != party {
		t.Fatalf("MCP data %s, error %s (%v)", data, rpcErr, err)
	}
	for _, path := range []string{base, base + "/print"} {
		w := getBooks(s, cookie, path)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
			!strings.Contains(body, party) || !strings.Contains(body, "do not file the tase-erittely with PRH") ||
			!strings.Contains(body, fmt.Sprintf(`data-spec-control="1700" data-control-cents="%d"`, tool.Spec.AR.ControlCents)) ||
			!strings.Contains(body, fmt.Sprintf(`data-outstanding-cents="%d"`, tool.Spec.AR.Items[0].OutstandingCents)) {
			t.Fatalf("web/tool mismatch for %s: %d %q", path, w.Code, body)
		}
		assertCleanHTML(t, path, body)
	}
	yearEnd := getBooks(s, cookie, "/year-end/2025")
	if yearEnd.Code != http.StatusOK || !strings.Contains(yearEnd.Body.String(), `href="`+base+`"`) {
		t.Fatalf("year-end missing private attachment: %d", yearEnd.Code)
	}
	public := getBooks(s, cookie, "/year-end/2025/pack")
	if public.Code != http.StatusOK || strings.Contains(public.Body.String(), party) || strings.Contains(public.Body.String(), "INTERNAL-AR-123") {
		t.Fatalf("public print includes private detail: %d", public.Code)
	}
	csv := getBooks(s, cookie, base+"/export.csv")
	if csv.Code != http.StatusOK || !strings.Contains(csv.Header().Get("Content-Disposition"), "private-balance-specification-2025.csv") {
		t.Fatalf("private CSV: %d %v", csv.Code, csv.Header())
	}
	if rows := readBooksCSV(t, csv.Body.Bytes()); !slices.ContainsFunc(rows, func(r map[string]string) bool {
		return r["classification"] == "private_not_for_prh" && r["row_type"] == "open_item" &&
			r["closing_cents"] == fmt.Sprint(tool.Spec.AR.TotalCents) && r["counterpart"] == "'"+party
	}) {
		t.Fatalf("CSV missing private, spreadsheet-safe open item: %v", rows)
	}
	bundle := getBooks(s, cookie, "/reports/books-export?year=2025")
	if bundle.Code != http.StatusOK {
		t.Fatalf("complete books export: %d %s", bundle.Code, bundle.Body.String())
	}
	files := readBooksZIP(t, bundle.Body.Bytes())
	verifyBooksManifest(t, files)
	if !bytes.Equal(csv.Body.Bytes(), files["private_balance_specification.csv"]) {
		t.Fatal("complete books private specification differs from the standalone report for the same live year")
	}
	if after := filingState(); after != before {
		t.Fatalf("read-only outputs changed filing/seal/audit state: before %v, after %v", before, after)
	}
}
