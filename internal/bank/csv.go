// Package bank implements bank statement CSV parsing and transaction reconciliation.
package bank

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

var (
	// ErrEmptyCSV indicates the uploaded CSV file contained no data.
	ErrEmptyCSV = errors.New("csv file is empty")
	// ErrInvalidCSVHeader indicates required columns (date, amount, description) were missing.
	ErrInvalidCSVHeader = errors.New("csv header must include date, amount, and description columns")
)

// ParsedRow represents one data row parsed from a bank statement CSV.
type ParsedRow struct {
	RowNum         int
	Date           string
	AmountCents    int64
	Description    string
	Reference      string
	RawDate        string
	RawAmount      string
	RawDescription string
	RawReference   string
	Error          string
	IsDuplicate    bool
}

// ParseResult holds the delimiter detected, all parsed rows, and summary counts.
type ParseResult struct {
	Delimiter   rune
	Rows        []ParsedRow
	ValidRows   []ParsedRow
	ErrorCount  int
	HeaderError string
}

// ParseCSV parses a bank statement CSV from raw bytes.
// Accepted columns (case-insensitive): date, amount, description[, reference].
// Supports comma or semicolon delimiters, UTF-8 BOM, decimal comma or dot, and negative outgoing amounts.
func ParseCSV(raw []byte) (ParseResult, error) {
	// Strip UTF-8 BOM if present.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ParseResult{}, ErrEmptyCSV
	}

	delim := detectDelimiter(string(raw))
	r := csv.NewReader(bytes.NewReader(raw))
	r.Comma = delim
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true

	header, err := r.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return ParseResult{}, ErrEmptyCSV
		}
		return ParseResult{}, fmt.Errorf("read csv header: %w", err)
	}

	dateIdx, amtIdx, descIdx, refIdx := -1, -1, -1, -1
	for i, col := range header {
		switch strings.ToLower(strings.TrimSpace(col)) {
		case "date":
			dateIdx = i
		case "amount":
			amtIdx = i
		case "description":
			descIdx = i
		case "reference":
			refIdx = i
		}
	}
	if dateIdx < 0 || amtIdx < 0 || descIdx < 0 {
		return ParseResult{
			Delimiter:   delim,
			HeaderError: ErrInvalidCSVHeader.Error(),
		}, ErrInvalidCSVHeader
	}

	res := ParseResult{Delimiter: delim}
	rowNum := 0
	for {
		rec, readErr := r.Read()
		if errors.Is(readErr, io.EOF) {
			break
		}
		rowNum++
		if readErr != nil {
			res.Rows = append(res.Rows, ParsedRow{
				RowNum: rowNum,
				Error:  readErr.Error(),
			})
			res.ErrorCount++
			continue
		}
		if isEmptyRecord(rec) {
			continue
		}

		pr := parseRecord(rowNum, rec, dateIdx, amtIdx, descIdx, refIdx)
		res.Rows = append(res.Rows, pr)
		if pr.Error != "" {
			res.ErrorCount++
		} else {
			res.ValidRows = append(res.ValidRows, pr)
		}
	}
	return res, nil
}

// MarkDuplicateWarnings marks valid rows that match an already-imported bank transaction.
func MarkDuplicateWarnings(ctx context.Context, q ledger.Querier, rows []ParsedRow) ([]ParsedRow, error) {
	out := make([]ParsedRow, len(rows))
	copy(out, rows)
	for i := range out {
		if out[i].Error != "" {
			continue
		}
		var exists int
		err := q.QueryRowContext(
			ctx,
			`SELECT 1 FROM bank_transactions
			 WHERE date = ? AND amount_cents = ? AND description = ? AND reference = ?
			 LIMIT 1`,
			out[i].Date, out[i].AmountCents, out[i].Description, out[i].Reference,
		).Scan(&exists)
		if err == nil && exists == 1 {
			out[i].IsDuplicate = true
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("check duplicate bank row %d: %w", out[i].RowNum, err)
		}
	}
	return out, nil
}

func parseRecord(rowNum int, rec []string, dateIdx, amtIdx, descIdx, refIdx int) ParsedRow {
	pr := ParsedRow{RowNum: rowNum}
	get := func(idx int) string {
		if idx < 0 || idx >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[idx])
	}

	pr.RawDate = get(dateIdx)
	pr.RawAmount = get(amtIdx)
	pr.RawDescription = get(descIdx)
	pr.RawReference = get(refIdx)

	if dateIdx >= len(rec) || amtIdx >= len(rec) || descIdx >= len(rec) {
		pr.Error = "missing required column(s)"
		return pr
	}

	var errs []string
	parsedDate, dateErr := parseBankDate(pr.RawDate)
	if dateErr != nil {
		errs = append(errs, "invalid date")
	} else {
		pr.Date = parsedDate
	}

	cents, amtErr := money.ParseEUR(pr.RawAmount)
	if amtErr != nil || cents == 0 {
		errs = append(errs, "invalid or zero amount")
	} else {
		pr.AmountCents = cents
	}

	if pr.RawDescription == "" {
		errs = append(errs, "description is required")
	} else {
		pr.Description = pr.RawDescription
	}
	pr.Reference = pr.RawReference

	if len(errs) > 0 {
		pr.Error = strings.Join(errs, "; ")
	}
	return pr
}

func parseBankDate(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("empty date")
	}
	for _, layout := range []string{"2006-01-02", "02.01.2006", "2.1.2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02"), nil
		}
	}
	return "", fmt.Errorf("unrecognized date %q", s)
}

func detectDelimiter(s string) rune {
	firstLine := s
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		firstLine = s[:idx]
	}
	var commas, semis int
	inQuotes := false
	for i := 0; i < len(firstLine); i++ {
		switch firstLine[i] {
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				commas++
			}
		case ';':
			if !inQuotes {
				semis++
			}
		}
	}
	if semis > commas {
		return ';'
	}
	return ','
}

func isEmptyRecord(rec []string) bool {
	for _, f := range rec {
		if strings.TrimSpace(f) != "" {
			return false
		}
	}
	return true
}
