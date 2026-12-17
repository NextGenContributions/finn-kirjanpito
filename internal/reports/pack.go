package reports

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

var (
	// ErrPackReviewRequired indicates the seal did not name the reviewed statements pack.
	ErrPackReviewRequired = errors.New("review the statements pack and pass its review digest to seal")
	// ErrPackStale indicates the books, notes or attestations changed after the pack was reviewed.
	ErrPackStale = errors.New("the statements pack changed after it was reviewed; review it again")
	// ErrInvalidSignOff indicates missing or invalid sign-off evidence.
	ErrInvalidSignOff = errors.New("sign-off needs the preparer, the signing board members and a board approval date after the year end (auditor name and report date when audited)")
	// ErrNoStatementVersion indicates the year has no active sealed statement version.
	ErrNoStatementVersion = errors.New("the financial year has no sealed statement version")
	// ErrAdoptionRecorded indicates the active version already has different adoption evidence.
	ErrAdoptionRecorded = errors.New("adoption of this statement version is already recorded")
	// ErrInvalidAdoption indicates an adoption date before board approval or in the future.
	ErrInvalidAdoption = errors.New("the adoption date must be on or after board approval and not in the future")
)

// PackCompany identifies the reporting company in a pack.
type PackCompany struct {
	Name       string `json:"name"`
	BusinessID string `json:"business_id"`
	Address    string `json:"address"`
}

// PackNotes are the notes (liitetiedot) frozen in a pack.
type PackNotes struct {
	AccountingPrinciples string `json:"accounting_principles"`
	Commitments          string `json:"commitments"`
	RelatedPartyNotes    string `json:"related_party_notes"`
	AuditorNote          string `json:"auditor_note"`
	EmployeeAvg          int    `json:"employee_avg"`
}

// PackComparatives are the prior financial year's statements.
type PackComparatives struct {
	Year            int                   `json:"year"`
	FYStartDate     string                `json:"fy_start_date"`
	FYEndDate       string                `json:"fy_end_date"`
	IncomeStatement IncomeStatementReport `json:"income_statement"`
	BalanceSheet    BalanceSheetReport    `json:"balance_sheet"`
	// Version is the prior year's sealed statement version, 0 when the
	// figures come from the ledger with an attestation.
	Version int `json:"version"`
}

// figures is a digest of the statement amounts only, so renaming an account
// does not count as a change of comparatives.
func (c *PackComparatives) figures() string {
	if c == nil {
		return ""
	}
	var b strings.Builder
	for _, lines := range [][]PMALine{c.IncomeStatement.Lines, c.BalanceSheet.AssetLines, c.BalanceSheet.EquityLines, c.BalanceSheet.LiabilityLines} {
		for _, l := range lines {
			fmt.Fprintf(&b, "%s=%d;", l.Key, l.AmountCents)
		}
	}
	return b.String()
}

// PackGate records a gate outcome and attestation in a pack.
type PackGate struct {
	Key               string `json:"key"`
	Status            string `json:"status"`
	Detail            string `json:"detail"`
	AttestationReason string `json:"attestation_reason,omitempty"`
	AttestedBy        string `json:"attested_by,omitempty"`
	AttestedAt        string `json:"attested_at,omitempty"`
}

// StatementPack is the reviewable tilinpäätös pack: statements, prior-year
// comparatives, notes, schedules and the close checklist.
type StatementPack struct {
	Year                 int                      `json:"year"`
	FYStartDate          string                   `json:"fy_start_date"`
	FYEndDate            string                   `json:"fy_end_date"`
	Company              PackCompany              `json:"company"`
	IncomeStatement      IncomeStatementReport    `json:"income_statement"`
	BalanceSheet         BalanceSheetReport       `json:"balance_sheet"`
	Comparatives         *PackComparatives        `json:"comparatives"`
	ComparativesSource   string                   `json:"comparatives_source"`
	Notes                PackNotes                `json:"notes"`
	Assets               []AssetView              `json:"assets"`
	Accruals             []ledger.AccrualSchedule `json:"accruals,omitempty"`
	IncomeTax            *IncomeTaxRecord         `json:"income_tax,omitempty"`
	TrialBalance         TrialBalanceReport       `json:"trial_balance"`
	Gates                []PackGate               `json:"gates"`
	DormantYear          bool                     `json:"dormant_year"`
	LedgerDigest         string                   `json:"ledger_digest"`
	BalanceSpecification *BalanceSpecification    `json:"private_balance_specification,omitempty"`
}

// figures returns the statement amounts digest of the pack's own year.
func (p StatementPack) figures() string {
	c := PackComparatives{IncomeStatement: p.IncomeStatement, BalanceSheet: p.BalanceSheet}
	return c.figures()
}

// SignOff is the sign-off evidence frozen with a statement version.
type SignOff struct {
	Preparer        string `json:"preparer"`
	Signatories     string `json:"signatories"`
	BoardApprovedOn string `json:"board_approved_on"`
	Audited         bool   `json:"audited"`
	AuditorName     string `json:"auditor_name"`
	AuditorReportOn string `json:"auditor_report_on"`
	// DormantAttestation is set for a year with nothing to close.
	DormantAttestation string `json:"dormant_attestation"`
}

// SealedPack is the immutable content of a statement version.
type SealedPack struct {
	StatementPack
	SignOff SignOff `json:"sign_off"`
}

// Adoption records the general meeting's adoption of a version.
type Adoption struct {
	AdoptedOn  string `json:"adopted_on"`
	Note       string `json:"note"`
	RecordedBy string `json:"recorded_by"`
	RecordedAt string `json:"recorded_at"`
}

// StatementVersion is one sealed, immutable statement version of a year.
type StatementVersion struct {
	ID               int64      `json:"id"`
	Year             int        `json:"year"`
	Version          int        `json:"version"`
	FYStartDate      string     `json:"fy_start_date"`
	FYEndDate        string     `json:"fy_end_date"`
	LedgerDigest     string     `json:"ledger_digest"`
	StatementsHash   string     `json:"statements_hash"`
	ComparativesHash string     `json:"comparatives_hash"`
	NotesHash        string     `json:"notes_hash"`
	ReviewDigest     string     `json:"review_digest"`
	SignOffHash      string     `json:"signoff_hash"`
	PackHash         string     `json:"pack_hash"`
	SignOff          SignOff    `json:"sign_off"`
	CreatedBy        string     `json:"created_by"`
	CreatedAt        string     `json:"created_at"`
	Superseded       bool       `json:"superseded"`
	SupersededAt     string     `json:"superseded_at,omitempty"`
	SupersedeReason  string     `json:"supersede_reason,omitempty"`
	Adoption         *Adoption  `json:"adoption"`
	Verified         bool       `json:"verified"`
	Pack             SealedPack `json:"-"`
}

func hashJSON(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode for hash: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// ReviewDigest identifies exactly the reviewed pack content.
func (p StatementPack) ReviewDigest() (string, error) { return hashJSON(p) }

// ledgerDigest hashes every journal line dated up to end, so any posting that
// could change the statements or comparatives changes the digest.
func ledgerDigest(ctx context.Context, q ledger.Querier, end string) (string, error) {
	rows, err := q.QueryContext(ctx, `SELECT j.id, j.date, j.source_type, COALESCE(j.source_id, 0), j.description,
		p.id, p.account_id, p.debit_cents, p.credit_cents
		FROM journal_entries j JOIN postings p ON p.entry_id = j.id
		WHERE j.date <= ? ORDER BY j.id, p.id`, end)
	if err != nil {
		return "", fmt.Errorf("ledger digest: %w", err)
	}
	defer rows.Close()
	h := sha256.New()
	for rows.Next() {
		var jid, sid, pid, acc, debit, credit int64
		var date, source, desc string
		if err := rows.Scan(&jid, &date, &source, &sid, &desc, &pid, &acc, &debit, &credit); err != nil {
			return "", fmt.Errorf("scan ledger digest: %w", err)
		}
		fmt.Fprintf(h, "%d|%s|%s|%d|%q|%d|%d|%d|%d\n", jid, date, source, sid, desc, pid, acc, debit, credit)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("iterate ledger digest: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// buildComparatives computes the statements of fyYear from the ledger.
func buildComparatives(ctx context.Context, q ledger.Querier, fyYear, fyStartMonth int) (*PackComparatives, error) {
	start, end := tax.FinancialYearBounds(fyYear, fyStartMonth)
	c := &PackComparatives{Year: fyYear, FYStartDate: start.Format(time.DateOnly), FYEndDate: end.Format(time.DateOnly)}
	var err error
	if c.IncomeStatement, err = PMAIncomeStatement(ctx, q, c.FYStartDate, c.FYEndDate); err != nil {
		return nil, err
	}
	if c.BalanceSheet, err = PMABalanceSheet(ctx, q, c.FYEndDate); err != nil {
		return nil, err
	}
	return c, nil
}

// BuildStatementPack assembles the live statements pack of fyYear and its
// review digest. It never writes and never records a filing.
func BuildStatementPack(ctx context.Context, q ledger.Querier, fyYear int, now time.Time) (StatementPack, Readiness, string, error) {
	type result struct {
		pack      StatementPack
		readiness Readiness
		digest    string
	}
	out, err := reportSnapshot(ctx, q, func(q ledger.Querier) (result, error) {
		p, rd, digest, err := buildStatementPack(ctx, q, fyYear, now)
		return result{p, rd, digest}, err
	})
	return out.pack, out.readiness, out.digest, err
}

func buildStatementPack(ctx context.Context, q ledger.Querier, fyYear int, now time.Time) (StatementPack, Readiness, string, error) {
	rd, err := getReadiness(ctx, q, fyYear, now)
	if err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	comp, err := invoicing.LoadCompanyProfile(ctx, q)
	if err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	p := StatementPack{
		Year: fyYear, FYStartDate: rd.FYStartDate, FYEndDate: rd.FYEndDate,
		Company:              PackCompany{Name: comp.Name, BusinessID: comp.BusinessID, Address: comp.Address},
		ComparativesSource:   rd.ComparativesSource,
		DormantYear:          rd.DormantYear,
		BalanceSpecification: rd.balanceSpec,
	}
	if p.IncomeStatement, err = PMAIncomeStatement(ctx, q, p.FYStartDate, p.FYEndDate); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	if p.BalanceSheet, err = PMABalanceSheet(ctx, q, p.FYEndDate); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	if p.TrialBalance, err = BuildTrialBalance(ctx, q, p.FYEndDate); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	if p.Assets, err = ListAssets(ctx, q, fyYear, p.FYStartDate, p.FYEndDate); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	if p.Accruals, err = ledger.ListAccruals(ctx, q, 0, p.FYStartDate, p.FYEndDate); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	if p.IncomeTax, err = ActiveIncomeTaxRecord(ctx, q, fyYear); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	switch rd.ComparativesSource {
	case ComparativesSealedVersion:
		prior, priorErr := GetActiveStatementVersion(ctx, q, fyYear-1)
		if priorErr != nil {
			return StatementPack{}, Readiness{}, "", priorErr
		}
		if prior != nil {
			p.Comparatives = &PackComparatives{
				Year: prior.Year, FYStartDate: prior.FYStartDate, FYEndDate: prior.FYEndDate,
				IncomeStatement: prior.Pack.IncomeStatement, BalanceSheet: prior.Pack.BalanceSheet, Version: prior.Version,
			}
		}
	case ComparativesLedger:
		if p.Comparatives, err = buildComparatives(ctx, q, fyYear-1, comp.FYStartMonth); err != nil {
			return StatementPack{}, Readiness{}, "", err
		}
	case ComparativesOpening:
		if p.Comparatives, _, err = openingComparatives(ctx, q, fyYear, comp.FYStartMonth); err != nil {
			return StatementPack{}, Readiness{}, "", err
		}
	}
	notes, err := GetYearEndNotes(ctx, q, fyYear)
	if err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	p.Notes = PackNotes{
		AccountingPrinciples: notes.AccountingPrinciples, Commitments: notes.Commitments,
		RelatedPartyNotes: notes.RelatedPartyNotes, AuditorNote: notes.AuditorNote, EmployeeAvg: notes.EmployeeAvg,
	}
	for _, g := range rd.Gates {
		pg := PackGate{Key: g.Key, Status: g.Status, Detail: g.Detail}
		if g.Status == GateAttested && g.Attestation != nil {
			pg.AttestationReason, pg.AttestedBy, pg.AttestedAt = g.Attestation.Reason, g.Attestation.AttestedBy, g.Attestation.AttestedAt
		}
		p.Gates = append(p.Gates, pg)
	}
	if p.LedgerDigest, err = ledgerDigest(ctx, q, p.FYEndDate); err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	digest, err := p.ReviewDigest()
	if err != nil {
		return StatementPack{}, Readiness{}, "", err
	}
	return p, rd, digest, nil
}

func validDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// normalizeSignOff validates sign-off evidence for a year ending fyEnd.
func normalizeSignOff(in SealInput, fyEnd, today string) (SignOff, error) {
	s := SignOff{
		Preparer:        strings.TrimSpace(in.Preparer),
		Signatories:     strings.TrimSpace(in.Signatories),
		BoardApprovedOn: strings.TrimSpace(in.BoardApprovedOn),
		Audited:         in.Audited,
		AuditorName:     strings.TrimSpace(in.AuditorName),
		AuditorReportOn: strings.TrimSpace(in.AuditorReportOn),
	}
	if s.Preparer == "" || s.Signatories == "" || len(s.Preparer) > 200 || len(s.Signatories) > 1000 ||
		!validDate(s.BoardApprovedOn) || s.BoardApprovedOn < fyEnd || s.BoardApprovedOn > today {
		return SignOff{}, ErrInvalidSignOff
	}
	if !s.Audited {
		s.AuditorName, s.AuditorReportOn = "", ""
	} else if s.AuditorName == "" || len(s.AuditorName) > 200 || !validDate(s.AuditorReportOn) || s.AuditorReportOn < fyEnd || s.AuditorReportOn > today {
		return SignOff{}, ErrInvalidSignOff
	}
	return s, nil
}

// insertStatementVersion freezes the reviewed pack and sign-off as the next
// version of fyYear, bound to the seal row.
func insertStatementVersion(ctx context.Context, tx *sql.Tx, sealID int64, pack StatementPack, reviewDigest string, so SignOff, userID *int64) (int64, int, string, error) {
	sealed := SealedPack{StatementPack: pack, SignOff: so}
	raw, err := json.Marshal(sealed)
	if err != nil {
		return 0, 0, "", fmt.Errorf("encode statement pack: %w", err)
	}
	sum := sha256.Sum256(raw)
	packHash := hex.EncodeToString(sum[:])
	statementsHash, err := hashJSON(struct {
		IS IncomeStatementReport `json:"income_statement"`
		BS BalanceSheetReport    `json:"balance_sheet"`
	}{pack.IncomeStatement, pack.BalanceSheet})
	if err != nil {
		return 0, 0, "", err
	}
	comparativesHash, err := hashJSON(pack.Comparatives)
	if err != nil {
		return 0, 0, "", err
	}
	notesHash, err := hashJSON(pack.Notes)
	if err != nil {
		return 0, 0, "", err
	}
	signoffHash, err := hashJSON(so)
	if err != nil {
		return 0, 0, "", err
	}
	var version int
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM statement_versions WHERE year = ?`, pack.Year).Scan(&version); err != nil {
		return 0, 0, "", fmt.Errorf("next statement version: %w", err)
	}
	audited := 0
	if so.Audited {
		audited = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO statement_versions (year, version, seal_id, start_date, end_date,
		ledger_digest, statements_hash, comparatives_hash, notes_hash, review_digest, signoff_hash, pack_hash, pack_json,
		preparer, signatories, board_approved_on, audited, auditor_name, auditor_report_on, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		pack.Year, version, sealID, pack.FYStartDate, pack.FYEndDate,
		pack.LedgerDigest, statementsHash, comparativesHash, notesHash, reviewDigest, signoffHash, packHash, string(raw),
		so.Preparer, so.Signatories, so.BoardApprovedOn, audited, so.AuditorName, so.AuditorReportOn, userID,
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, 0, "", fmt.Errorf("insert statement version: %w", err)
	}
	id, _ := res.LastInsertId()
	return id, version, packHash, nil
}

const statementVersionColumns = `v.id, v.year, v.version, v.start_date, v.end_date, v.ledger_digest, v.statements_hash,
	v.comparatives_hash, v.notes_hash, v.review_digest, v.signoff_hash, v.pack_hash, v.pack_json, v.preparer, v.signatories,
	v.board_approved_on, v.audited, v.auditor_name, v.auditor_report_on, COALESCE(u.name, ''), v.created_at,
	COALESCE(v.superseded_at, ''), v.supersede_reason,
	a.adopted_on, COALESCE(a.note, ''), COALESCE(au.name, ''), COALESCE(a.recorded_at, '')`

const statementVersionJoins = ` FROM statement_versions v
	LEFT JOIN users u ON u.id = v.created_by
	LEFT JOIN statement_adoptions a ON a.version_id = v.id
	LEFT JOIN users au ON au.id = a.recorded_by`

func scanStatementVersion(scan func(...any) error) (StatementVersion, error) {
	var v StatementVersion
	var packJSON string
	var audited int
	var adoptedOn sql.NullString
	var adoptNote, adoptBy, adoptAt string
	if err := scan(&v.ID, &v.Year, &v.Version, &v.FYStartDate, &v.FYEndDate, &v.LedgerDigest, &v.StatementsHash,
		&v.ComparativesHash, &v.NotesHash, &v.ReviewDigest, &v.SignOffHash, &v.PackHash, &packJSON, &v.SignOff.Preparer,
		&v.SignOff.Signatories, &v.SignOff.BoardApprovedOn, &audited, &v.SignOff.AuditorName, &v.SignOff.AuditorReportOn,
		&v.CreatedBy, &v.CreatedAt, &v.SupersededAt, &v.SupersedeReason, &adoptedOn, &adoptNote, &adoptBy, &adoptAt); err != nil {
		return StatementVersion{}, err
	}
	v.SignOff.Audited = audited == 1
	v.Superseded = v.SupersededAt != ""
	if adoptedOn.Valid {
		v.Adoption = &Adoption{AdoptedOn: adoptedOn.String, Note: adoptNote, RecordedBy: adoptBy, RecordedAt: adoptAt}
	}
	sum := sha256.Sum256([]byte(packJSON))
	v.Verified = hex.EncodeToString(sum[:]) == v.PackHash
	if err := json.Unmarshal([]byte(packJSON), &v.Pack); err != nil {
		return StatementVersion{}, fmt.Errorf("decode statement version %d: %w", v.ID, err)
	}
	v.SignOff.DormantAttestation = v.Pack.SignOff.DormantAttestation
	return v, nil
}

// GetActiveStatementVersion returns the sealed statement version of fyYear
// that is not superseded, or nil.
func GetActiveStatementVersion(ctx context.Context, q ledger.Querier, fyYear int) (*StatementVersion, error) {
	row := q.QueryRowContext(ctx, `SELECT `+statementVersionColumns+statementVersionJoins+
		` WHERE v.year = ? AND v.superseded_at IS NULL`, fyYear)
	v, err := scanStatementVersion(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load statement version %d: %w", fyYear, err)
	}
	return &v, nil
}

// ListStatementVersions returns every statement version of fyYear, newest first.
func ListStatementVersions(ctx context.Context, q ledger.Querier, fyYear int) ([]StatementVersion, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+statementVersionColumns+statementVersionJoins+
		` WHERE v.year = ? ORDER BY v.version DESC`, fyYear)
	if err != nil {
		return nil, fmt.Errorf("list statement versions: %w", err)
	}
	defer rows.Close()
	var out []StatementVersion
	for rows.Next() {
		v, err := scanStatementVersion(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// AdoptionInput records the general meeting's adoption of the active version.
type AdoptionInput struct {
	Year      int
	AdoptedOn string
	Note      string
	UserID    *int64
}

// RecordAdoption records that the general meeting adopted the active sealed
// version. Adoption evidence is immutable; repeating it identically is a no-op.
func RecordAdoption(ctx context.Context, db *sql.DB, in AdoptionInput) error {
	in.AdoptedOn, in.Note = strings.TrimSpace(in.AdoptedOn), strings.TrimSpace(in.Note)
	if in.UserID == nil {
		return ErrActorRequired
	}
	if len(in.Note) > 1000 {
		return ErrInvalidAdoption
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record adoption: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if roleErr := ledger.RequireAdmin(ctx, tx, in.UserID); roleErr != nil {
		return roleErr
	}
	v, err := GetActiveStatementVersion(ctx, tx, in.Year)
	if err != nil {
		return err
	}
	if v == nil {
		return ErrNoStatementVersion
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if !validDate(in.AdoptedOn) || in.AdoptedOn < v.SignOff.BoardApprovedOn || in.AdoptedOn > today {
		return ErrInvalidAdoption
	}
	if v.Adoption != nil {
		if v.Adoption.AdoptedOn == in.AdoptedOn && v.Adoption.Note == in.Note {
			return tx.Commit()
		}
		return ErrAdoptionRecorded
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO statement_adoptions (version_id, adopted_on, note, recorded_by, recorded_at)
		VALUES (?, ?, ?, ?, ?)`, v.ID, in.AdoptedOn, in.Note, in.UserID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("insert adoption: %w", err)
	}
	if err := ledger.WriteAudit(ctx, tx, in.UserID, "yearend_statements_adopted", "statement_versions", &v.ID,
		fmt.Sprintf("FY %d v%d adopted %s pack %s", in.Year, v.Version, in.AdoptedOn, v.PackHash)); err != nil {
		return err
	}
	return tx.Commit()
}
