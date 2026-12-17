package vat

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/csvsafe"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

func EUSalesVeroGuide(lang string) string {
	if lang == "fi" {
		return "https://www.vero.fi/yritykset-ja-yhteisot/verot-ja-maksut/arvonlisaverotus/ulkomaankauppa/yhteisokauppa/yhteenvetoilmoitus-ilmoitusohjeet/"
	}
	return "https://www.vero.fi/en/businesses-and-corporations/taxes-and-charges/vat/international-commerce/intra-community-trade/eu-vat-recapitulative-statement/"
}

var (
	ErrEUSalesFileID     = errors.New("VSRALVYV needs a valid seller Business ID and configured software ID")
	ErrEUSalesFilePeriod = errors.New("VSRALVYV needs a confirmed month within Vero's filing window")
	ErrEUSalesFileAmount = errors.New("VSRALVYV amount exceeds the G13,2 field")
	softwareIDFormat     = regexp.MustCompile(`^[0-9]{7}-[0-9]_[A-Za-z0-9]{2}$`)
)

// ExportRevision selects either the live worksheet (0) or an exact saved revision.
func (s EUSalesList) ExportRevision(revision int) (EUSalesRevision, error) {
	if revision != 0 {
		if r := s.FindRevision(revision); r != nil {
			return *r, nil
		}
		return EUSalesRevision{}, ErrRevisionNotFound
	}
	if len(s.Figures.Issues) != 0 {
		return EUSalesRevision{}, ErrEUSalesBlocked
	}
	return EUSalesRevision{EUSalesSnapshot: s.snapshot(), Changes: s.Pending}, nil
}

func (r EUSalesRevision) WorksheetFilename() string {
	suffix := ""
	if r.Revision != 0 {
		suffix = "-" + r.Label()
	}
	return "eu-sales-list-manual-entry-worksheet-" + r.Period.Code + suffix + ".csv"
}

// ExportEUSalesWorksheet is a human-readable CSV, not an upload format.
func ExportEUSalesWorksheet(r EUSalesRevision, lang string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	t := func(key string) string { return i18n.T(lang, key) }
	rows := [][]string{
		{t("eu_sales.worksheet_notice"), "", "", ""},
		{t("common.period"), csvsafe.Cell(r.Period.Code), csvsafe.Cell(r.Label()), ""},
		{t("eu_sales.vat_id"), t("eu_sales.goods"), t("eu_sales.services"), t("common.total")},
	}
	add := func(label string, a EUSalesAmounts) {
		rows = append(rows, []string{csvsafe.Cell(label), money.FormatAmount(a.GoodsCents, lang),
			money.FormatAmount(a.ServicesCents, lang), money.FormatAmount(a.TotalCents, lang)})
	}
	for _, row := range r.Figures.Rows {
		add(row.VATID, row.EUSalesAmounts)
	}
	add(t("common.total"), r.Figures.Totals)
	if len(r.Changes) != 0 {
		rows = append(rows, []string{t("eu_sales.replacement_amounts"), "", "", ""})
		for _, change := range r.Changes {
			add(change.VATID, change.After)
		}
	}
	if err := w.WriteAll(rows); err != nil {
		return nil, fmt.Errorf("write EU sales worksheet CSV: %w", err)
	}
	return buf.Bytes(), nil
}

// ExportEUSalesVSRALVYV implements the published v1.4 identifier:data layout:
// https://www.vero.fi/contentassets/ef5905e0f5b74bcba89aa9ba9c34015d/finnish-tax-administration_description-of-the-data-file_vsralvyv.pdf
func ExportEUSalesVSRALVYV(r EUSalesRevision, softwareID string, now time.Time) (string, []byte, error) {
	if !invoicing.ValidBusinessID(r.BusinessID) || !softwareIDFormat.MatchString(softwareID) ||
		(softwareID[:9] != "0000000-0" && !invoicing.ValidBusinessID(softwareID[:9])) {
		return "", nil, ErrEUSalesFileID
	}
	month, err := time.Parse("2006-01", r.Period.Code)
	if err != nil || r.Revision < 1 || month.Year() < now.Year()-6 || r.Period.Code > now.Format("2006-01") {
		return "", nil, ErrEUSalesFilePeriod
	}
	buyers := slices.Clone(r.Figures.Rows)
	existing := make(map[string]bool, len(buyers))
	for _, row := range buyers {
		existing[row.VATID] = true
	}
	// The file includes the full revised month, including zero lines to clear
	// any buyers removed by the correction (specification §§4 and 8).
	for _, change := range r.Changes {
		if !existing[change.VATID] {
			buyers = append(buyers, EUSalesRow{VATID: change.VATID, EUSalesAmounts: change.After})
		}
	}
	if len(buyers) == 0 {
		return "", nil, ErrEUSalesNoSales
	}
	slices.SortFunc(buyers, func(a, b EUSalesRow) int { return strings.Compare(a.VATID, b.VATID) })
	loc, err := time.LoadLocation("Europe/Helsinki")
	if err != nil {
		return "", nil, fmt.Errorf("load VSRALVYV timestamp zone: %w", err)
	}
	local := now.In(loc)
	var file bytes.Buffer
	fmt.Fprintf(&file, "000:VSRALVYV\n198:%s\n010:%s\n052:%d\n053:%d\n001:%d\n",
		local.Format("02012006150405"), r.BusinessID, month.Month(), month.Year(), len(buyers))
	for i, row := range buyers {
		if row.VATID != invoicing.NormalizeVATID(row.VATID) ||
			invoicing.CheckEUVATID(row.VATID, row.ServicesCents == 0) != "" {
			return "", nil, ErrEUSalesBlocked
		}
		const limit = 999999999999999 // 13 integer digits and 2 decimals.
		goods, services := row.GoodsCents, row.ServicesCents
		if goods < -limit || goods > limit || services < -limit || services > limit {
			return "", nil, ErrEUSalesFileAmount
		}
		amount := func(cents int64) string { return strings.ReplaceAll(money.FormatAmount(cents, "fi"), " ", "") }
		fmt.Fprintf(&file, "102:%s\n103:%s\n210:%s\n211:%s\n212:0,00\n009:%d\n",
			row.VATID[:2], row.VATID[2:], amount(goods), amount(services), i+1)
	}
	fmt.Fprintf(&file, "048:finn-kirjanpito\n014:%s\n999:1\n", softwareID)
	filename := "V_" + local.Format("20060102_150405") + "_VSRALVYV_" + month.Format("200601") + ".TXT"
	return filename, file.Bytes(), nil
}
