package web

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

type openingAccountRow struct {
	Code        string
	Name        string
	Type        string
	Hint        string
	Amount      string
	Comparative string
}

type openingForm struct {
	CutoverDate string
	SourceNote  string
	NotItemised bool
	Attestation string
	Amounts     map[string]string
	Comparative map[string]string
	Receivables string
	Payables    string
	Assets      string
}

type openingIssueView struct {
	Code string
	Text string
}

type openingView struct {
	baseView
	Active      *ledger.Opening
	ActiveItems []invoicing.OpeningItem
	Draft       *ledger.Opening
	Preview     *ledger.OpeningPreview
	Errors      []openingIssueView
	Warnings    []openingIssueView
	Problems    []string
	History     []ledger.Opening
	Form        openingForm
	BSAccounts  []openingAccountRow
	PLAccounts  []openingAccountRow
	ShowForm    bool
	Notice      string
	Today       string
	CSVColumns  map[string]string
}

func openingInputAmount(cents int64, lang string) string {
	if cents == 0 {
		return ""
	}
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	sep := "."
	if lang == i18n.LangFI {
		sep = ","
	}
	return fmt.Sprintf("%s%d%s%02d", sign, cents/100, sep, cents%100)
}

func openingFormFrom(in ledger.OpeningInput, lang string) openingForm {
	f := openingForm{CutoverDate: in.CutoverDate, SourceNote: in.SourceNote, NotItemised: in.NotItemised,
		Attestation: in.NotItemisedAttestation, Amounts: map[string]string{}, Comparative: map[string]string{}}
	for _, l := range in.Balances {
		f.Amounts[l.AccountCode] = openingInputAmount(l.AmountCents, lang)
	}
	for _, l := range append(append([]ledger.OpeningAccountLine{}, in.Comparatives...), in.ComparativeBalances...) {
		f.Comparative[l.AccountCode] = openingInputAmount(l.AmountCents, lang)
	}
	var b strings.Builder
	if len(in.Receivables) > 0 {
		b.WriteString("customer;invoice_number;date;due_date;amount\n")
		for _, r := range in.Receivables {
			fmt.Fprintf(&b, "%s;%s;%s;%s;%s\n", csvText(r.Customer), csvText(r.InvoiceNumber), r.Date, r.DueDate, openingInputAmount(r.AmountCents, lang))
		}
	}
	f.Receivables, b = b.String(), strings.Builder{}
	if len(in.Payables) > 0 {
		b.WriteString("supplier;reference;date;due_date;amount\n")
		for _, p := range in.Payables {
			fmt.Fprintf(&b, "%s;%s;%s;%s;%s\n", csvText(p.Supplier), csvText(p.Reference), p.Date, p.DueDate, openingInputAmount(p.AmountCents, lang))
		}
	}
	f.Payables, b = b.String(), strings.Builder{}
	if len(in.Assets) > 0 {
		b.WriteString("name;account;acquired_date;cost;accumulated;useful_life_years;salvage;depreciation_account\n")
		for _, a := range in.Assets {
			fmt.Fprintf(&b, "%s;%s;%s;%s;%s;%d;%s;%s\n", csvText(a.Name), a.AccountCode, a.AcquiredDate, openingInputAmount(a.CostCents, lang),
				openingInputAmount(a.AccumulatedCents, lang), a.UsefulLifeYears, openingInputAmount(a.SalvageCents, lang), a.DepreciationAccountCode)
		}
	}
	f.Assets = b.String()
	return f
}

func csvText(s string) string {
	if strings.ContainsAny(s, ";\"\n,") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func openingIssueText(lang string, is ledger.OpeningIssue) openingIssueView {
	key := "opening.issue_" + is.Code
	if !i18n.HasKey(lang, key) {
		return openingIssueView{Code: is.Code, Text: is.Message}
	}
	raw := i18n.T(lang, key)
	if !strings.Contains(raw, "%") {
		return openingIssueView{Code: is.Code, Text: raw}
	}
	args := []any{is.Ref}
	for _, c := range is.Cents {
		if is.Code == "entries_before_cutover" {
			args = append(args, fmt.Sprint(c))
			continue
		}
		args = append(args, money.FormatEUR(c, lang))
	}
	return openingIssueView{Code: is.Code, Text: i18n.T(lang, key, args...)}
}

func openingAccountHint(a ledger.AccountWithBalance) string {
	switch {
	case a.Code == ledger.OpeningReceivablesAccount:
		return "opening.hint_receivables"
	case a.Code == ledger.OpeningPayablesAccount:
		return "opening.hint_payables"
	case a.IsVATAccount:
		return "opening.hint_vat"
	case a.IsBank:
		return "opening.hint_bank"
	case a.PMAGroup == "assets_tangible" || a.PMAGroup == "assets_intangible":
		return "opening.hint_assets"
	case a.Type == "equity":
		return "opening.hint_equity"
	}
	return ""
}

func (s *Server) handleOpening(w http.ResponseWriter, r *http.Request) {
	view := openingView{baseView: s.newBaseView(r, "opening.title", "accounts")}
	if id := r.URL.Query().Get("posted"); id != "" {
		view.Notice = "opening.notice_posted"
	} else if r.URL.Query().Get("skipped") != "" {
		view.Notice = "opening.notice_skipped"
	} else if r.URL.Query().Get("saved") != "" {
		view.Notice = "opening.notice_saved"
	}
	s.renderOpening(w, r, http.StatusOK, view, nil)
}

func (s *Server) renderOpening(w http.ResponseWriter, r *http.Request, status int, view openingView, form *openingForm) {
	ctx := r.Context()
	lang := view.Lang
	fail := func(err error) {
		slog.Error("opening page", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
	}
	var err error
	if view.Active, err = ledger.ActiveOpening(ctx, s.db); err != nil {
		fail(err)
		return
	}
	if view.Active != nil {
		if view.ActiveItems, err = invoicing.ListOpeningItems(ctx, s.db, view.Active.ID); err != nil {
			fail(err)
			return
		}
	}
	if view.Draft, err = ledger.DraftOpening(ctx, s.db); err != nil {
		fail(err)
		return
	}
	if view.History, err = ledger.ListOpenings(ctx, s.db); err != nil {
		fail(err)
		return
	}
	if view.Draft != nil {
		p, previewErr := ledger.PreviewOpening(ctx, s.db, view.Draft.Input)
		if previewErr != nil {
			fail(previewErr)
			return
		}
		view.Preview = &p
		for _, is := range p.Errors {
			view.Errors = append(view.Errors, openingIssueText(lang, is))
		}
		for _, is := range p.Warnings {
			view.Warnings = append(view.Warnings, openingIssueText(lang, is))
		}
	}
	switch {
	case form != nil:
		view.Form = *form
	case view.Draft != nil:
		view.Form = openingFormFrom(view.Draft.Input, lang)
	default:
		view.Form = openingFormFrom(ledger.OpeningInput{}, lang)
		comp, compErr := invoicing.LoadCompanyProfile(ctx, s.db)
		if compErr != nil {
			fail(compErr)
			return
		}
		now := time.Now().UTC()
		year := now.Year()
		if int(now.Month()) < comp.FYStartMonth {
			year--
		}
		view.Form.CutoverDate = fmt.Sprintf("%04d-%02d-01", year, comp.FYStartMonth)
	}
	view.ShowForm = view.Draft != nil || form != nil || view.Active == nil
	accs, err := ledger.ListAccounts(ctx, s.db, false)
	if err != nil {
		fail(err)
		return
	}
	for _, a := range accs {
		row := openingAccountRow{Code: a.Code, Name: a.Name(lang), Type: a.Type, Hint: openingAccountHint(a),
			Amount: view.Form.Amounts[a.Code], Comparative: view.Form.Comparative[a.Code]}
		if a.Type == "income" || a.Type == "expense" {
			view.PLAccounts = append(view.PLAccounts, row)
		} else {
			view.BSAccounts = append(view.BSAccounts, row)
		}
	}
	view.Today = todayISO()
	view.CSVColumns = map[string]string{}
	for kind, cols := range invoicing.OpeningCSVColumns {
		view.CSVColumns[kind] = strings.Join(cols, ";")
	}
	s.render(w, r, status, "opening.html", view)
}

// openingInputFromRequest reads the staged form. Problems are reported per
// field; nothing is saved when any value cannot be read. The prior-year
// column of a balance-sheet account (balanceSheet[code]) is the prior
// year-end balance sheet, of an income or expense account the prior-year
// income statement.
func openingInputFromRequest(r *http.Request, lang string, codes []string, balanceSheet map[string]bool) (ledger.OpeningInput, openingForm, []string) {
	form := openingForm{
		CutoverDate: strings.TrimSpace(r.FormValue("cutover_date")),
		SourceNote:  strings.TrimSpace(r.FormValue("source_note")),
		NotItemised: r.FormValue("not_itemised") == "1",
		Attestation: strings.TrimSpace(r.FormValue("not_itemised_attestation")),
		Amounts:     map[string]string{},
		Comparative: map[string]string{},
	}
	in := ledger.OpeningInput{CutoverDate: form.CutoverDate, SourceNote: form.SourceNote, NotItemised: form.NotItemised, NotItemisedAttestation: form.Attestation}
	var problems []string
	amount := func(field, code, raw string) (int64, bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return 0, false
		}
		c, err := money.ParseEUR(raw)
		if err != nil {
			problems = append(problems, i18n.T(lang, "opening.err_amount", field, code, raw))
			return 0, false
		}
		return c, true
	}
	for _, code := range codes {
		if v := r.FormValue("bal_" + code); v != "" {
			form.Amounts[code] = v
			if c, ok := amount(i18n.T(lang, "opening.col_amount"), code, v); ok {
				in.Balances = append(in.Balances, ledger.OpeningAccountLine{AccountCode: code, AmountCents: c})
			}
		}
		if v := r.FormValue("cmp_" + code); v != "" {
			form.Comparative[code] = v
			if c, ok := amount(i18n.T(lang, "opening.col_comparative"), code, v); ok {
				line := ledger.OpeningAccountLine{AccountCode: code, AmountCents: c}
				if balanceSheet[code] {
					in.ComparativeBalances = append(in.ComparativeBalances, line)
				} else {
					in.Comparatives = append(in.Comparatives, line)
				}
			}
		}
	}
	list := func(kind, field string) string {
		text := r.FormValue(field)
		if r.MultipartForm != nil {
			if f, header, err := r.FormFile(field + "_file"); err == nil && header != nil {
				raw, readErr := io.ReadAll(io.LimitReader(f, 5<<20))
				_ = f.Close()
				if readErr == nil && len(strings.TrimSpace(string(raw))) > 0 {
					text = string(raw)
				}
			}
		}
		if strings.TrimSpace(text) == "" {
			return text
		}
		items, err := invoicing.ParseOpeningCSV(kind, []byte(text))
		var csvErr *invoicing.OpeningCSVError
		if errors.As(err, &csvErr) {
			for _, p := range csvErr.Problems {
				problems = append(problems, i18n.T(lang, "opening.err_csv", i18n.T(lang, "opening.list_"+kind), p))
			}
			return text
		}
		in.Receivables = append(in.Receivables, items.Receivables...)
		in.Payables = append(in.Payables, items.Payables...)
		in.Assets = append(in.Assets, items.Assets...)
		return text
	}
	form.Receivables = list(invoicing.OpeningCSVReceivables, "receivables")
	form.Payables = list(invoicing.OpeningCSVPayables, "payables")
	form.Assets = list(invoicing.OpeningCSVAssets, "assets")
	return in, form, problems
}

func (s *Server) handleOpeningDraft(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
			s.renderOpeningError(w, r, "opening.err_upload")
			return
		}
	}
	accs, err := ledger.ListAccounts(r.Context(), s.db, false)
	if err != nil {
		slog.Error("opening accounts", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	codes := make([]string, len(accs))
	balanceSheet := map[string]bool{}
	for i, a := range accs {
		codes[i] = a.Code
		balanceSheet[a.Code] = a.Type != "income" && a.Type != "expense"
	}
	in, form, problems := openingInputFromRequest(r, lang, codes, balanceSheet)
	if len(problems) > 0 {
		view := openingView{baseView: s.newBaseView(r, "opening.title", "accounts"), Problems: problems}
		view.ErrorMsg = i18n.T(lang, "opening.err_form")
		s.renderOpening(w, r, http.StatusUnprocessableEntity, view, &form)
		return
	}
	if _, err := invoicing.SaveOpeningDraft(r.Context(), s.db, in, currentUserID(r)); err != nil {
		slog.Error("save opening draft", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/opening?saved=1#preview", http.StatusSeeOther)
}

func (s *Server) renderOpeningError(w http.ResponseWriter, r *http.Request, key string) {
	view := openingView{baseView: s.newBaseView(r, "opening.title", "accounts")}
	view.ErrorMsg = i18n.T(view.Lang, key)
	s.renderOpening(w, r, http.StatusUnprocessableEntity, view, nil)
}

func openingErrKey(err error) string {
	switch {
	case errors.Is(err, ledger.ErrOpeningInvalid):
		return "opening.err_invalid"
	case errors.Is(err, ledger.ErrOpeningStale):
		return "opening.err_stale"
	case errors.Is(err, ledger.ErrOpeningReplaceRequired):
		return "opening.err_replace_required"
	case errors.Is(err, ledger.ErrControlledReopenRequired):
		return "opening.err_replace_locked"
	case errors.Is(err, ledger.ErrOpeningSettled):
		return "opening.err_settled"
	case errors.Is(err, ledger.ErrOpeningNotFound):
		return "opening.err_no_draft"
	case errors.Is(err, ledger.ErrOpeningAttestationRequired):
		return "opening.err_attestation"
	case errors.Is(err, ledger.ErrOpeningActive):
		return "opening.err_active"
	case errors.Is(err, ledger.ErrInvalidDate):
		return "opening.issue_cutover_date"
	}
	return controlErrKey(err)
}

func (s *Server) handleOpeningPost(w http.ResponseWriter, r *http.Request) {
	res, err := invoicing.PostOpening(r.Context(), s.db, invoicing.OpeningRequest{
		ExpectedDigest: r.FormValue("digest"),
		Replace:        r.FormValue("replace") == "1",
		Reason:         r.FormValue("reason"),
	}, currentUserID(r))
	if err != nil {
		if key := openingErrKey(err); key != "" {
			s.renderOpeningError(w, r, key)
			return
		}
		slog.Error("post opening", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/opening?posted=%d", res.Opening.ID), http.StatusSeeOther)
}

func (s *Server) handleOpeningEdit(w http.ResponseWriter, r *http.Request) {
	active, err := ledger.ActiveOpening(r.Context(), s.db)
	if err == nil && active != nil && active.Status == ledger.OpeningPosted {
		_, err = invoicing.SaveOpeningDraft(r.Context(), s.db, active.Input, currentUserID(r))
	}
	if err != nil {
		slog.Error("edit opening", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/opening#draft", http.StatusSeeOther)
}

func (s *Server) handleOpeningDiscard(w http.ResponseWriter, r *http.Request) {
	if err := ledger.DiscardOpeningDraft(r.Context(), s.db, currentUserID(r)); err != nil {
		slog.Error("discard opening draft", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/opening", http.StatusSeeOther)
}

func (s *Server) handleOpeningSkip(w http.ResponseWriter, r *http.Request) {
	if _, err := invoicing.SkipOpening(r.Context(), s.db, r.FormValue("cutover_date"), r.FormValue("attestation"), currentUserID(r)); err != nil {
		if key := openingErrKey(err); key != "" {
			s.renderOpeningError(w, r, key)
			return
		}
		slog.Error("skip opening", "error", err)
		http.Error(w, i18n.T(i18n.DetectLang(r), "err.internal"), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/opening?skipped=1", http.StatusSeeOther)
}
