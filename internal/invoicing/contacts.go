// Package invoicing implements contacts, gap-free invoice numbering, sales invoices, and purchase invoices.
package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
