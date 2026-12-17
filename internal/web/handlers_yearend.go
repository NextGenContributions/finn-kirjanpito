package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
	"github.com/nextgencontributions/finn-kirjanpito/internal/reports"
)

type yearEndView struct {
	baseView
	Company       invoicing.CompanyProfile
	Status        reports.YearEndStatus
	Assets        []reports.AssetView
	AssetAccounts []ledger.AccountWithBalance
	DepAccounts   []ledger.AccountWithBalance
	Notes         reports.YearEndNotes
	Years         []int
	Today         string
	IsAdmin       bool
	// Staged workflow: review → readiness → statements → signoff → filing.
	Stage        string
	Stages       []yearEndStage
	Readiness    reports.Readiness
	Pack         reports.StatementPack
	ReviewDigest string
	ISLines      []packLine
	BSLines      []packLine
	PriorYear    int
	Version      *reports.StatementVersion
	Superseded   []reports.StatementVersion
	Filings      []reports.StatutoryFiling
	SignDate     string
}

type yearEndStage struct {
	Key     string
	Done    bool
	Current bool
}

// packLine is one statement line with its prior-year comparative.
type packLine struct {
	HeadingFI   string
	HelperEN    string
	AmountCents int64
	PriorCents  int64
	HasPrior    bool
	IsSubtotal  bool
	IsTotal     bool
}

type yearEndPackView struct {
	baseView
	Status      reports.YearEndStatus
	Pack        reports.StatementPack
	SignOff     *reports.SignOff
	Version     *reports.StatementVersion
	ISLines     []packLine
	AssetLines  []packLine
	EquityLines []packLine
	HasPrior    bool
	PriorYear   int
}

var yearEndStages = []string{"review", "readiness", "statements", "signoff", "filing"}

// pairLines aligns statement lines with the prior year's lines by key.
func pairLines(cur []reports.PMALine, prior *reports.PackComparatives, pick func(reports.PackComparatives) []reports.PMALine) []packLine {
	byKey := map[string]int64{}
	if prior != nil {
		for _, l := range pick(*prior) {
			byKey[l.Key] = l.AmountCents
		}
	}
	out := make([]packLine, 0, len(cur))
	for _, l := range cur {
		pl := packLine{HeadingFI: l.HeadingFI, HelperEN: l.HelperEN, AmountCents: l.AmountCents, IsSubtotal: l.IsSubtotal, IsTotal: l.IsTotal}
		if prior != nil {
			pl.PriorCents, pl.HasPrior = byKey[l.Key], true
		}
		out = append(out, pl)
	}
	return out
}

func isLines(c reports.PackComparatives) []reports.PMALine { return c.IncomeStatement.Lines }
func assetLines(c reports.PackComparatives) []reports.PMALine {
	return c.BalanceSheet.AssetLines
}
func equityLines(c reports.PackComparatives) []reports.PMALine {
	return append(append([]reports.PMALine{}, c.BalanceSheet.EquityLines...), c.BalanceSheet.LiabilityLines...)
}

// statementLines returns the income statement and balance sheet lines of p with comparatives.
func statementLines(p reports.StatementPack) (is, assets, equity []packLine) {
	own := reports.PackComparatives{IncomeStatement: p.IncomeStatement, BalanceSheet: p.BalanceSheet}
	is = pairLines(isLines(own), p.Comparatives, isLines)
	assets = pairLines(assetLines(own), p.Comparatives, assetLines)
	equity = pairLines(equityLines(own), p.Comparatives, equityLines)
	equity = append(equity, packLine{HeadingFI: "Vastattavaa yhteensä", HelperEN: "Total equity and liabilities",
		AmountCents: p.BalanceSheet.TotalEquityAndLiabilities, IsTotal: true, HasPrior: p.Comparatives != nil,
		PriorCents: priorTotal(p.Comparatives)})
	return is, assets, equity
}

func priorTotal(c *reports.PackComparatives) int64 {
	if c == nil {
		return 0
	}
	return c.BalanceSheet.TotalEquityAndLiabilities
}

func (s *Server) handleYearEndIndex(w http.ResponseWriter, r *http.Request) {
	comp, err := invoicing.LoadCompanyProfile(r.Context(), s.db)
	fyStartMonth := 1
	if err == nil {
		fyStartMonth = comp.FYStartMonth
	}
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d", currentFYYear(fyStartMonth)), http.StatusSeeOther)
}

func (s *Server) handleYearEnd(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.renderYearEnd(w, r, http.StatusOK, year, "")
}

func (s *Server) renderYearEnd(w http.ResponseWriter, r *http.Request, status int, year int, errKey string) {
	msg := ""
	if errKey != "" {
		msg = i18n.T(i18n.DetectLang(r), errKey)
	}
	s.renderYearEndMsg(w, r, status, year, msg)
}

// yearEndFail re-renders the year-end page with the message for err, or a 500.
func (s *Server) yearEndFail(w http.ResponseWriter, r *http.Request, year int, err error) {
	lang := i18n.DetectLang(r)
	var re *reports.ReadinessError
	if errors.As(err, &re) {
		labels := make([]string, 0, len(re.Failing))
		for _, g := range re.Failing {
			labels = append(labels, i18n.T(lang, "yearend.gate_"+g))
		}
		s.renderYearEndMsg(w, r, http.StatusUnprocessableEntity, year, i18n.T(lang, "yearend.err_not_ready", strings.Join(labels, "; ")))
		return
	}
	if k := yearEndErrKey(err); k != "" {
		s.renderYearEndMsg(w, r, http.StatusUnprocessableEntity, year, i18n.T(lang, k))
		return
	}
	slog.Error("year-end action", "year", year, "error", err)
	s.renderYearEndMsg(w, r, http.StatusInternalServerError, year, i18n.T(lang, "err.internal"))
}

func yearEndErrKey(err error) string {
	switch {
	case errors.Is(err, reports.ErrPackReviewRequired):
		return "yearend.err_pack_review"
	case errors.Is(err, reports.ErrPackStale):
		return "yearend.err_pack_stale"
	case errors.Is(err, reports.ErrInvalidSignOff):
		return "yearend.err_signoff"
	case errors.Is(err, reports.ErrGateNotAttestable):
		return "yearend.err_gate_not_attestable"
	case errors.Is(err, reports.ErrAttestationNotFound):
		return "yearend.err_attestation_not_found"
	case errors.Is(err, reports.ErrAttestationLength):
		return "yearend.err_attestation_length"
	case errors.Is(err, reports.ErrActorRequired):
		return "yearend.err_actor"
	case errors.Is(err, reports.ErrNoStatementVersion):
		return "yearend.err_no_version"
	case errors.Is(err, reports.ErrAdoptionRecorded):
		return "yearend.err_adoption_recorded"
	case errors.Is(err, reports.ErrInvalidAdoption):
		return "yearend.err_adoption_invalid"
	case errors.Is(err, reports.ErrInvalidFiling):
		return "yearend.err_filing_invalid"
	case errors.Is(err, reports.ErrFilingEvidenceRequired):
		return "yearend.err_filing_evidence"
	case errors.Is(err, reports.ErrFilingOrder):
		return "yearend.err_filing_order"
	case errors.Is(err, reports.ErrFilingRecorded):
		return "yearend.err_filing_recorded"
	case errors.Is(err, reports.ErrAdoptionRequired):
		return "yearend.err_adoption_required"
	case errors.Is(err, files.ErrDuplicate):
		return "vat.err_duplicate_receipt"
	case errors.Is(err, files.ErrEmptyFile), errors.Is(err, files.ErrUnsupportedType), errors.Is(err, files.ErrFileTooLarge):
		return "err.upload"
	}
	return controlErrKey(err)
}

func (s *Server) renderYearEndMsg(w http.ResponseWriter, r *http.Request, status int, year int, errMsg string) {
	lang := i18n.DetectLang(r)
	ctx := r.Context()
	fail := func(what string, err error) {
		slog.Error(what, "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
	}
	comp, err := invoicing.LoadCompanyProfile(ctx, s.db)
	if err != nil {
		fail("load company for year-end", err)
		return
	}
	st, err := reports.GetYearEndStatus(ctx, s.db, year)
	if err != nil {
		fail("get year-end status", err)
		return
	}
	assets, err := reports.ListAssets(ctx, s.db, year, st.FYStartDate, st.FYEndDate)
	if err != nil {
		fail("list year-end assets", err)
		return
	}
	notes, err := reports.GetYearEndNotes(ctx, s.db, year)
	if err != nil {
		fail("get year-end notes", err)
		return
	}
	now := time.Now().UTC()
	pack, rd, digest, err := reports.BuildStatementPack(ctx, s.db, year, now)
	if err != nil {
		fail("build statements pack", err)
		return
	}
	versions, err := reports.ListStatementVersions(ctx, s.db, year)
	if err != nil {
		fail("list statement versions", err)
		return
	}
	filings, err := reports.GetStatutoryFilings(ctx, s.db, year, now)
	if err != nil {
		fail("get statutory filings", err)
		return
	}

	allAccs, _ := ledger.ListAccounts(ctx, s.db, false)
	var assetAccs, depAccs []ledger.AccountWithBalance
	for _, a := range allAccs {
		if a.Type == "asset" && !a.IsBank && !a.IsVATAccount && a.Code != "1700" {
			assetAccs = append(assetAccs, a)
		}
		if a.Type == "expense" && (a.Code == "8000" || a.PMAGroup == "depreciation") {
			depAccs = append(depAccs, a)
		}
	}

	view := yearEndView{
		baseView:      s.newBaseView(r, "yearend.title", "yearend"),
		Company:       comp,
		Status:        st,
		Assets:        assets,
		AssetAccounts: assetAccs,
		DepAccounts:   depAccs,
		Notes:         notes,
		Years:         selectableYears(year),
		Today:         todayISO(),
		Readiness:     rd,
		Pack:          pack,
		ReviewDigest:  digest,
		PriorYear:     year - 1,
		Filings:       filings,
		SignDate:      todayISO(),
	}
	for i := range versions {
		if !versions[i].Superseded && view.Version == nil {
			view.Version = &versions[i]
		} else {
			view.Superseded = append(view.Superseded, versions[i])
		}
	}
	if view.Version != nil {
		// A sealed year shows its frozen statements, not a live rebuild.
		view.Pack = view.Version.Pack.StatementPack
	}
	isl, assetsLines, equity := statementLines(view.Pack)
	view.ISLines, view.BSLines = isl, append(assetsLines, equity...)
	_, view.IsAdmin = requireAdminUser(r)

	reviewDone := rd.Gate(reports.GateClosing).Passed && st.UndepreciatedAssetsCount == 0
	done := map[string]bool{
		"review":     reviewDone || st.YearLocked,
		"readiness":  rd.Ready || st.YearLocked,
		"statements": rd.Gate(reports.GateNotes).Passed || st.YearLocked,
		"signoff":    st.YearLocked,
		"filing":     len(filings) == 2 && filings[0].State != reports.FilingPending && filings[0].State != reports.FilingPrepared && filings[1].State != reports.FilingPending && filings[1].State != reports.FilingPrepared,
	}
	view.Stage = strings.TrimSpace(r.FormValue("stage"))
	if !slices.Contains(yearEndStages, view.Stage) {
		switch {
		case st.YearLocked:
			view.Stage = "filing"
		case !reviewDone:
			view.Stage = "review"
		case !rd.Ready:
			view.Stage = "readiness"
		default:
			view.Stage = "signoff"
		}
	}
	for _, key := range yearEndStages {
		view.Stages = append(view.Stages, yearEndStage{Key: key, Done: done[key], Current: key == view.Stage})
	}
	view.ErrorMsg = errMsg
	s.render(w, r, status, "yearend.html", view)
}

func (s *Server) handleYearEndAssetCreate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in, parseErr := parseAssetForm(r)
	if parseErr != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_asset")
		return
	}
	if _, err := reports.CreateAsset(r.Context(), s.db, in, currentUserID(r)); err != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_asset")
		return
	}
	yearEndRedirect(w, r, year, "review")
}

func (s *Server) handleYearEndAssetUpdate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	assetID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in, parseErr := parseAssetForm(r)
	if parseErr != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_asset")
		return
	}
	if err := reports.UpdateAsset(r.Context(), s.db, assetID, in, currentUserID(r)); err != nil {
		if errors.Is(err, reports.ErrAssetNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "yearend.err_asset"
		if errors.Is(err, reports.ErrAssetHasDepreciations) {
			errKey = "yearend.err_asset_depreciated"
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "review")
}

func (s *Server) handleYearEndAssetDelete(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	assetID, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := reports.DeleteAsset(r.Context(), s.db, assetID, currentUserID(r)); err != nil {
		if errors.Is(err, reports.ErrAssetNotFound) {
			http.NotFound(w, r)
			return
		}
		errKey := "yearend.err_asset"
		if errors.Is(err, reports.ErrAssetHasDepreciations) {
			errKey = "yearend.err_asset_depreciated"
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "review")
}

func (s *Server) handleYearEndDepreciate(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := reports.PostYearEndDepreciation(r.Context(), s.db, year, currentUserID(r)); err != nil {
		errKey := "err.internal"
		if k := controlErrKey(err); k != "" {
			errKey = k
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "review")
}

func (s *Server) handleYearEndClose(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := reports.PostYearEndClosing(r.Context(), s.db, year, currentUserID(r)); err != nil {
		errKey := "err.internal"
		if k := controlErrKey(err); k != "" {
			errKey = k
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "review")
}

func (s *Server) handleYearEndNotes(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	empAvg, convErr := strconv.Atoi(strings.TrimSpace(r.FormValue("employee_avg")))
	if convErr != nil || empAvg < 0 {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "yearend.err_notes")
		return
	}
	in := reports.YearEndNotes{
		Year:                 year,
		AccountingPrinciples: r.FormValue("accounting_principles"),
		Commitments:          r.FormValue("commitments"),
		RelatedPartyNotes:    r.FormValue("related_party_notes"),
		AuditorNote:          r.FormValue("auditor_note"),
		EmployeeAvg:          empAvg,
	}
	if err := reports.SaveYearEndNotes(r.Context(), s.db, in, currentUserID(r)); err != nil {
		errKey := "yearend.err_notes"
		if k := controlErrKey(err); k != "" {
			errKey = k
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "statements")
}

func (s *Server) handleYearEndLock(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	in := reports.SealInput{
		Note:               r.FormValue("note"),
		DormantAttestation: r.FormValue("dormant_attestation"),
		ReviewDigest:       r.FormValue("review_digest"),
		Preparer:           r.FormValue("preparer"),
		Signatories:        r.FormValue("signatories"),
		BoardApprovedOn:    r.FormValue("board_approved_on"),
		Audited:            r.FormValue("audited") == "1",
		AuditorName:        r.FormValue("auditor_name"),
		AuditorReportOn:    r.FormValue("auditor_report_on"),
	}
	if _, err := reports.SealYear(r.Context(), s.db, year, currentUserID(r), in); err != nil {
		s.yearEndFail(w, r, year, err)
		return
	}
	yearEndRedirect(w, r, year, "signoff")
}

// handleYearEndAttest records or withdraws a reasoned attestation of one readiness gate.
func (s *Server) handleYearEndAttest(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	gate := strings.TrimSpace(r.FormValue("gate"))
	if r.FormValue("action") == "withdraw" {
		err = reports.WithdrawAttestation(r.Context(), s.db, year, gate, r.FormValue("reason"), currentUserID(r))
	} else {
		err = reports.AttestGate(r.Context(), s.db, year, gate, r.FormValue("reason"), currentUserID(r))
	}
	if err != nil {
		s.yearEndFail(w, r, year, err)
		return
	}
	yearEndRedirect(w, r, year, "readiness")
}

// handleYearEndAdoption records the general meeting's adoption of the sealed version.
func (s *Server) handleYearEndAdoption(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := reports.RecordAdoption(r.Context(), s.db, reports.AdoptionInput{
		Year: year, AdoptedOn: r.FormValue("adopted_on"), Note: r.FormValue("note"), UserID: currentUserID(r),
	}); err != nil {
		s.yearEndFail(w, r, year, err)
		return
	}
	yearEndRedirect(w, r, year, "filing")
}

// handleYearEndFiling records one evidence stage of the 6B or PRH handoff.
func (s *Server) handleYearEndFiling(w http.ResponseWriter, r *http.Request) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	kind := r.PathValue("kind")
	if kind != reports.FilingKind6B && kind != reports.FilingKindPRH {
		http.NotFound(w, r)
		return
	}
	receipt, closeReceipt, err := formReceipt(r)
	defer closeReceipt()
	if err != nil {
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, "err.upload")
		return
	}
	if err := reports.RecordStatutoryFiling(r.Context(), s.db, s.fileStore, reports.FilingInput{
		Year: year, Kind: kind, Stage: r.FormValue("stage_step"), Channel: r.FormValue("channel"),
		Date: r.FormValue("date"), Reference: r.FormValue("reference"), Note: r.FormValue("note"),
		Receipt: receipt, UserID: currentUserID(r),
	}); err != nil {
		s.yearEndFail(w, r, year, err)
		return
	}
	yearEndRedirect(w, r, year, "filing")
}

func yearEndRedirect(w http.ResponseWriter, r *http.Request, year int, stage string) {
	http.Redirect(w, r, fmt.Sprintf("/year-end/%d?stage=%s", year, stage), http.StatusSeeOther)
}

// handleYearEndReopen is the controlled reopen of a sealed year (admin, reason, audit).
func (s *Server) handleYearEndReopen(w http.ResponseWriter, r *http.Request) {
	s.yearEndControlled(w, r, func(year int, reason string) error {
		return reports.ReopenYear(r.Context(), s.db, year, currentUserID(r), reason)
	})
}

// handleYearEndReopenClosing is the controlled reopen of a posted closing (admin, reason, audit).
func (s *Server) handleYearEndReopenClosing(w http.ResponseWriter, r *http.Request) {
	s.yearEndControlled(w, r, func(year int, reason string) error {
		_, err := reports.ReopenYearClosing(r.Context(), s.db, year, currentUserID(r), reason)
		return err
	})
}

// handleYearEndDepreciationReverse reverses one posted depreciation entry.
func (s *Server) handleYearEndDepreciationReverse(w http.ResponseWriter, r *http.Request) {
	entryID, err := parsePathID(r, "entry")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := reports.ReverseDepreciation(r.Context(), s.db, entryID, currentUserID(r), r.FormValue("reason")); err != nil {
		errKey := "err.internal"
		if k := controlErrKey(err); k != "" {
			errKey = k
		} else if errors.Is(err, reports.ErrDepreciationNotFound) {
			http.NotFound(w, r)
			return
		} else {
			slog.Error("reverse depreciation", "entry", entryID, "error", err)
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "review")
}

func (s *Server) yearEndControlled(w http.ResponseWriter, r *http.Request, action func(year int, reason string) error) {
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, ok := requireAdminUser(r); !ok {
		s.renderForbidden(w, r)
		return
	}
	if err := action(year, strings.TrimSpace(r.FormValue("reason"))); err != nil {
		errKey := controlErrKey(err)
		if errKey == "" {
			slog.Error("year-end controlled reopen", "year", year, "error", err)
			errKey = "err.internal"
		}
		s.renderYearEnd(w, r, http.StatusUnprocessableEntity, year, errKey)
		return
	}
	yearEndRedirect(w, r, year, "signoff")
}

// handleYearEndPack prints the sealed statement version, or a draft of the
// live pack. Printing never records a 6B or PRH filing.
func (s *Server) handleYearEndPack(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	year, err := parseYearParam(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	fail := func(what string, err error) {
		slog.Error(what, "year", year, "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
	}
	st, err := reports.GetYearEndStatus(r.Context(), s.db, year)
	if err != nil {
		fail("get year-end status for pack", err)
		return
	}
	view := yearEndPackView{baseView: s.newBaseView(r, "yearend.pack_title", "yearend"), Status: st, PriorYear: year - 1}
	version, err := reports.GetActiveStatementVersion(r.Context(), s.db, year)
	if err != nil {
		fail("get statement version for pack", err)
		return
	}
	if version != nil {
		view.Version, view.Pack, view.SignOff = version, version.Pack.StatementPack, &version.Pack.SignOff
	} else if view.Pack, _, _, err = reports.BuildStatementPack(r.Context(), s.db, year, time.Now().UTC()); err != nil {
		fail("build statements pack", err)
		return
	}
	if view.Pack.IncomeTax != nil && view.Pack.IncomeTax.Workpaper != nil {
		view.Pack.IncomeTax.Workpaper.Localize(lang)
	}
	view.HasPrior = view.Pack.Comparatives != nil
	view.ISLines, view.AssetLines, view.EquityLines = statementLines(view.Pack)
	s.render(w, r, http.StatusOK, "yearend_pack_print.html", view)
}

func parseYearParam(r *http.Request) (int, error) {
	y, err := strconv.Atoi(strings.TrimSpace(r.PathValue("year")))
	if err != nil || y < 1990 || y > 2200 {
		return 0, errors.New("invalid year")
	}
	return y, nil
}

func parseAssetForm(r *http.Request) (reports.AssetInput, error) {
	costCents, err := money.ParseEUR(r.FormValue("cost"))
	if err != nil {
		return reports.AssetInput{}, err
	}
	salvageCents := int64(0)
	if rawSal := strings.TrimSpace(r.FormValue("salvage")); rawSal != "" {
		salvageCents, err = money.ParseEUR(rawSal)
		if err != nil {
			return reports.AssetInput{}, err
		}
	}
	life, err := strconv.Atoi(strings.TrimSpace(r.FormValue("useful_life_years")))
	if err != nil || life <= 0 {
		return reports.AssetInput{}, errors.New("invalid useful life")
	}
	accID, err := scheduleFormID(r, "account_id")
	if err != nil {
		return reports.AssetInput{}, err
	}
	depAccID, err := scheduleFormID(r, "depreciation_account_id")
	if err != nil {
		return reports.AssetInput{}, err
	}
	contra, err := scheduleFormID(r, "accumulated_account_id")
	if err != nil {
		return reports.AssetInput{}, err
	}
	acquisition, err := scheduleFormID(r, "acquisition_posting_id")
	if err != nil {
		return reports.AssetInput{}, err
	}
	return reports.AssetInput{
		Name:                  r.FormValue("name"),
		Category:              r.FormValue("category"),
		Method:                r.FormValue("method"),
		AcquiredDate:          r.FormValue("acquired_date"),
		CostCents:             costCents,
		SalvageCents:          salvageCents,
		UsefulLifeYears:       life,
		AccountID:             accID,
		DepreciationAccountID: depAccID,
		AccumulatedAccountID:  contra,
		AcquisitionPostingID:  acquisition,
		DisposedDate:          r.FormValue("disposed_date"),
	}, nil
}
