package invoicing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	ErrProductNotFound = errors.New("product not found")
	ErrInvalidProduct  = errors.New("invalid product")
	ErrProductInactive = errors.New("product is archived")
)

type ProductInput struct {
	Name              string `json:"name"`
	Description       string `json:"description"`
	SaleAccountID     *int64 `json:"sale_account_id"`
	PurchaseAccountID *int64 `json:"purchase_account_id"`
	ledger.VATDefault
	Unit           string `json:"unit"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	Active         bool   `json:"active"`
}

type Product struct {
	ID int64 `json:"id"`
	ProductInput
}

const productColumns = `id, name, description, sale_account_id, purchase_account_id,
	vat_treatment, vat_rate_family, unit, unit_price_cents, active`

func (p *Product) scan(scan func(...any) error) error {
	return scan(&p.ID, &p.Name, &p.Description, &p.SaleAccountID, &p.PurchaseAccountID,
		&p.Treatment, &p.RateFamily, &p.Unit, &p.UnitPriceCents, &p.Active)
}

func ListProducts(ctx context.Context, q ledger.Querier, includeArchived bool) ([]Product, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+productColumns+` FROM products WHERE active OR ? ORDER BY name COLLATE NOCASE, id`, includeArchived)
	if err != nil {
		return nil, fmt.Errorf("list products: %w", err)
	}
	defer rows.Close()
	out := []Product{}
	for rows.Next() {
		var p Product
		if err := p.scan(rows.Scan); err != nil {
			return nil, fmt.Errorf("scan product: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func GetProduct(ctx context.Context, q ledger.Querier, id int64) (Product, error) {
	var p Product
	err := p.scan(q.QueryRowContext(ctx, `SELECT `+productColumns+` FROM products WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Product{}, ErrProductNotFound
	}
	if err != nil {
		return Product{}, fmt.Errorf("get product: %w", err)
	}
	return p, nil
}

// SaveProduct creates (id=0) or replaces a product. A pure archive can be done
// even if one of its accounts has since been archived.
func SaveProduct(ctx context.Context, db *sql.DB, id int64, in ProductInput, userID *int64) (Product, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Product{}, fmt.Errorf("begin product save: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.Unit = strings.TrimSpace(in.Unit)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 200 || utf8.RuneCountInString(in.Description) > 300 || utf8.RuneCountInString(in.Unit) > 32 ||
		in.UnitPriceCents < 0 || (in.SaleAccountID == nil && in.PurchaseAccountID == nil) {
		return Product{}, ErrInvalidProduct
	}
	if vatErr := in.Validate(in.SaleAccountID != nil, in.PurchaseAccountID != nil); vatErr != nil {
		return Product{}, vatErr
	}
	var old Product
	if id != 0 {
		old, err = GetProduct(ctx, tx, id)
		if err != nil {
			return Product{}, err
		}
	}
	if in.SaleAccountID != nil && (in.Active || !sameProductAccount(old.SaleAccountID, in.SaleAccountID)) {
		acc, accErr := ledger.GetAccountByID(ctx, tx, *in.SaleAccountID)
		if accErr != nil {
			return Product{}, accErr
		}
		if roleErr := ledger.CheckSalesAccount(acc); roleErr != nil {
			return Product{}, roleErr
		}
	}
	if in.PurchaseAccountID != nil && (in.Active || !sameProductAccount(old.PurchaseAccountID, in.PurchaseAccountID)) {
		acc, accErr := ledger.GetAccountByID(ctx, tx, *in.PurchaseAccountID)
		if accErr != nil {
			return Product{}, accErr
		}
		if roleErr := ledger.CheckCostAccount(acc); roleErr != nil {
			return Product{}, roleErr
		}
	}
	args := []any{in.Name, in.Description, in.SaleAccountID, in.PurchaseAccountID, in.Treatment, in.RateFamily,
		in.Unit, in.UnitPriceCents, in.Active}
	action := "product_updated"
	if id == 0 {
		action = "product_created"
		err = tx.QueryRowContext(ctx, `INSERT INTO products (name, description, sale_account_id, purchase_account_id,
			vat_treatment, vat_rate_family, unit, unit_price_cents, active) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, args...).Scan(&id)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE products SET name=?, description=?, sale_account_id=?, purchase_account_id=?,
			vat_treatment=?, vat_rate_family=?, unit=?, unit_price_cents=?, active=? WHERE id=?`, append(args, id)...)
	}
	if err != nil {
		return Product{}, fmt.Errorf("save product: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, userID, action, "products", &id, fmt.Sprintf("%s (active=%t)", in.Name, in.Active)); err != nil {
		return Product{}, err
	}
	if err := tx.Commit(); err != nil {
		return Product{}, fmt.Errorf("commit product save: %w", err)
	}
	return Product{ID: id, ProductInput: in}, nil
}

func sameProductAccount(a, b *int64) bool { return a != nil && b != nil && *a == *b }

// LineDefaults is a copyable preview. It is never consulted when existing lines are read or issued.
type LineDefaults struct {
	AccountID      int64  `json:"account_id"`
	Description    string `json:"description"`
	Unit           string `json:"unit"`
	UnitPriceCents int64  `json:"unit_price_cents"`
	VATCode        string `json:"vat_code"`
	VATRateBP      int    `json:"vat_rate_bp"`
	RateFamily     string `json:"rate_family"`
}

// ProductLineDefaults resolves an active product at the line's tax point.
func ProductLineDefaults(ctx context.Context, q ledger.Querier, id int64, purchase bool, date time.Time) (LineDefaults, error) {
	p, err := GetProduct(ctx, q, id)
	if err != nil {
		return LineDefaults{}, err
	}
	if !p.Active {
		return LineDefaults{}, ErrProductInactive
	}
	accountID, check := p.SaleAccountID, ledger.CheckSalesAccount
	if purchase {
		accountID, check = p.PurchaseAccountID, ledger.CheckCostAccount
	}
	if accountID == nil {
		return LineDefaults{}, fmt.Errorf("%w: product has no account for this invoice direction", ErrInvalidProduct)
	}
	acc, err := ledger.GetAccountByID(ctx, q, *accountID)
	if err != nil {
		return LineDefaults{}, err
	}
	if roleErr := check(acc); roleErr != nil {
		return LineDefaults{}, roleErr
	}
	def := p.VATDefault
	if def.Treatment == "" {
		def = acc.VATDefault
	}
	if def.Treatment == "" {
		def = ledger.VATDefault{Treatment: tax.TreatmentDomestic, RateFamily: string(tax.RateStandard)}
	}
	vat, err := tax.ResolveVATDefault(def, purchase, date)
	if err != nil {
		return LineDefaults{}, err
	}
	desc := p.Description
	if desc == "" {
		desc = p.Name
	}
	return LineDefaults{AccountID: acc.ID, Description: desc, Unit: p.Unit, UnitPriceCents: p.UnitPriceCents,
		VATCode: string(vat.Code), VATRateBP: vat.RateBP, RateFamily: def.RateFamily}, nil
}
