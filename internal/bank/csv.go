// Package bank imports and reconciles bank statements.
package bank

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

var (
	ErrEmptyCSV         = errors.New("csv file is empty")
	ErrInvalidCSVHeader = errors.New("map a date, an amount or debit and credit, and a message or counterparty")
	ErrCSVFormat        = errors.New("invalid CSV profile settings")
)

// CSVFormat records a reproducible interpretation of an export. Column numbers
// are one-based; zero means unmapped.
type CSVFormat struct {
	Delimiter         string `json:"delimiter"`
	Encoding          string `json:"encoding"`
	Decimal           string `json:"decimal"`
	DateFormat        string `json:"date_format"`
	Header            bool   `json:"header"`
	Date              int    `json:"date"`
	Amount            int    `json:"amount"`
	Debit             int    `json:"debit"`
	Credit            int    `json:"credit"`
	Counterparty      int    `json:"counterparty"`
	Message           int    `json:"message"`
	Reference         int    `json:"reference"`
	ArchivedReference int    `json:"archived_reference"`
}

type ParsedRow struct {
	RowNum            int
	Date              string
	AmountCents       int64
	Description       string
	Counterparty      string
	Message           string
	Reference         string
	ArchivedReference string
	RawDate           string
	RawAmount         string
	Error             string
}

type ParseResult struct {
	Delimiter  rune
	Format     CSVFormat
	Columns    []string
	Rows       []ParsedRow
	ValidRows  []ParsedRow
	ErrorCount int
}

func ParseCSV(raw []byte) (ParseResult, error) {
	return parseCSV(raw, nil)
}

func parseCSV(raw []byte, override *CSVFormat) (ParseResult, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if len(bytes.TrimSpace(raw)) == 0 {
		return ParseResult{}, ErrEmptyCSV
	}
	format := CSVFormat{Encoding: "utf-8"}
	if !utf8.Valid(raw) {
		format.Encoding = "latin-1"
	}
	if override != nil {
		format = *override
	}
	text, err := decodeCSV(raw, format.Encoding)
	if err != nil {
		return ParseResult{Format: format}, err
	}
	if override == nil {
		format.Delimiter = detectDelimiter(text)
	}
	if format.Delimiter != "," && format.Delimiter != ";" && format.Delimiter != "\t" {
		return ParseResult{Format: format}, ErrCSVFormat
	}
	res := ParseResult{Delimiter: rune(format.Delimiter[0])}
	reader := csv.NewReader(strings.NewReader(text))
	reader.Comma = res.Delimiter
	reader.FieldsPerRecord = -1
	// TrimLeadingSpace cannot be used with a tab delimiter: it eats empty columns.
	reader.TrimLeadingSpace = res.Delimiter != '\t'
	type record struct {
		fields []string
		line   int
		err    error
	}
	var records []record
	var first []string
	firstIndex := -1
	for {
		fields, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		var line int
		var parseErr *csv.ParseError
		switch {
		case errors.As(readErr, &parseErr):
			line = parseErr.StartLine
		case readErr != nil:
			return res, fmt.Errorf("read csv: %w", readErr)
		case len(fields) > 0:
			line, _ = reader.FieldPos(0)
		}
		if readErr == nil && isEmptyRecord(fields) {
			continue
		}
		if first == nil && readErr == nil {
			first = fields
			firstIndex = len(records)
		}
		records = append(records, record{fields, line, readErr})
	}
	if override == nil {
		detectColumns(first, &format)
	}
	res.Columns = first
	res.Format = format
	if err := validateCSVMapping(format, len(first)); err != nil {
		return res, err
	}
	if override == nil {
		var dates, amounts []string
		for i, rec := range records {
			if rec.err == nil && (i != firstIndex || !format.Header) {
				dates = append(dates, field(rec.fields, format.Date))
				for _, col := range []int{format.Amount, format.Debit, format.Credit} {
					amounts = append(amounts, field(rec.fields, col))
				}
			}
		}
		format.DateFormat = detectDates(dates)
		format.Decimal = detectDecimal(amounts)
	}
	res.Format = format
	if !validCSVSettings(format) {
		return res, ErrCSVFormat
	}
	for i, rec := range records {
		if i == firstIndex && format.Header {
			continue
		}
		row := ParsedRow{RowNum: rec.line}
		if rec.err != nil {
			row.Error = rec.err.Error()
		} else {
			row = mapRecord(row, rec.fields, format)
		}
		res.Rows = append(res.Rows, row)
		if row.Error == "" {
			res.ValidRows = append(res.ValidRows, row)
		} else {
			res.ErrorCount++
		}
	}
	return res, nil
}

func decodeCSV(raw []byte, encoding string) (string, error) {
	switch encoding {
	case "utf-8":
		if utf8.Valid(raw) {
			return string(raw), nil
		}
	case "latin-1":
		var text strings.Builder
		for _, b := range raw {
			text.WriteRune(rune(b))
		}
		return text.String(), nil
	}
	return "", ErrCSVFormat
}

func detectDelimiter(text string) string {
	for _, sep := range []rune{'\t', ';', ','} {
		reader := csv.NewReader(strings.NewReader(text))
		reader.Comma = sep
		fields, err := reader.Read()
		if err == nil && len(fields) >= 2 {
			return string(sep)
		}
	}
	return ","
}

func detectColumns(first []string, f *CSVFormat) {
	for i, col := range first {
		n := i + 1
		switch strings.ToLower(strings.TrimSpace(col)) {
		case "date", "booking date", "value date", "päivä", "kirjauspäivä", "maksupäivä", "arvopäivä", "tapahtumapäivä", "pvm":
			if f.Date == 0 {
				f.Date = n
			}
		case "amount", "summa", "määrä", "rahamäärä", "amount eur", "summa eur":
			f.Amount = n
		case "debit", "veloitus", "otto", "withdrawal":
			f.Debit = n
		case "credit", "hyvitys", "pano", "deposit":
			f.Credit = n
		case "counterparty", "party", "payee", "payer", "saaja", "maksaja", "saaja/maksaja", "maksaja/saaja", "vastapuoli", "nimi":
			f.Counterparty = n
		case "description", "message", "memo", "viesti", "selite", "kuvaus", "viesti/selite":
			f.Message = n
		case "reference", "reference number", "viite", "viitenumero":
			f.Reference = n
		case "archived reference", "archive reference", "archive id", "arkistointitunnus", "arkistointiviite":
			f.ArchivedReference = n
		}
	}
	f.Header = f.Date+f.Amount+f.Debit+f.Credit+f.Counterparty+f.Message+f.Reference+f.ArchivedReference > 0
	if !f.Header && len(first) >= 3 && dateOrder(first[0]) != "" {
		if amount, err := money.ParseEUR(first[1]); err == nil && amount != 0 {
			f.Date, f.Amount, f.Message = 1, 2, 3
			if len(first) == 4 {
				f.Reference = 4
			}
		}
	}
	if f.Amount > 0 {
		f.Debit, f.Credit = 0, 0
	}
}

func validateCSVMapping(f CSVFormat, width int) error {
	if f.Date <= 0 || (f.Counterparty <= 0 && f.Message <= 0) ||
		(f.Amount <= 0 && (f.Debit <= 0 || f.Credit <= 0)) ||
		(f.Amount > 0 && (f.Debit > 0 || f.Credit > 0)) {
		return ErrInvalidCSVHeader
	}
	seen := make(map[int]bool)
	for _, i := range []int{f.Date, f.Amount, f.Debit, f.Credit, f.Counterparty, f.Message, f.Reference, f.ArchivedReference} {
		if i < 0 || i > width || (i > 0 && seen[i]) {
			return ErrInvalidCSVHeader
		}
		seen[i] = true
	}
	return nil
}

func validCSVSettings(f CSVFormat) bool {
	return (f.Decimal == "." || f.Decimal == "," || f.Decimal == "mixed") &&
		(f.DateFormat == "ymd" || f.DateFormat == "dmy" || f.DateFormat == "mdy" || f.DateFormat == "mixed")
}

func field(fields []string, i int) string {
	if i <= 0 || i > len(fields) {
		return ""
	}
	return strings.TrimSpace(fields[i-1])
}

func mapRecord(row ParsedRow, fields []string, f CSVFormat) ParsedRow {
	row.RawDate = field(fields, f.Date)
	row.RawAmount = field(fields, f.Amount)
	row.Counterparty, row.Message = field(fields, f.Counterparty), field(fields, f.Message)
	row.Reference, row.ArchivedReference = field(fields, f.Reference), field(fields, f.ArchivedReference)
	row.Description = row.Message
	if row.Counterparty != "" {
		row.Description = row.Counterparty
		if row.Message != "" && row.Message != row.Counterparty {
			row.Description += " — " + row.Message
		}
	}
	var problems []string
	row.Date = mapDate(row.RawDate, f.DateFormat)
	if row.Date == "" {
		problems = append(problems, "invalid date")
	}
	var err error
	if f.Amount > 0 {
		row.AmountCents, err = parseCSVAmount(row.RawAmount, f.Decimal)
	} else {
		debit, credit := field(fields, f.Debit), field(fields, f.Credit)
		row.RawAmount = debit + " / " + credit
		var d, c int64
		var debitErr, creditErr error
		if debit != "" {
			d, debitErr = parseCSVAmount(debit, f.Decimal)
		}
		if credit != "" {
			c, creditErr = parseCSVAmount(credit, f.Decimal)
		}
		switch {
		case debitErr != nil || creditErr != nil || c < 0 || (d != 0 && c != 0):
			err = money.ErrInvalidAmount
		case d < 0:
			row.AmountCents = d
		default:
			row.AmountCents = c - d
		}
	}
	if err != nil || row.AmountCents == 0 {
		problems = append(problems, "invalid or zero amount")
	}
	row.Error = strings.Join(problems, "; ")
	return row
}

func parseCSVAmount(s, decimal string) (int64, error) {
	if (decimal == "." && strings.Contains(s, ",")) || (decimal == "," && strings.Contains(s, ".")) {
		return 0, money.ErrInvalidAmount
	}
	return money.ParseEUR(s)
}

func detectDecimal(amounts []string) string {
	var comma, dot bool
	for _, amount := range amounts {
		if _, err := money.ParseEUR(amount); err == nil {
			comma = comma || strings.Contains(amount, ",")
			dot = dot || strings.Contains(amount, ".")
		}
	}
	if comma && dot {
		return "mixed"
	}
	if comma {
		return ","
	}
	if dot {
		return "."
	}
	return "mixed"
}

func dateOrder(s string) string {
	if mapDate(s, "ymd") != "" {
		return "ymd"
	}
	dmy, mdy := mapDate(s, "dmy"), mapDate(s, "mdy")
	switch {
	case dmy != "" && mdy == "":
		return "dmy"
	case mdy != "" && dmy == "":
		return "mdy"
	case dmy != "":
		return "ambiguous"
	default:
		return ""
	}
}

func detectDates(dates []string) string {
	orders := make(map[string]bool)
	for _, date := range dates {
		if order := dateOrder(date); order != "" && order != "ambiguous" {
			orders[order] = true
		}
	}
	if len(orders) == 1 {
		for order := range orders {
			return order
		}
	}
	return "mixed"
}

func mapDate(s, order string) string {
	var layouts []string
	switch order {
	case "ymd":
		layouts = []string{"2006-01-02", "2006/1/2"}
	case "dmy":
		layouts = []string{"2.1.2006", "2/1/2006", "2-1-2006"}
	case "mdy":
		layouts = []string{"1/2/2006", "1-2-2006"}
	case "mixed":
		// Ambiguous dates require choosing the order explicitly.
		if detected := dateOrder(s); detected != "" && detected != "ambiguous" {
			return mapDate(s, detected)
		}
	}
	for _, format := range layouts {
		if t, err := time.Parse(format, s); err == nil {
			return t.Format(time.DateOnly)
		}
	}
	return ""
}

func isEmptyRecord(fields []string) bool {
	for _, f := range fields {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}
