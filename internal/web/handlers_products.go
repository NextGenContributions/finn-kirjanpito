package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
	"github.com/nextgencontributions/finn-kirjanpito/internal/invoicing"
	"github.com/nextgencontributions/finn-kirjanpito/internal/ledger"
	"github.com/nextgencontributions/finn-kirjanpito/internal/money"
)

type productsView struct {
	baseView
	Products   []invoicing.Product
	Product    invoicing.Product
	Price      string
	Sales      []ledger.AccountWithBalance
	Purchases  []ledger.AccountWithBalance
	SaleID     int64
	PurchaseID int64
	VAT        defaultVATFieldsView
}

func (s *Server) handleProducts(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	ctx := r.Context()
	v := productsView{baseView: s.newBaseView(r, "products.title", "products"), Product: invoicing.Product{ProductInput: invoicing.ProductInput{Active: true}}}
	if r.PathValue("id") != "" {
		id, err := parsePathID(r, "id")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		v.Product, err = invoicing.GetProduct(ctx, s.db, id)
		if errors.Is(err, invoicing.ErrProductNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			slog.Error("get product", "error", err)
			http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
			return
		}
		v.Price = money.FormatAmount(v.Product.UnitPriceCents, lang)
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		v.Price = r.FormValue("unit_price")
		price, priceErr := money.ParseEUR(v.Price)
		sale, saleErr := productAccountID(r.FormValue("sale_account_id"))
		purchase, purchaseErr := productAccountID(r.FormValue("purchase_account_id"))
		v.Product.ProductInput = invoicing.ProductInput{
			Name: r.FormValue("name"), Description: r.FormValue("description"), SaleAccountID: sale,
			PurchaseAccountID: purchase, VATDefault: vatDefaultFromForm(r), Unit: r.FormValue("unit"),
			UnitPriceCents: price, Active: r.FormValue("active") == "1",
		}
		err := errors.Join(priceErr, saleErr, purchaseErr)
		if err == nil {
			_, err = invoicing.SaveProduct(ctx, s.db, v.Product.ID, v.Product.ProductInput, currentUserID(r))
		}
		if err == nil {
			http.Redirect(w, r, "/products", http.StatusSeeOther)
			return
		}
		status = http.StatusUnprocessableEntity
		v.ErrorMsg = i18n.T(lang, "products.invalid")
		if errors.Is(err, ledger.ErrVATDefault) {
			v.ErrorMsg = i18n.T(lang, "defaults.invalid_vat")
		}
		slog.Warn("save product", "error", err)
	}
	accounts, err := ledger.ListAccounts(ctx, s.db, true)
	if err == nil {
		v.Products, err = invoicing.ListProducts(ctx, s.db, true)
	}
	if err != nil {
		slog.Error("load products page", "error", err)
		http.Error(w, i18n.T(lang, "err.internal"), http.StatusInternalServerError)
		return
	}
	if v.Product.SaleAccountID != nil {
		v.SaleID = *v.Product.SaleAccountID
	}
	if v.Product.PurchaseAccountID != nil {
		v.PurchaseID = *v.Product.PurchaseAccountID
	}
	for _, a := range accounts {
		if a.ID == v.SaleID || ledger.CheckSalesAccount(a.Account) == nil {
			v.Sales = append(v.Sales, a)
		}
		if a.ID == v.PurchaseID || ledger.CheckCostAccount(a.Account) == nil {
			v.Purchases = append(v.Purchases, a)
		}
	}
	v.VAT = vatDefaultFields(lang, v.Product.VATDefault)
	s.render(w, r, status, "products.html", v)
}

func productAccountID(raw string) (*int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return nil, invoicing.ErrInvalidProduct
	}
	return &id, nil
}

func (s *Server) handleProductLineDefaults(w http.ResponseWriter, r *http.Request) {
	lang := i18n.DetectLang(r)
	id, err := parsePathID(r, "id")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	date, err := time.Parse(time.DateOnly, r.URL.Query().Get("date"))
	if err != nil {
		http.Error(w, i18n.T(lang, "products.pick_error"), http.StatusUnprocessableEntity)
		return
	}
	d, err := invoicing.ProductLineDefaults(r.Context(), s.db, id, r.URL.Query().Get("purchase") == "1", date)
	if err != nil {
		slog.Warn("resolve product defaults", "error", err)
		http.Error(w, i18n.T(lang, "products.pick_error"), http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	agentJSON(w, http.StatusOK, d)
}

func (s *Server) invoiceProducts(r *http.Request, purchase bool) []invoicing.Product {
	all, err := invoicing.ListProducts(r.Context(), s.db, false)
	if err != nil {
		slog.Error("load invoice products", "error", err)
		return nil
	}
	var out []invoicing.Product
	for _, p := range all {
		if purchase && p.PurchaseAccountID != nil || !purchase && p.SaleAccountID != nil {
			out = append(out, p)
		}
	}
	return out
}
