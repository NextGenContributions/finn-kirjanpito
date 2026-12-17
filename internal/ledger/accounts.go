package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrAccountNotFound indicates no account matched the requested code or ID.
	ErrAccountNotFound = errors.New("account not found")
	// ErrSystemAccount indicates an operation not permitted on a system account.
	ErrSystemAccount = errors.New("system account cannot be archived")
	// ErrAccountNonZeroBalance indicates an account still has a non-zero balance and cannot be archived.
	ErrAccountNonZeroBalance = errors.New("account has non-zero balance and cannot be archived")
	// ErrInvalidAccount indicates malformed account creation fields.
	ErrInvalidAccount = errors.New("invalid account input")
	// ErrAccountRole indicates an account that cannot be used in the requested posting role.
	ErrAccountRole = errors.New("account cannot be used in this role")
)

// RequirePostingAccount loads an account used by an automatic posting role and
// refuses archived accounts instead of posting to them silently.
func RequirePostingAccount(ctx context.Context, q Querier, code string) (Account, error) {
	a, err := GetAccountByCode(ctx, q, code)
	if err != nil {
		return Account{}, err
	}
	if a.Archived {
		return Account{}, fmt.Errorf("%w: %s", ErrArchivedAccount, a.Code)
	}
	return a, nil
}

// CheckCostAccount validates the expense or asset account of a purchase line.
// Control accounts (receivables, payables, VAT, bank, equity, system roles) are refused.
func CheckCostAccount(a Account) error {
	if err := a.checkLineAccount(); err != nil {
		return err
	}
	if (a.Role != RoleExpense && a.Role != RoleAsset && a.Role != RoleFixed) || a.PMAGroup == "cash" || a.IsSystem || a.IsVATAccount {
		return fmt.Errorf("%w: %s %s is not an expense or asset account for purchases", ErrAccountRole, a.Code, a.NameEN)
	}
	return nil
}

// CheckSalesAccount validates a user-selected revenue account.
func CheckSalesAccount(a Account) error {
	if err := a.checkLineAccount(); err != nil {
		return err
	}
	if (a.Role != RoleSales && a.Role != RoleRevenue) || a.IsVATAccount {
		return fmt.Errorf("%w: %s is not a revenue account for sales", ErrAccountRole, a.Code)
	}
	return nil
}

func (a Account) checkLineAccount() error {
	if a.Archived {
		return fmt.Errorf("%w: %s", ErrArchivedAccount, a.Code)
	}
	return ValidateChartMappings([]ChartMapping{{a.Code, a.Type, a.Role, a.PMAGroup}})
}

// JournalControl accounts are posted to only by their source workflows.
// Bank and ordinary equity accounts are valid journal counterparts.
func (a Account) JournalControl() bool {
	return a.Role == RoleAR || a.Role == RoleAP || a.Role == RoleResult
}

// Account represents a row in the chart of accounts.
type Account struct {
	ID       int64
	Code     string
	NameFI   string
	NameEN   string
	Type     string
	PMAGroup string
	AccountSettings
	IsVATAccount bool
	IsBank       bool
	IsSystem     bool
	Archived     bool
}

type AccountSettings struct {
	Role               AccountRole `json:"role"`
	DefaultDescription string      `json:"default_description"`
	VATDefault
}

// Name returns the account name in the requested language ("fi" or "en").
func (a Account) Name(lang string) string {
	if lang == "fi" {
		return a.NameFI
	}
	return a.NameEN
}

// AccountWithBalance pairs an Account with its posted debit/credit totals and net balance.
type AccountWithBalance struct {
	Account
	DebitCents   int64
	CreditCents  int64
	BalanceCents int64 // debit - credit for asset/expense; credit - debit for liability/equity/income
}

// CreateAccountInput holds parameters for adding a custom account.
type CreateAccountInput struct {
	Code     string
	NameFI   string
	NameEN   string
	Type     string
	PMAGroup string
	AccountSettings
}

const accountColumns = `a.id, a.code, a.name_fi, a.name_en, a.type, a.pma_group, a.role,
	a.default_description, a.default_vat_treatment, a.default_vat_rate_family,
	` + VATAccountsSQL + `, (a.role = 'bank'), a.is_system, a.archived`

func (a *Account) scanFields() []any {
	return []any{&a.ID, &a.Code, &a.NameFI, &a.NameEN, &a.Type, &a.PMAGroup, &a.Role,
		&a.DefaultDescription, &a.Treatment, &a.RateFamily,
		&a.IsVATAccount, &a.IsBank, &a.IsSystem, &a.Archived}
}

// ListAccounts returns all accounts ordered by code, optionally including archived accounts,
// along with their cumulative debit/credit totals.
func ListAccounts(ctx context.Context, q Querier, includeArchived bool) ([]AccountWithBalance, error) {
	where := ""
	if !includeArchived {
		where = "WHERE a.archived = 0"
	}
	query := fmt.Sprintf(`
		SELECT `+accountColumns+`,
		       COALESCE(SUM(p.debit_cents), 0), COALESCE(SUM(p.credit_cents), 0)
		FROM accounts a
		LEFT JOIN postings p ON p.account_id = a.id
		%s
		GROUP BY a.id
		ORDER BY a.code ASC
	`, where)

	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	defer rows.Close()

	var out []AccountWithBalance
	for rows.Next() {
		var row AccountWithBalance
		if scanErr := rows.Scan(append(row.scanFields(), &row.DebitCents, &row.CreditCents)...); scanErr != nil {
			return nil, fmt.Errorf("scan account: %w", scanErr)
		}
		row.BalanceCents = naturalBalance(row.Type, row.DebitCents, row.CreditCents)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accounts: %w", err)
	}
	return out, nil
}

// GetAccountByCode loads an account by its unique code (e.g. "1910").
func GetAccountByCode(ctx context.Context, q Querier, code string) (Account, error) {
	var a Account
	err := q.QueryRowContext(
		ctx,
		`SELECT `+accountColumns+` FROM accounts a WHERE code = ?`,
		strings.TrimSpace(code),
	).Scan(a.scanFields()...)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Account{}, fmt.Errorf("%w: %s", ErrAccountNotFound, code)
		}
		return Account{}, fmt.Errorf("get account %s: %w", code, err)
	}
	return a, nil
}

// GetAccountByID loads an account by primary key.
func GetAccountByID(ctx context.Context, q Querier, id int64) (Account, error) {
	var a Account
	err := q.QueryRowContext(
		ctx,
		`SELECT `+accountColumns+` FROM accounts a WHERE id = ?`,
		id,
	).Scan(a.scanFields()...)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Account{}, ErrAccountNotFound
		}
		return Account{}, fmt.Errorf("get account %d: %w", id, err)
	}
	return a, nil
}

// CreateAccount adds a custom non-system account and writes an audit log entry.
func CreateAccount(ctx context.Context, db *sql.DB, in CreateAccountInput, userID *int64) (int64, error) {
	code := strings.TrimSpace(in.Code)
	nameFI := strings.TrimSpace(in.NameFI)
	nameEN := strings.TrimSpace(in.NameEN)
	accType := strings.TrimSpace(in.Type)
	pma := strings.TrimSpace(in.PMAGroup)

	if len(code) < 3 || len(code) > 10 || !isDigits(code) {
		return 0, fmt.Errorf("%w: code must be 3-10 digits", ErrInvalidAccount)
	}
	if nameFI == "" || nameEN == "" {
		return 0, fmt.Errorf("%w: Finnish and English names required", ErrInvalidAccount)
	}
	if !isValidAccountType(accType) {
		return 0, fmt.Errorf("%w: invalid account type %q", ErrInvalidAccount, accType)
	}
	if pma == "" && in.Role == "" {
		pma = defaultPMAGroup(accType)
	}
	if in.Role == "" {
		in.Role = defaultRole(accType, pma)
	}
	if err := validateAccountSettings(code, accType, pma, in.AccountSettings); err != nil {
		return 0, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin create account: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO accounts (code, name_fi, name_en, type, pma_group, role, default_description,
			default_vat_treatment, default_vat_rate_family, is_vat_account, is_bank)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		code, nameFI, nameEN, accType, pma, in.Role, strings.TrimSpace(in.DefaultDescription), in.Treatment, in.RateFamily,
		in.Role == RoleVATInput || in.Role == RoleVATOutput, in.Role == RoleBank,
	)
	if err != nil {
		return 0, fmt.Errorf("insert account: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("account last insert id: %w", err)
	}
	if err := WriteAudit(ctx, tx, userID, "account_created", "accounts", &id, code+" "+nameEN); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit create account: %w", err)
	}
	return id, nil
}

func validateAccountSettings(code, accType, group string, settings AccountSettings) error {
	if err := ValidateChartMappings([]ChartMapping{{code, accType, settings.Role, group}}); err != nil {
		return err
	}
	if settings.Role == RoleVATInput || settings.Role == RoleVATOutput {
		if settings.Treatment != "" && settings.Treatment != "domestic" {
			return ErrVATDefault
		}
	}
	purchase := settings.Role == RoleExpense || settings.Role == RoleFixed || settings.Role == RoleAsset || settings.Role == RoleVATInput
	return settings.Validate(!purchase, purchase)
}

// UpdateAccountSettings changes the chart mapping and prospective line defaults atomically.
func UpdateAccountSettings(ctx context.Context, db *sql.DB, id int64, group string, settings AccountSettings, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := RequireAdmin(ctx, tx, userID); roleErr != nil {
		return roleErr
	}
	acc, err := GetAccountByID(ctx, tx, id)
	if err != nil {
		return err
	}
	if acc.IsSystem && acc.Role != settings.Role {
		return fmt.Errorf("%w: system account %s role is reserved", ErrAccountRole, acc.Code)
	}
	if acc.Role != settings.Role && (acc.IsVATAccount || settings.Role == RoleVATInput || settings.Role == RoleVATOutput) {
		var used bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM postings WHERE account_id = ?)`, id).Scan(&used); err != nil {
			return fmt.Errorf("check existing VAT account postings: %w", err)
		}
		if used {
			return fmt.Errorf("%w: cannot reclassify the VAT role of posted account %s", ErrAccountRole, acc.Code)
		}
	}
	settings.DefaultDescription = strings.TrimSpace(settings.DefaultDescription)
	if err := validateAccountSettings(acc.Code, acc.Type, group, settings); err != nil {
		return err
	}
	if acc.AccountSettings == settings && acc.PMAGroup == group {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET pma_group = ?, role = ?, default_description = ?,
		default_vat_treatment = ?, default_vat_rate_family = ?, is_vat_account = ?, is_bank = ? WHERE id = ?`,
		group, settings.Role, settings.DefaultDescription, settings.Treatment, settings.RateFamily,
		settings.Role == RoleVATInput || settings.Role == RoleVATOutput, settings.Role == RoleBank, id); err != nil {
		return fmt.Errorf("update account settings: %w", err)
	}
	detail := fmt.Sprintf("%s: role %q -> %q; PMA group %q -> %q; description %q -> %q; VAT treatment %q -> %q; VAT rate family %q -> %q",
		acc.Code, acc.Role, settings.Role, acc.PMAGroup, group, acc.DefaultDescription, settings.DefaultDescription,
		acc.Treatment, settings.Treatment, acc.RateFamily, settings.RateFamily)
	if err := WriteAudit(ctx, tx, userID, "account_settings_updated", "accounts", &id, detail); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account settings: %w", err)
	}
	return nil
}

// ArchiveAccount archives (or unarchives) a non-system account after checking it has a zero balance.
func ArchiveAccount(ctx context.Context, db *sql.DB, id int64, archived bool, userID *int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin archive account: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	acc, err := GetAccountByID(ctx, tx, id)
	if err != nil {
		return err
	}
	if archived && acc.IsSystem {
		return ErrSystemAccount
	}

	if archived {
		var debit, credit int64
		if scanErr := tx.QueryRowContext(
			ctx,
			`SELECT COALESCE(SUM(debit_cents), 0), COALESCE(SUM(credit_cents), 0) FROM postings WHERE account_id = ?`,
			id,
		).Scan(&debit, &credit); scanErr != nil {
			return fmt.Errorf("check account balance: %w", scanErr)
		}
		if debit != credit {
			return ErrAccountNonZeroBalance
		}
	}

	archInt := 0
	action := "account_unarchived"
	if archived {
		archInt = 1
		action = "account_archived"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET archived = ? WHERE id = ?`, archInt, id); err != nil {
		return fmt.Errorf("update account archived: %w", err)
	}
	if err := WriteAudit(ctx, tx, userID, action, "accounts", &id, acc.Code); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit archive account: %w", err)
	}
	return nil
}

func naturalBalance(accType string, debit, credit int64) int64 {
	switch accType {
	case "asset", "expense":
		return debit - credit
	default:
		return credit - debit
	}
}

func isValidAccountType(t string) bool {
	switch t {
	case "asset", "liability", "equity", "income", "expense":
		return true
	default:
		return false
	}
}

func defaultPMAGroup(accType string) string {
	switch accType {
	case "asset":
		return "receivables"
	case "liability":
		return "liabilities_short"
	case "equity":
		return "retained_earnings"
	case "income":
		return "other_income"
	case "expense":
		return "other_expenses"
	default:
		return ""
	}
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
