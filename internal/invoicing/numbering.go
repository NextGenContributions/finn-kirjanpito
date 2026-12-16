package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// AllocateSalesInvoiceNumber allocates the next sequential, gap-free YYYY-NNNN number
// for year using the sequences table inside an active transaction.
func AllocateSalesInvoiceNumber(ctx context.Context, tx *sql.Tx, year int) (string, error) {
	key := fmt.Sprintf("sales_invoice_%04d", year)
	var lastVal int64
	err := tx.QueryRowContext(ctx, `SELECT last_val FROM sequences WHERE key = ?`, key).Scan(&lastVal)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("query sequence %s: %w", key, err)
		}
		prefix := fmt.Sprintf("%04d-%%", year)
		if scanErr := tx.QueryRowContext(
			ctx,
			`SELECT COALESCE(MAX(CAST(SUBSTR(number, 6) AS INTEGER)), 0) FROM sales_invoices WHERE number LIKE ?`,
			prefix,
		).Scan(&lastVal); scanErr != nil {
			return "", fmt.Errorf("fallback max invoice number: %w", scanErr)
		}
		next := lastVal + 1
		if _, insErr := tx.ExecContext(ctx, `INSERT INTO sequences (key, last_val) VALUES (?, ?)`, key, next); insErr != nil {
			return "", fmt.Errorf("insert sequence %s: %w", key, insErr)
		}
		return fmt.Sprintf("%04d-%04d", year, next), nil
	}

	next := lastVal + 1
	if _, updErr := tx.ExecContext(ctx, `UPDATE sequences SET last_val = ? WHERE key = ?`, next, key); updErr != nil {
		return "", fmt.Errorf("update sequence %s: %w", key, updErr)
	}
	return fmt.Sprintf("%04d-%04d", year, next), nil
}

// AllocateCreditNoteNumber allocates the next gap-free YYYY-CNNNN credit note
// number for year inside an active transaction. Credit notes have their own
// sequence, separate from invoices, so no invoice number is ever reused.
func AllocateCreditNoteNumber(ctx context.Context, tx *sql.Tx, year int) (string, error) {
	key := fmt.Sprintf("sales_credit_note_%04d", year)
	var lastVal int64
	err := tx.QueryRowContext(ctx, `SELECT last_val FROM sequences WHERE key = ?`, key).Scan(&lastVal)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if scanErr := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(CAST(SUBSTR(number, 7) AS INTEGER)), 0) FROM sales_credit_notes WHERE number LIKE ?`,
			fmt.Sprintf("%04d-C%%", year)).Scan(&lastVal); scanErr != nil {
			return "", fmt.Errorf("fallback max credit note number: %w", scanErr)
		}
		if _, insErr := tx.ExecContext(ctx, `INSERT INTO sequences (key, last_val) VALUES (?, ?)`, key, lastVal+1); insErr != nil {
			return "", fmt.Errorf("insert sequence %s: %w", key, insErr)
		}
	case err != nil:
		return "", fmt.Errorf("query sequence %s: %w", key, err)
	default:
		if _, updErr := tx.ExecContext(ctx, `UPDATE sequences SET last_val = ? WHERE key = ?`, lastVal+1, key); updErr != nil {
			return "", fmt.Errorf("update sequence %s: %w", key, updErr)
		}
	}
	return fmt.Sprintf("%04d-C%04d", year, lastVal+1), nil
}

// ErrAmountOverflow indicates an amount cannot be represented as integer euro cents.
var ErrAmountOverflow = errors.New("invoice amount exceeds supported range")

// CalcLine computes net, VAT, and gross euro cents using pure integer half-up rounding.
// qtyMilli is quantity * 1000 (e.g. 1.500 = 1500), unitPriceCents is net unit price in cents,
// and vatRateBP is VAT rate in basis points (e.g. 2550 = 25.5%).
func CalcLine(qtyMilli, unitPriceCents int64, vatRateBP int) (netCents, vatCents, grossCents int64, err error) {
	if !tax.KnownVATRate(vatRateBP) {
		return 0, 0, 0, tax.ErrUnsupportedVATRate
	}
	if qtyMilli < 0 || unitPriceCents < 0 ||
		(qtyMilli != 0 && unitPriceCents > math.MaxInt64/qtyMilli) {
		return 0, 0, 0, ErrAmountOverflow
	}
	netCents = halfUpDiv(qtyMilli*unitPriceCents, 1000)
	if vatRateBP != 0 && netCents > math.MaxInt64/int64(vatRateBP) {
		return 0, 0, 0, ErrAmountOverflow
	}
	vatCents = halfUpDiv(netCents*int64(vatRateBP), 10000)
	if vatCents > math.MaxInt64-netCents {
		return 0, 0, 0, ErrAmountOverflow
	}
	grossCents = netCents + vatCents
	return netCents, vatCents, grossCents, nil
}

// CalcLineGross splits a VAT-inclusive line deterministically: gross is rounded
// half-up first, VAT = half-up(gross × bp / (10000 + bp)) and net = gross − VAT,
// so net + VAT always equals the receipt amount.
func CalcLineGross(qtyMilli, unitGrossCents int64, vatRateBP int) (netCents, vatCents, grossCents int64, err error) {
	if !tax.KnownVATRate(vatRateBP) {
		return 0, 0, 0, tax.ErrUnsupportedVATRate
	}
	if qtyMilli < 0 || unitGrossCents < 0 ||
		(qtyMilli != 0 && unitGrossCents > math.MaxInt64/qtyMilli) {
		return 0, 0, 0, ErrAmountOverflow
	}
	grossCents = halfUpDiv(qtyMilli*unitGrossCents, 1000)
	if vatRateBP != 0 && grossCents > math.MaxInt64/int64(vatRateBP) {
		return 0, 0, 0, ErrAmountOverflow
	}
	vatCents = halfUpDiv(grossCents*int64(vatRateBP), 10000+int64(vatRateBP))
	return grossCents - vatCents, vatCents, grossCents, nil
}

// calcLineBasis prices a line from a net or VAT-inclusive unit price.
func calcLineBasis(basis string, qtyMilli, unitCents int64, vatRateBP int) (int64, int64, int64, error) {
	if basis == PriceBasisGross {
		return CalcLineGross(qtyMilli, unitCents, vatRateBP)
	}
	return CalcLine(qtyMilli, unitCents, vatRateBP)
}

// halfUpDiv performs exact integer division rounded half-up (symmetric for negative numbers).
func halfUpDiv(num, den int64) int64 {
	if den <= 0 {
		return 0
	}
	quotient, remainder := num/den, num%den
	if remainder >= (den+1)/2 {
		return quotient + 1
	}
	if remainder <= -((den + 1) / 2) {
		return quotient - 1
	}
	return quotient
}

func addCents(total, amount int64) (int64, error) {
	if amount > 0 && total > math.MaxInt64-amount {
		return 0, ErrAmountOverflow
	}
	if amount < 0 && total < math.MinInt64-amount {
		return 0, ErrAmountOverflow
	}
	return total + amount, nil
}

// ParseQtyMilli parses a quantity string (accepting '.' or ',' and up to 3 decimals) into milli-units.
func ParseQtyMilli(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("quantity is required")
	}
	s = strings.ReplaceAll(s, " ", "")
	s = strings.ReplaceAll(s, ",", ".")
	if strings.HasPrefix(s, "-") {
		return 0, errors.New("quantity must be positive")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, errors.New("invalid quantity format")
	}
	wholeStr := parts[0]
	if wholeStr == "" {
		wholeStr = "0"
	}
	whole, err := strconv.ParseInt(wholeStr, 10, 64)
	if err != nil || whole < 0 {
		return 0, errors.New("invalid quantity")
	}
	var frac int64
	if len(parts) == 2 {
		f := parts[1]
		if len(f) > 3 {
			return 0, errors.New("at most 3 decimal places supported for quantity")
		}
		for len(f) < 3 {
			f += "0"
		}
		if f != "" {
			frac, err = strconv.ParseInt(f, 10, 64)
			if err != nil || frac < 0 {
				return 0, errors.New("invalid quantity decimals")
			}
		}
	}
	val := whole*1000 + frac
	if val <= 0 {
		return 0, errors.New("quantity must be greater than zero")
	}
	return val, nil
}

// FormatQtyMilli formats milli-units cleanly for display (e.g. 1000 -> "1", 1500 -> "1,5" in fi or "1.5" in en).
func FormatQtyMilli(qtyMilli int64, lang string) string {
	sign := ""
	if qtyMilli < 0 {
		sign = "-"
	}
	whole := qtyMilli / 1000
	rem := qtyMilli % 1000
	if whole < 0 {
		whole = -whole
	}
	if rem < 0 {
		rem = -rem
	}
	if rem == 0 {
		return sign + strconv.FormatInt(whole, 10)
	}
	sep := "."
	if lang == "fi" {
		sep = ","
	}
	frac := fmt.Sprintf("%03d", rem)
	frac = strings.TrimRight(frac, "0")
	return fmt.Sprintf("%s%d%s%s", sign, whole, sep, frac)
}
