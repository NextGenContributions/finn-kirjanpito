package vat

import (
	"context"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/tax"
)

// ListReturns computes the return of every scheduled period of years (each
// year newest first). The web list, the dashboard and the tools share it.
func ListReturns(ctx context.Context, q ledger.Querier, years []int, today time.Time) ([]ReturnSummary, error) {
	q, closeRead, err := readSnapshot(ctx, q)
	if err != nil {
		return nil, err
	}
	defer closeRead()
	cal, err := tax.LoadCalendar(ctx, q)
	if err != nil {
		return nil, err
	}
	periods, err := cal.Periods(years, today)
	if err != nil {
		return nil, err
	}
	out := make([]ReturnSummary, 0, len(periods))
	for _, p := range periods {
		s, err := compute(ctx, q, cal, p, today)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// StatusTotal counts returns and sums their payable by status.
type StatusTotal struct {
	Status          string `json:"status"`
	Count           int    `json:"count"`
	NetPayableCents int64  `json:"net_payable_cents"`
}

// StatusOrder is the display order of return statuses.
var StatusOrder = []string{StatusBlocked, StatusConflict, StatusReady, StatusInProgress, StatusConfirmed, StatusLegacyMark}

// Totals groups returns by status in StatusOrder, omitting empty statuses.
func Totals(list []ReturnSummary) []StatusTotal {
	var out []StatusTotal
	for _, st := range StatusOrder {
		t := StatusTotal{Status: st}
		for _, s := range list {
			if s.Status == st {
				t.Count++
				t.NetPayableCents += s.ReportedPayableCents()
			}
		}
		if t.Count > 0 {
			out = append(out, t)
		}
	}
	return out
}

// ReportedPayableCents is the confirmed payable for a confirmed return with
// a snapshot, otherwise the live figure.
func (s *ReturnSummary) ReportedPayableCents() int64 {
	if s.IsFiled && s.Snapshot != nil {
		return s.Snapshot.NetPayableCents
	}
	return s.NetPayableCents
}

// Dashboard VAT states.
const (
	DueUnconfirmed = "unconfirmed"
	DueConfirmed   = "confirmed"
	DueInProgress  = "in_progress"
)

// Due is the dashboard's "VAT due" figure.
type Due struct {
	Summary ReturnSummary
	State   string
	Cents   int64
}

// DueReturn picks the return the dashboard shows: the oldest ended period
// that is not confirmed; otherwise the latest confirmed period whose payment
// is still due and not settled (its outstanding balance); otherwise the
// current period's estimate. It returns nil when no period is scheduled.
func DueReturn(ctx context.Context, q ledger.Querier, today time.Time) (*Due, error) {
	list, err := ListReturns(ctx, q, []int{today.Year(), today.Year() - 1}, today)
	if err != nil {
		return nil, err
	}
	todayStr := today.Format(time.DateOnly)
	var unconfirmed, confirmed, current *ReturnSummary
	for i := range list {
		s := &list[i]
		ended := s.Period.EndDate < todayStr
		switch {
		case ended && !s.IsFiled:
			if unconfirmed == nil || s.Period.EndDate < unconfirmed.Period.EndDate {
				unconfirmed = s
			}
		case ended && s.Status == StatusConfirmed && s.Period.DueDate >= todayStr && s.Filing.OutstandingCents != 0:
			if confirmed == nil || s.Period.EndDate > confirmed.Period.EndDate {
				confirmed = s
			}
		case !ended && s.Period.StartDate <= todayStr:
			current = s
		}
	}
	switch {
	case unconfirmed != nil:
		return &Due{Summary: *unconfirmed, State: DueUnconfirmed, Cents: unconfirmed.NetPayableCents}, nil
	case confirmed != nil:
		return &Due{Summary: *confirmed, State: DueConfirmed, Cents: confirmed.Filing.OutstandingCents}, nil
	case current != nil:
		return &Due{Summary: *current, State: DueInProgress, Cents: current.NetPayableCents}, nil
	}
	return nil, nil
}
