// Package invoicing implements contacts, gap-free invoice numbering, sales invoices, and purchase invoices.
package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
)

var (
	// ErrContactNotFound indicates no contact matched the requested ID.
	ErrContactNotFound = errors.New("contact not found")
	// ErrInvalidContact indicates invalid or missing contact fields.
	ErrInvalidContact = errors.New("invalid contact input")
)

// Contact represents a customer or supplier in the contacts table.
type Contact struct {
	ID         int64
	Type       string // "customer" or "supplier"
	Name       string
	BusinessID string
	VATNumber  string
	Email      string
	Address    string
	IBAN       string
	CreatedAt  string
}

// ContactInput holds editable fields for a contact.
type ContactInput struct {
	Type       string
	Name       string
	BusinessID string
	VATNumber  string
	Email      string
	Address    string
	IBAN       string
}

// ListContacts returns contacts ordered by name, optionally filtered by type ("customer" or "supplier").
func ListContacts(ctx context.Context, q ledger.Querier, contactType string) ([]Contact, error) {
	query := `SELECT id, type, name, business_id, vat_number, email, address, iban, created_at FROM contacts`
	var args []any
	if contactType == "customer" || contactType == "supplier" {
		query += ` WHERE type = ?`
		args = append(args, contactType)
	}
	query += ` ORDER BY name ASC, id ASC`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list contacts: %w", err)
	}
	defer rows.Close()

	var out []Contact
	for rows.Next() {
		var c Contact
		if scanErr := rows.Scan(&c.ID, &c.Type, &c.Name, &c.BusinessID, &c.VATNumber, &c.Email, &c.Address, &c.IBAN, &c.CreatedAt); scanErr != nil {
			return nil, fmt.Errorf("scan contact: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate contacts: %w", err)
	}
	return out, nil
}

// GetContact loads a contact by primary key.
func GetContact(ctx context.Context, q ledger.Querier, id int64) (Contact, error) {
	var c Contact
	err := q.QueryRowContext(
		ctx,
		`SELECT id, type, name, business_id, vat_number, email, address, iban, created_at FROM contacts WHERE id = ?`,
		id,
	).Scan(&c.ID, &c.Type, &c.Name, &c.BusinessID, &c.VATNumber, &c.Email, &c.Address, &c.IBAN, &c.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Contact{}, ErrContactNotFound
		}
		return Contact{}, fmt.Errorf("get contact %d: %w", id, err)
	}
	return c, nil
}

// CreateContact validates and inserts a customer or supplier contact.
func CreateContact(ctx context.Context, db *sql.DB, in ContactInput, userID *int64) (int64, error) {
	in, err := normalizeContactInput(in)
	if err != nil {
		return 0, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create contact: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO contacts (type, name, business_id, vat_number, email, address, iban, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Type, in.Name, in.BusinessID, in.VATNumber, in.Email, in.Address, in.IBAN, now,
	)
	if err != nil {
		return 0, fmt.Errorf("insert contact: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("contact last insert id: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "contact_created", "contacts", &id, in.Type+": "+in.Name); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create contact: %w", err)
	}
	return id, nil
}

// UpdateContact validates and updates an existing contact.
func UpdateContact(ctx context.Context, db *sql.DB, id int64, in ContactInput, userID *int64) error {
	in, err := normalizeContactInput(in)
	if err != nil {
		return err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update contact: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(
		ctx,
		`UPDATE contacts
		 SET type = ?, name = ?, business_id = ?, vat_number = ?, email = ?, address = ?, iban = ?
		 WHERE id = ?`,
		in.Type, in.Name, in.BusinessID, in.VATNumber, in.Email, in.Address, in.IBAN, id,
	)
	if err != nil {
		return fmt.Errorf("update contact: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrContactNotFound
	}
	if err := ledger.WriteAudit(ctx, tx, userID, "contact_updated", "contacts", &id, in.Type+": "+in.Name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update contact: %w", err)
	}
	return nil
}

// ValidBusinessID reports whether id is a well-formed Finnish business ID
// (Y-tunnus, NNNNNNN-C) whose check digit matches: weights 7,9,10,5,8,4,2,
// remainder 0 gives 0, remainder 1 is never issued, otherwise 11 − remainder.
func ValidBusinessID(id string) bool {
	id = strings.TrimSpace(id)
	if len(id) != 9 || id[7] != '-' {
		return false
	}
	weights := [7]int{7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i, w := range weights {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		sum += int(id[i]-'0') * w
	}
	if id[8] < '0' || id[8] > '9' {
		return false
	}
	check := 0
	switch rem := sum % 11; rem {
	case 0:
	case 1:
		return false
	default:
		check = 11 - rem
	}
	return int(id[8]-'0') == check
}

// NormalizeVATID upper-cases a VAT identifier, removes separators and uses
// the official EL prefix for Greece.
func NormalizeVATID(v string) string {
	s := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '.', '-', '\t':
			return -1
		}
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}
		return r
	}, strings.TrimSpace(v))
	if strings.HasPrefix(s, "GR") {
		return "EL" + s[2:]
	}
	return s
}

// ValidFinnishVATNumber reports whether vat is FI followed by the eight digits
// of a valid Y-tunnus (check digit included) and, when businessID is given,
// of that business ID.
func ValidFinnishVATNumber(vat, businessID string) bool {
	vat = NormalizeVATID(vat)
	if len(vat) != 10 || vat[:2] != "FI" || !allDigits(vat[2:]) || !ValidBusinessID(vat[2:9]+"-"+vat[9:]) {
		return false
	}
	return businessID == "" || vat[2:] == strings.ReplaceAll(strings.TrimSpace(businessID), "-", "")
}

// euVATFormats are the structural VAT identifier formats of the other EU
// member states (and XI for Northern Ireland goods). A match is a format
// check only, not a VIES confirmation that the number is registered.
var euVATFormats = map[string]*regexp.Regexp{
	"AT": regexp.MustCompile(`^U[0-9]{8}$`),
	"BE": regexp.MustCompile(`^[01][0-9]{9}$`),
	"BG": regexp.MustCompile(`^[0-9]{9,10}$`),
	"CY": regexp.MustCompile(`^[0-9]{8}[A-Z]$`),
	"CZ": regexp.MustCompile(`^[0-9]{8,10}$`),
	"DE": regexp.MustCompile(`^[0-9]{9}$`),
	"DK": regexp.MustCompile(`^[0-9]{8}$`),
	"EE": regexp.MustCompile(`^[0-9]{9}$`),
	"EL": regexp.MustCompile(`^[0-9]{9}$`),
	"ES": regexp.MustCompile(`^[0-9A-Z][0-9]{7}[0-9A-Z]$`),
	"FR": regexp.MustCompile(`^[0-9A-HJ-NP-Z]{2}[0-9]{9}$`),
	"HR": regexp.MustCompile(`^[0-9]{11}$`),
	"HU": regexp.MustCompile(`^[0-9]{8}$`),
	"IE": regexp.MustCompile(`^([0-9]{7}[A-W][A-I]?|[0-9][A-Z+*][0-9]{5}[A-W])$`),
	"IT": regexp.MustCompile(`^[0-9]{11}$`),
	"LT": regexp.MustCompile(`^([0-9]{9}|[0-9]{12})$`),
	"LU": regexp.MustCompile(`^[0-9]{8}$`),
	"LV": regexp.MustCompile(`^[0-9]{11}$`),
	"MT": regexp.MustCompile(`^[0-9]{8}$`),
	"NL": regexp.MustCompile(`^[0-9]{9}B[0-9]{2}$`),
	"PL": regexp.MustCompile(`^[0-9]{10}$`),
	"PT": regexp.MustCompile(`^[0-9]{9}$`),
	"RO": regexp.MustCompile(`^[1-9][0-9]{1,9}$`),
	"SE": regexp.MustCompile(`^[0-9]{10}01$`),
	"SI": regexp.MustCompile(`^[0-9]{8}$`),
	"SK": regexp.MustCompile(`^[0-9]{10}$`),
	"XI": regexp.MustCompile(`^([0-9]{9}|[0-9]{12}|GD[0-9]{3}|HA[0-9]{3})$`),
}

// VAT identifier problems reported by CheckEUVATID.
const (
	VATIDMissing      = "required"
	VATIDInvalid      = "invalid"
	VATIDDomestic     = "domestic"
	VATIDGoodsOnlyXI  = "goods_only"
	VATIDNotEUCountry = "not_eu"
)

// CheckEUVATID checks that a buyer VAT identifier is present and well-formed
// for an intra-EU supply: another member state's prefix and format. Finnish
// numbers are domestic sales; XI (Northern Ireland) applies to goods only.
// It returns "" when the identifier is acceptable, else a VATID* problem.
func CheckEUVATID(v string, goods bool) string {
	v = NormalizeVATID(v)
	if v == "" {
		return VATIDMissing
	}
	if len(v) < 4 {
		return VATIDInvalid
	}
	prefix, body := v[:2], v[2:]
	if prefix == "FI" {
		return VATIDDomestic
	}
	format, ok := euVATFormats[prefix]
	if !ok {
		return VATIDNotEUCountry
	}
	if prefix == "XI" && !goods {
		return VATIDGoodsOnlyXI
	}
	if !format.MatchString(body) {
		return VATIDInvalid
	}
	return ""
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func normalizeContactInput(in ContactInput) (ContactInput, error) {
	in.Type = strings.TrimSpace(in.Type)
	in.Name = strings.TrimSpace(in.Name)
	in.BusinessID = strings.TrimSpace(in.BusinessID)
	in.VATNumber = strings.TrimSpace(in.VATNumber)
	in.Email = strings.TrimSpace(in.Email)
	in.Address = strings.TrimSpace(in.Address)
	in.IBAN = strings.TrimSpace(in.IBAN)

	if in.Type != "customer" && in.Type != "supplier" {
		return ContactInput{}, fmt.Errorf("%w: type must be customer or supplier", ErrInvalidContact)
	}
	if in.Name == "" {
		return ContactInput{}, fmt.Errorf("%w: name is required", ErrInvalidContact)
	}
	return in, nil
}
