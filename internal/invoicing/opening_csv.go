package invoicing

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

// Opening item list kinds accepted by ParseOpeningCSV.
const (
	OpeningCSVReceivables = "receivables"
	OpeningCSVPayables    = "payables"
	OpeningCSVAssets      = "assets"
)

// ErrOpeningCSV matches an *OpeningCSVError.
var ErrOpeningCSV = errors.New("opening item list cannot be imported")

// OpeningCSVError lists every header or row problem; nothing is imported.
type OpeningCSVError struct {
	Problems []string
}

func (e *OpeningCSVError) Error() string {
	return fmt.Sprintf("%s: %s", ErrOpeningCSV, strings.Join(e.Problems, "; "))
}

// Unwrap lets errors.Is(err, ErrOpeningCSV) match.
func (e *OpeningCSVError) Unwrap() error { return ErrOpeningCSV }

// OpeningCSVItems are the parsed rows of one list.
type OpeningCSVItems struct {
	Kind        string                     `json:"kind"`
	Receivables []ledger.OpeningReceivable `json:"receivables,omitempty"`
	Payables    []ledger.OpeningPayable    `json:"payables,omitempty"`
	Assets      []ledger.OpeningAsset      `json:"assets,omitempty"`
	TotalCents  int64                      `json:"total_cents"`
	Rows        int                        `json:"rows"`
}

// OpeningCSVColumns documents the accepted headers (English or Finnish) per kind.
var OpeningCSVColumns = map[string][]string{
	OpeningCSVReceivables: {"customer", "invoice_number", "date", "due_date", "amount"},
	OpeningCSVPayables:    {"supplier", "reference", "date", "due_date", "amount"},
	OpeningCSVAssets:      {"name", "account", "acquired_date", "cost", "accumulated", "useful_life_years", "salvage", "depreciation_account"},
}

var openingCSVAliases = map[string]string{
	"customer": "customer", "asiakas": "customer",
	"supplier": "supplier", "toimittaja": "supplier",
	"invoice_number": "invoice_number", "invoice": "invoice_number", "number": "invoice_number", "laskunumero": "invoice_number", "lasku": "invoice_number",
	"reference": "reference", "ref": "reference", "viite": "reference",
	"date": "date", "invoice_date": "date", "päivä": "date", "pvm": "date", "laskupäivä": "date",
	"due_date": "due_date", "due": "due_date", "eräpäivä": "due_date", "erapaiva": "due_date",
	"amount": "amount", "open_amount": "amount", "summa": "amount", "avoin": "amount", "määrä": "amount",
	"name": "name", "nimi": "name",
	"account": "account", "tili": "account",
	"acquired_date": "acquired_date", "acquired": "acquired_date", "hankintapäivä": "acquired_date",
	"cost": "cost", "hankintameno": "cost",
	"accumulated": "accumulated", "accumulated_depreciation": "accumulated", "kertyneet_poistot": "accumulated",
	"useful_life_years": "useful_life_years", "life": "useful_life_years", "pitoaika": "useful_life_years",
	"salvage": "salvage", "jäännösarvo": "salvage",
	"depreciation_account": "depreciation_account", "poistotili": "depreciation_account",
}

func parseOpeningDate(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.DateOnly, "2.1.2006", "02.01.2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format(time.DateOnly), true
		}
	}
	return "", false
}

// ParseOpeningCSV parses an itemised opening list of kind. The first row is
// the header; columns are matched by name (see OpeningCSVColumns, Finnish
// aliases accepted), comma or semicolon separated, amounts in euros with
// a decimal comma or point, dates YYYY-MM-DD or D.M.YYYY. Any bad row
// rejects the whole list so that nothing is imported partially.
func ParseOpeningCSV(kind string, raw []byte) (OpeningCSVItems, error) {
	required, ok := OpeningCSVColumns[kind]
	if !ok {
		return OpeningCSVItems{}, &OpeningCSVError{Problems: []string{"kind must be receivables, payables or assets"}}
	}
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(raw) == 0 {
		return OpeningCSVItems{}, &OpeningCSVError{Problems: []string{"the list is empty"}}
	}
	first := string(raw)
	if i := strings.IndexAny(first, "\r\n"); i >= 0 {
		first = first[:i]
	}
	r := csv.NewReader(bytes.NewReader(raw))
	if strings.Count(first, ";") > strings.Count(first, ",") {
		r.Comma = ';'
	}
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	header, err := r.Read()
	if err != nil {
		return OpeningCSVItems{}, &OpeningCSVError{Problems: []string{"cannot read the header row: " + err.Error()}}
	}
	idx := map[string]int{}
	for i, col := range header {
		if canon, ok := openingCSVAliases[strings.ToLower(strings.TrimSpace(col))]; ok {
			idx[canon] = i
		}
	}
	var problems []string
	optional := map[string]bool{"due_date": true, "accumulated": true, "salvage": true, "depreciation_account": true}
	for _, col := range required {
		if _, ok := idx[col]; !ok && !optional[col] {
			problems = append(problems, "missing column "+col)
		}
	}
	if len(problems) > 0 {
		return OpeningCSVItems{}, &OpeningCSVError{Problems: problems}
	}
	out := OpeningCSVItems{Kind: kind}
	rowNum := 1
	for {
		rec, readErr := r.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		rowNum++
		if readErr != nil {
			problems = append(problems, fmt.Sprintf("row %d: %v", rowNum, readErr))
			continue
		}
		get := func(col string) string {
			if i, ok := idx[col]; ok && i < len(rec) {
				return strings.TrimSpace(rec[i])
			}
			return ""
		}
		blank := true
		for _, v := range rec {
			if strings.TrimSpace(v) != "" {
				blank = false
			}
		}
		if blank {
			continue
		}
		bad := func(msg string) { problems = append(problems, fmt.Sprintf("row %d: %s", rowNum, msg)) }
		cents := func(col string, needed bool) (int64, bool) {
			v := get(col)
			if v == "" && !needed {
				return 0, true
			}
			c, err := money.ParseEUR(v)
			if err != nil {
				bad(fmt.Sprintf("%s %q is not a euro amount", col, v))
				return 0, false
			}
			return c, true
		}
		date := func(col string, needed bool) (string, bool) {
			v := get(col)
			if v == "" && !needed {
				return "", true
			}
			d, ok := parseOpeningDate(v)
			if !ok {
				bad(fmt.Sprintf("%s %q is not a date (YYYY-MM-DD or D.M.YYYY)", col, v))
			}
			return d, ok
		}
		switch kind {
		case OpeningCSVReceivables, OpeningCSVPayables:
			d, okD := date("date", true)
			due, okDue := date("due_date", false)
			amt, okA := cents("amount", true)
			if !okD || !okDue || !okA {
				continue
			}
			if kind == OpeningCSVReceivables {
				out.Receivables = append(out.Receivables, ledger.OpeningReceivable{
					Customer: get("customer"), InvoiceNumber: get("invoice_number"), Date: d, DueDate: due, AmountCents: amt})
			} else {
				out.Payables = append(out.Payables, ledger.OpeningPayable{
					Supplier: get("supplier"), Reference: get("reference"), Date: d, DueDate: due, AmountCents: amt})
			}
			out.TotalCents += amt
		case OpeningCSVAssets:
			d, okD := date("acquired_date", true)
			cost, okC := cents("cost", true)
			acc, okAcc := cents("accumulated", false)
			salv, okS := cents("salvage", false)
			life, lifeErr := strconv.Atoi(get("useful_life_years"))
			if lifeErr != nil {
				bad(fmt.Sprintf("useful_life_years %q is not a whole number of years", get("useful_life_years")))
			}
			if !okD || !okC || !okAcc || !okS || lifeErr != nil {
				continue
			}
			a := ledger.OpeningAsset{Name: get("name"), AccountCode: get("account"), DepreciationAccountCode: get("depreciation_account"),
				AcquiredDate: d, CostCents: cost, AccumulatedCents: acc, UsefulLifeYears: life, SalvageCents: salv}
			out.Assets = append(out.Assets, a)
			out.TotalCents += a.NetBookValueCents()
		}
		out.Rows++
	}
	if len(problems) > 0 {
		return OpeningCSVItems{}, &OpeningCSVError{Problems: problems}
	}
	return out, nil
}
