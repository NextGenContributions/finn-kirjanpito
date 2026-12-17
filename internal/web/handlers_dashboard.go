package web

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/bank"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
	"github.com/nextgencontributions/finn-kirjanpito/internal/vat"
)

type checklistItem struct {
	LabelKey string
	Href     string
	Done     bool
}

type dashboardDeadline struct {
	KindKey   string
	Arg       string
	DueDate   string
	DaysLeft  int
	IsOverdue bool
	Href      string
}

type attentionItem struct {
	TextKey string
	Arg1    string
	Arg2    string
	Href    string
	IsError bool
}

type dashboardView struct {
	baseView
	CompanyName   string
	BusinessID    string
	VATRegistered bool
	VATPeriodKey  string
	Checklist     []checklistItem
	DoneCount     int
	TotalCount    int
	CashCents     int64
	RevenueCents  int64
	ExpensesCents int64
	ProfitCents   int64
	VATCents      int64
	VATPeriodCode string
	VATDueDate    string
	VATState      string
	OverdueCount  int
	Deadlines     []dashboardDeadline
	Attention     []attentionItem
	VATAttention  []attentionItem
	VATOverdue    int
	Guides        []helpArticleMeta
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	ctx := r.Context()
	now := time.Now().UTC()
	todayStr := now.Format("2006-01-02")

	view := dashboardView{
		baseView: s.newBaseView(r, "dashboard.title", "dashboard"),
	}

	var cal tax.Calendar
	var onboardedAt sql.NullString
	err := s.db.QueryRowContext(
		ctx,
		`SELECT name, business_id, vat_registered, vat_period, fy_start_month, onboarded_at,
		 book_start_date, vat_start_date, vat_end_date FROM company WHERE id = 1`,
	).Scan(&view.CompanyName, &view.BusinessID, &cal.VATRegistered, &cal.VATPeriod, &cal.FYStartMonth, &onboardedAt,
		&cal.BookStartDate, &cal.VATStartDate, &cal.VATEndDate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Error("load company for dashboard", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
	}

	view.VATRegistered = cal.VATLiable(todayStr)
	view.VATPeriodKey = vatPeriodLabelKey(cal.VATPeriod)

	// Financial year bounds for YTD KPIs.
	fyStartYear := tax.CurrentFinancialYear(now, cal.FYStartMonth)
	fyStart, fyEnd := tax.FinancialYearBounds(fyStartYear, cal.FYStartMonth)
	fyStartStr := fyStart.Format("2006-01-02")
	fyEndStr := fyEnd.Format("2006-01-02")

	_ = s.db.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.debit_cents - p.credit_cents), 0)
		 FROM postings p JOIN accounts a ON a.id = p.account_id WHERE a.code = '1910'`,
	).Scan(&view.CashCents)

	_ = s.db.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.credit_cents - p.debit_cents), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE a.type = 'income' AND j.date >= ? AND j.date <= ?`,
		fyStartStr, fyEndStr,
	).Scan(&view.RevenueCents)

	_ = s.db.QueryRowContext(
		ctx,
		`SELECT COALESCE(SUM(p.debit_cents - p.credit_cents), 0)
		 FROM postings p
		 JOIN accounts a ON a.id = p.account_id
		 JOIN journal_entries j ON j.id = p.entry_id
		 WHERE a.type = 'expense' AND j.date >= ? AND j.date <= ?`,
		fyStartStr, fyEndStr,
	).Scan(&view.ExpensesCents)

	view.ProfitCents = view.RevenueCents - view.ExpensesCents

	// VAT due KPI: the oldest ended return not yet confirmed (live figure),
	// else the latest confirmed return still to be paid (confirmed figure),
	// else the current period's running estimate.
	if cal.VATRegistered {
		due, dueErr := vat.DueReturn(ctx, s.db, now)
		if dueErr != nil {
			slog.Error("compute dashboard vat due", "error", dueErr)
		} else if due != nil {
			view.VATCents = due.Cents
			view.VATPeriodCode = due.Summary.Period.Code
			view.VATDueDate = due.Summary.Period.DueDate
			view.VATState = due.State
		}
	}

	// Checklist progress.
	var customerCount, salesCount, purchaseCount, voucherCount, vatFiledCount int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contacts WHERE type = 'customer'`).Scan(&customerCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales_invoices WHERE status != 'draft'`).Scan(&salesCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM purchase_invoices`).Scan(&purchaseCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM vouchers`).Scan(&voucherCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deadlines WHERE kind = 'vat' AND status = 'done'`).Scan(&vatFiledCount)

	view.Checklist = []checklistItem{
		{LabelKey: "dashboard.step_company", Href: "/accounts", Done: onboardedAt.Valid && onboardedAt.String != ""},
		{LabelKey: "dashboard.step_customer", Href: "/contacts", Done: customerCount > 0},
		{LabelKey: "dashboard.step_sales", Href: "/sales/new", Done: salesCount > 0},
		{LabelKey: "dashboard.step_purchase", Href: "/purchases/new", Done: purchaseCount > 0},
		{LabelKey: "dashboard.step_receipt", Href: "/purchases", Done: voucherCount > 0},
		{LabelKey: "dashboard.step_vat", Href: "/vat", Done: vatFiledCount > 0},
	}
	view.TotalCount = len(view.Checklist)
	for _, item := range view.Checklist {
		if item.Done {
			view.DoneCount++
		}
	}

	// Sync & load persisted deadlines for countdown and Needs Attention.
	todayMidnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if synced, syncErr := tax.SyncDeadlines(ctx, s.db, now); syncErr == nil {
		shownVAT := false
		for _, d := range synced {
			if d.Status != "open" {
				continue
			}
			dueT, _ := time.Parse("2006-01-02", d.DueDate)
			daysLeft := int(dueT.Sub(todayMidnight).Hours() / 24)
			isOverdue := d.DueDate < todayStr
			if isOverdue {
				view.OverdueCount++
			}

			if d.Kind == "vat" {
				if d.PeriodEnd < todayStr {
					if isOverdue {
						view.VATOverdue++
					}
					view.VATAttention = append(view.VATAttention, attentionItem{
						TextKey: "dashboard.att_vat_unfiled",
						Arg1:    d.Period,
						Arg2:    d.DueDate,
						Href:    "/vat/" + d.Period,
						IsError: isOverdue,
					})
				}
			} else if (d.Kind == "6b" || d.Kind == "prh") && (isOverdue || daysLeft <= 60) {
				// 6B and PRH complete only from recorded submission evidence.
				view.Attention = append(view.Attention, attentionItem{
					TextKey: "dashboard.att_filing_pending_" + d.Kind,
					Arg1:    d.Period,
					Arg2:    d.DueDate,
					Href:    "/year-end/" + d.Period + "?stage=filing",
					IsError: isOverdue,
				})
			} else if isOverdue {
				view.Attention = append(view.Attention, attentionItem{
					TextKey: "dashboard.att_deadline_overdue",
					Arg1:    d.Period,
					Arg2:    d.DueDate,
					Href:    "/deadlines",
					IsError: true,
				})
			}

			if len(view.Deadlines) < 5 && (isOverdue || daysLeft <= 365) && (d.Kind != "vat" || !shownVAT) {
				kindKey, arg := dashboardDeadlineLabel(d)
				shownVAT = shownVAT || d.Kind == "vat"
				view.Deadlines = append(view.Deadlines, dashboardDeadline{
					KindKey:   kindKey,
					Arg:       arg,
					DueDate:   d.DueDate,
					DaysLeft:  daysLeft,
					IsOverdue: isOverdue,
					Href:      deadlineHref(d.Kind, d.Period),
				})
			}
		}
	} else {
		slog.Error("sync deadlines for dashboard", "error", syncErr)
	}

	if item, ok := s.unsealedYearAttention(ctx, fyStartYear-1, cal.FYStartMonth); ok {
		view.Attention = append(view.Attention, item)
	}

	view.Guides = []helpArticleMeta{
		helpArticlesOrder[0], // start-here-for-founders
		helpArticlesOrder[3], // vat-basics
		helpArticlesOrder[4], // reverse-charge
	}

	// Needs attention: overdue sales, overdue purchases, missing receipts, statutory thresholds.
	view.Attention = append(view.Attention, s.queryAttentionRows(
		ctx,
		`SELECT id, COALESCE(number, NULLIF(opening_ref, ''), ''), due_date FROM sales_invoices WHERE status = 'sent' AND due_date <> '' AND due_date < ? ORDER BY due_date ASC LIMIT 5`,
		[]any{todayStr},
		"dashboard.att_sales_overdue",
		"/sales/",
		true,
	)...)
	view.Attention = append(view.Attention, s.queryAttentionRows(
		ctx,
		`SELECT id, supplier_name, due_date FROM purchase_invoices WHERE status = 'unpaid' AND due_date < ? ORDER BY due_date ASC LIMIT 5`,
		[]any{todayStr},
		"dashboard.att_purchase_overdue",
		"/purchases/",
		true,
	)...)
	view.Attention = append(view.Attention, s.queryAttentionRows(
		ctx,
		`SELECT id, supplier_name, date FROM purchase_invoices WHERE status != 'reversed' AND voucher_id IS NULL AND opening_id IS NULL
		 AND NOT EXISTS (SELECT 1 FROM purchase_drafts WHERE invoice_id=purchase_invoices.id AND override_type!='') ORDER BY date DESC LIMIT 5`,
		nil,
		"dashboard.att_missing_receipt",
		"/purchases/",
		false,
	)...)

	unmatchedBankCount, err := bank.CountUnmatchedTransactions(ctx, s.db)
	if err != nil {
		slog.Error("count unmatched bank transactions", "error", err)
	}
	if unmatchedBankCount > 0 {
		view.Attention = append(view.Attention, attentionItem{
			TextKey: "dashboard.att_unmatched_bank",
			Arg1:    int64Str(int64(unmatchedBankCount)),
			Href:    "/bank",
			IsError: false,
		})
	}

	rates := tax.CurrentRates(now)
	var limit int64
	var warning string
	switch {
	case !view.VATRegistered:
		limit, warning = rates.VATRegistrationTurnover, "dashboard.att_vat_threshold"
	case cal.VATPeriod == "quarterly":
		limit, warning = rates.VATQuarterlyTurnoverLimit, "dashboard.att_vat_quarterly"
	case cal.VATPeriod == "annual":
		limit, warning = rates.VATAnnualTurnoverLimit, "dashboard.att_vat_annual"
	}
	turnover, err := tax.CalendarTurnover(ctx, s.db, now.Year())
	if err != nil {
		slog.Error("load calendar turnover", "error", err)
		view.ErrorMsg = i18n.T(lang, "err.internal")
	} else if limit > 0 && turnover >= limit*80/100 {
		view.Attention = append(view.Attention, attentionItem{
			TextKey: warning,
			Href:    "/vat",
			IsError: turnover >= limit,
		})
	}
	if view.RevenueCents >= (rates.AuditTurnoverLimit*80)/100 {
		view.Attention = append(view.Attention, attentionItem{
			TextKey: "dashboard.att_audit_threshold",
			Href:    "/journal",
		})
	}

	s.render(w, r, http.StatusOK, "dashboard.html", view)
}

func (s *Server) queryAttentionRows(ctx context.Context, query string, args []any, textKey, hrefPrefix string, isError bool) []attentionItem {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		slog.Error("query attention items", "key", textKey, "error", err)
		return nil
	}
	defer rows.Close()

	var out []attentionItem
	for rows.Next() {
		var id int64
		var arg1, arg2 string
		if scanErr := rows.Scan(&id, &arg1, &arg2); scanErr != nil {
			slog.Error("scan attention item", "key", textKey, "error", scanErr)
			continue
		}
		out = append(out, attentionItem{
			TextKey: textKey,
			Arg1:    arg1,
			Arg2:    arg2,
			Href:    hrefPrefix + int64Str(id),
			IsError: isError,
		})
	}
	if rowErr := rows.Err(); rowErr != nil {
		slog.Error("iterate attention items", "key", textKey, "error", rowErr)
	}
	return out
}

func dashboardDeadlineLabel(d tax.Deadline) (string, string) {
	switch d.Kind {
	case "vat":
		return "dashboard.deadline_vat", d.Period
	case "6b":
		return "dashboard.deadline_6b_fy", d.Period
	case "prh":
		return "dashboard.deadline_prh_fy", d.Period
	case "eu_sales":
		return "dashboard.deadline_eu_sales", d.Period
	default:
		return "dashboard.deadline_vat", d.Period
	}
}

// unsealedYearAttention flags an ended financial year that has postings but no
// active seal, so the close checklist is not forgotten.
func (s *Server) unsealedYearAttention(ctx context.Context, year, fyStartMonth int) (attentionItem, bool) {
	start, end := tax.FinancialYearBounds(year, fyStartMonth)
	startStr, endStr := start.Format("2006-01-02"), end.Format("2006-01-02")
	var postings, sealed int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM journal_entries WHERE date BETWEEN ? AND ?`, startStr, endStr).Scan(&postings); err != nil {
		slog.Error("dashboard unsealed year postings", "error", err)
		return attentionItem{}, false
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fiscal_year_seals WHERE year = ? AND reopened_at IS NULL`, year).Scan(&sealed); err != nil {
		slog.Error("dashboard unsealed year seal", "error", err)
		return attentionItem{}, false
	}
	if postings == 0 || sealed > 0 {
		return attentionItem{}, false
	}
	return attentionItem{
		TextKey: "dashboard.att_year_unsealed",
		Arg1:    strconv.Itoa(year),
		Arg2:    endStr,
		Href:    "/year-end/" + strconv.Itoa(year) + "?stage=readiness",
	}, true
}
