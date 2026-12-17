(function () {
  "use strict";

  var themeRoot = document.documentElement;
  var themeMedia = window.matchMedia("(prefers-color-scheme: dark)");
  function resolveTheme() {
    var mode = themeRoot.getAttribute("data-theme");
    themeRoot.setAttribute("data-resolved-theme", mode === "system" ? (themeMedia.matches ? "dark" : "light") : mode);
  }
  themeMedia.addEventListener("change", resolveTheme);
  var themeForm = document.querySelector("[data-theme-form]");
  if (themeForm) {
    themeForm.addEventListener("submit", function (event) {
      event.preventDefault();
      var data = new FormData(themeForm);
      fetch("/theme", {method: "POST", headers: {"Accept": "application/json", "X-CSRF-Token": data.get("csrf_token")}, body: data})
        .then(function (response) {
          if (!response.ok) throw new Error("theme request failed");
          return response.json();
        }).then(function (result) {
          var mode = result.theme;
          themeRoot.setAttribute("data-theme", mode);
          resolveTheme();
          themeForm.querySelector("[data-theme-value]").textContent = themeForm.getAttribute("data-" + mode + "-label");
          themeForm.querySelector('[name="theme"]').value = mode === "system" ? "light" : mode === "light" ? "dark" : "system";
          var settingsTheme = document.getElementById("set-theme");
          if (settingsTheme) settingsTheme.value = mode;
        }).catch(function () { themeForm.submit(); });
    });
  }
  var collapseBtn = document.querySelector("[data-sidebar-collapse]");
  var expandBtn = document.querySelector("[data-sidebar-expand]");
  var collapseKey = "fk-sidebar-collapsed";
  function applySidebarCollapsed(collapsed) {
    document.body.classList.toggle("sidebar-collapsed", collapsed);
    if (collapseBtn) collapseBtn.setAttribute("aria-expanded", collapsed ? "false" : "true");
    if (expandBtn) expandBtn.setAttribute("aria-expanded", collapsed ? "true" : "false");
  }
  try { applySidebarCollapsed(window.localStorage.getItem(collapseKey) === "1"); } catch (err) { /* storage unavailable */ }
  function setSidebarCollapsed(collapsed) {
    applySidebarCollapsed(collapsed);
    try { window.localStorage.setItem(collapseKey, collapsed ? "1" : "0"); } catch (err) { /* storage unavailable */ }
  }
  if (collapseBtn) collapseBtn.addEventListener("click", function () {
    setSidebarCollapsed(true);
    if (expandBtn) expandBtn.focus();
  });
  if (expandBtn) expandBtn.addEventListener("click", function () {
    setSidebarCollapsed(false);
    if (collapseBtn) collapseBtn.focus();
  });

  var navToggle = document.querySelector("[data-nav-toggle]");
  var navMenu = document.querySelector("[data-nav-menu]");
  var navDrawer = document.querySelector("[data-nav-drawer]");
  var navSlot = document.querySelector("[data-sidebar-slot]");
  if (navToggle && navMenu && navSlot && navDrawer && typeof navDrawer.showModal === "function") {
    var mobileNav = window.matchMedia("(max-width: 52.5rem)");
    navToggle.addEventListener("click", function () {
      if (!mobileNav.matches || navDrawer.open) return;
      navDrawer.appendChild(navMenu);
      navDrawer.showModal();
      navToggle.setAttribute("aria-expanded", "true");
    });
    navDrawer.addEventListener("click", function (event) {
      if (event.target === navDrawer) navDrawer.close();
      else if (event.target.closest("a[href]")) navDrawer.close();
    });
    navDrawer.addEventListener("close", function () {
      navSlot.appendChild(navMenu);
      navToggle.setAttribute("aria-expanded", "false");
      if (mobileNav.matches) navToggle.focus();
      else (navMenu.querySelector("[aria-current]") || navMenu.querySelector("a")).focus();
    });
    mobileNav.addEventListener("change", function () {
      if (!mobileNav.matches && navDrawer.open) navDrawer.close();
    });
    document.body.classList.add("has-nav-drawer");
  }

  var assistantPage = document.querySelector("[data-assistant-page]");
  var assistantToggle = document.querySelector("[data-assistant-sidebar-toggle]");
  var assistantKey = "fk-assistant-sidebar";
  function applyAssistantSidebarCollapsed(collapsed) {
    if (!assistantPage) return;
    assistantPage.classList.toggle("assistant-sidebar-collapsed", collapsed);
    if (assistantToggle) {
      assistantToggle.setAttribute("aria-expanded", collapsed ? "false" : "true");
      var label = assistantToggle.querySelector("span");
      var text = collapsed ? assistantToggle.getAttribute("data-show-label") : assistantToggle.getAttribute("data-hide-label");
      if (label) label.textContent = text;
      if (text) assistantToggle.setAttribute("aria-label", text);
    }
  }
  if (assistantPage) {
    var storedAssistant = null;
    try { storedAssistant = window.localStorage.getItem(assistantKey); } catch (err) { /* storage unavailable */ }
    applyAssistantSidebarCollapsed(storedAssistant !== "1");
    if (assistantToggle) assistantToggle.addEventListener("click", function () {
      var collapsed = !assistantPage.classList.contains("assistant-sidebar-collapsed");
      applyAssistantSidebarCollapsed(collapsed);
      try { window.localStorage.setItem(assistantKey, collapsed ? "0" : "1"); } catch (err) { /* storage unavailable */ }
    });
  }

  var memoryEditor = document.querySelector("[data-memory-editor]");
  var memoryCount = document.querySelector("[data-memory-count]");
  if (memoryEditor && memoryCount) {
    memoryEditor.addEventListener("input", function () {
      memoryCount.textContent = String(new TextEncoder().encode(memoryEditor.value).length);
    });
  }

  ["llm", "search", "scrape"].forEach(function (kind) {
    var button = document.querySelector("[data-settings-test-" + kind + "]");
    if (!button) return;
    button.addEventListener("click", function () {
      var form = button.closest("form");
      var csrfField = form.querySelector('[name="csrf_token"]');
      var output = form.querySelector("[data-settings-test-result]");
      button.disabled = true;
      output.textContent = "";
      fetch("/settings/assistant/test-" + kind, {
        method: "POST",
        credentials: "same-origin",
        headers: {"X-CSRF-Token": csrfField ? csrfField.value : ""}
      }).then(function (response) {
        return response.json();
      }).then(function (result) {
        var details = [];
        if (result.status) details.push("HTTP " + result.status);
        if (result.error) details.push(result.error);
        if (Number.isFinite(result.latency_ms)) details.push(result.latency_ms + " ms");
        output.textContent = [result.message].concat(details).filter(Boolean).join(" — ");
      }).catch(function (error) {
        output.textContent = error.message;
      }).then(function () {
        button.disabled = false;
      });
    });
  });

  function parseDecimalToScaled(raw, scale) {
    var s = String(raw || "").trim().replace(/\s+/g, "").replace(",", ".");
    if (!s) {
      return 0;
    }
    var neg = false;
    if (s.charAt(0) === "-") {
      neg = true;
      s = s.slice(1);
    }
    var parts = s.split(".");
    if (parts.length > 2) {
      return 0;
    }
    var whole = parseInt(parts[0] || "0", 10);
    if (isNaN(whole)) {
      return 0;
    }
    var fracStr = parts[1] || "";
    var digits = Math.round(Math.log10(scale));
    while (fracStr.length < digits) {
      fracStr += "0";
    }
    fracStr = fracStr.slice(0, digits);
    var frac = parseInt(fracStr || "0", 10);
    if (isNaN(frac)) {
      return 0;
    }
    var res = whole * scale + frac;
    return neg ? -res : res;
  }

  function halfUpDiv(num, den) {
    if (num >= 0) {
      return Math.floor((num + Math.floor(den / 2)) / den);
    }
    return -Math.floor((-num + Math.floor(den / 2)) / den);
  }

  function formatEUR(cents, lang) {
    var neg = cents < 0;
    var abs = Math.abs(cents);
    var whole = Math.floor(abs / 100);
    var frac = abs % 100;
    var sep = lang === "fi" ? " " : ",";
    var dec = lang === "fi" ? "," : ".";
    var wholeStr = String(whole).replace(/\B(?=(\d{3})+(?!\d))/g, sep);
    var fracStr = frac < 10 ? "0" + frac : String(frac);
    return (neg ? "-" : "") + wholeStr + dec + fracStr + " €";
  }

  function initMainBehaviors(mainEl) {
    if (!mainEl) return;
    var docLang = themeRoot.lang;
    var fyMonth = mainEl.querySelector("#fy-start-month");
    var bookStart = mainEl.querySelector("#book-start-date");
    if (fyMonth && bookStart) {
      var now = new Date();
      function fyStart(month) {
        var year = now.getFullYear() - (month > now.getMonth() + 1 ? 1 : 0);
        return year + "-" + String(month).padStart(2, "0") + "-01";
      }
      var previousStart = fyStart(Number(fyMonth.value));
      fyMonth.addEventListener("change", function () {
        var nextStart = fyStart(Number(fyMonth.value));
        if (bookStart.value === previousStart) bookStart.value = nextStart;
        previousStart = nextStart;
      });
    }
    var vatToggle = mainEl.querySelector("[data-vat-toggle]");
    var vatFields = mainEl.querySelectorAll("[data-vat-fields]");
    if (vatToggle && vatFields.length > 0) {
      var syncVATVisibility = function () {
        vatFields.forEach(function (el) {
          el.classList.toggle("is-hidden", !vatToggle.checked);
        });
      };
      vatToggle.addEventListener("change", syncVATVisibility);
      syncVATVisibility();
    }
    mainEl.querySelectorAll("[data-print-btn]").forEach(function (btn) {
      btn.addEventListener("click", function () { window.print(); });
    });

    // Follow the selected rate family across tax-date boundaries.
    function syncRateOptions(select, date, family) {
      var selected = select.options[select.selectedIndex];
      if (!family && selected) family = selected.dataset.family;
      Array.prototype.forEach.call(select.options, function (opt) {
        var from = opt.dataset.from;
        var to = opt.dataset.to;
        opt.hidden = !!date && ((from && date < from) || (to && date >= to));
        if (date && !opt.hidden && opt.dataset.family === family) select.value = opt.value;
      });
    }

    // Dynamic sales / purchase invoice form lines & live totals.
    mainEl.querySelectorAll("[data-invoice-form]").forEach(function (form) {
    var mode = form.getAttribute("data-invoice-form"); // "sales" or "purchase"
    var receipt = form.querySelector("#p-receipt");
    if (receipt) {
      var selection = document.createElement("output");
      receipt.after(selection);
      receipt.addEventListener("change", function () {
        selection.textContent = Array.from(receipt.files, function (file) { return file.name; }).join(", ");
      });
    }
    var vatReg = form.getAttribute("data-vat-registered") === "1";
    var invoiceDate = form.querySelector('[name="date"]');
    var outsideHint = form.querySelector("[data-vat-outside]");
    var body = form.querySelector("[data-lines-body]");
    var addBtn = form.querySelector("[data-add-line]");
    var treatSel = form.querySelector("[data-vat-treatment]");
    var contactSel = form.querySelector("[data-contact-select]");
    var contactNameInput = form.querySelector("[data-contact-name]");
    var rcHint = form.querySelector("[data-rc-hint]");
    var productError = form.querySelector("[data-product-error]");
    var pendingProduct = new WeakMap();

    if (contactSel && contactNameInput) {
      contactSel.addEventListener("change", function () {
        var opt = contactSel.options[contactSel.selectedIndex];
        if (opt && opt.value) {
          contactNameInput.value = opt.getAttribute("data-name") || opt.textContent.trim();
        }
      });
    }

    var vatDateInput = form.querySelector("[data-vat-date]");
    var basisSel = form.querySelector("[data-price-basis]");
    var reverseCodes = {eu_goods: true, eu_services: true, non_eu_services: true};

    function taxDate() {
      return (vatDateInput && vatDateInput.value) || invoiceDate.value;
    }

    function applyVAT(row, code, family, rateBP) {
      row.querySelector("[data-line-code]").value = code;
      row.querySelector("[data-line-grounds]").value = "";
      var rate = row.querySelector("[data-line-rate]");
      delete rate.dataset.inScopeRate;
      rate.value = String(rateBP || 0);
      if (family) syncRateOptions(rate, taxDate(), family);
    }

    function applyAccount(row, account) {
      var desc = row.querySelector('[name="line_description"]');
      if (!desc.value && account.dataset.defaultDescription) desc.value = account.dataset.defaultDescription;
      var treatment = account.dataset.defaultTreatment;
      if (!treatment) return;
      var family = account.dataset.defaultFamily;
      applyVAT(row, treatment === "domestic" ? "domestic_" + family : treatment, family, 0);
    }

    async function applyProduct(row, picker) {
      var id = picker.value;
      picker.value = "";
      productError.hidden = true;
      if (!id) return;
      var request = {};
      pendingProduct.set(row, request);
      var date = taxDate();
      var purchase = mode === "purchase";
      try {
        var params = new URLSearchParams({date: date, purchase: purchase ? "1" : "0"});
        var response = await fetch("/products/" + encodeURIComponent(id) + "/line-defaults?" + params);
        if (!response.ok) throw new Error("product defaults unavailable");
        var line = await response.json();
        if (!row.isConnected || pendingProduct.get(row) !== request || date !== taxDate()) return;
        var account = row.querySelector('[name="line_account_id"]');
        if (!Array.from(account.options).some(function (opt) { return opt.value === String(line.account_id); })) {
          throw new Error("product account unavailable");
        }
        account.value = String(line.account_id);
        row.querySelector('[name="line_description"]').value = line.description;
        row.querySelector('[name="line_unit"]').value = line.unit;
        var price = line.unit_price_cents;
        var liable = vatReg && date >= form.dataset.vatStart && (!form.dataset.vatEnd || date <= form.dataset.vatEnd);
        if (basisSel.value === "gross" && (purchase ? !reverseCodes[line.vat_code] : liable)) {
          price += halfUpDiv(price * line.vat_rate_bp, 10000);
        }
        row.querySelector("[data-line-price]").value = (price / 100).toFixed(2);
        applyVAT(row, line.vat_code, line.rate_family, line.vat_rate_bp);
        recalcInvoice();
      } catch (error) {
        if (row.isConnected && pendingProduct.get(row) === request) productError.hidden = false;
      }
    }

    function recalcInvoice() {
      var date = taxDate();
      var liable = vatReg && date >= form.dataset.vatStart && (!form.dataset.vatEnd || date <= form.dataset.vatEnd);
      if (outsideHint) outsideHint.hidden = liable;
      var treat = treatSel ? treatSel.value : "domestic";
      var gross = basisSel && basisSel.value === "gross";
      var anyReverse = false;

      var totalNet = 0;
      var totalVAT = 0;
      var totalGross = 0;

      body.querySelectorAll("[data-line-row]").forEach(function (row) {
        var qtyInput = row.querySelector("[data-line-qty]");
        var priceInput = row.querySelector("[data-line-price]");
        var rateSelect = row.querySelector("[data-line-rate]");
        var codeSelect = row.querySelector("[data-line-code]");
        var grounds = row.querySelector("[data-line-grounds]");
        var netCell = row.querySelector("[data-line-net]");
        var vatCell = row.querySelector("[data-line-vat]");
        var grossCell = row.querySelector("[data-line-gross]");
        var code = (codeSelect && codeSelect.value) || treat;
        var reverse = mode === "purchase" && reverseCodes[code] === true;

        if (grounds) grounds.hidden = code !== "exempt";
        var zeroRate = code === "exempt" || code === "out_of_scope" ||
          (mode === "sales" && (!liable || code === "zero_rated_export" || reverseCodes[code] === true));
        if (rateSelect && zeroRate) {
          if (!rateSelect.hasAttribute("data-in-scope-rate")) rateSelect.dataset.inScopeRate = rateSelect.value;
          rateSelect.value = "0";
        } else if (rateSelect && rateSelect.hasAttribute("data-in-scope-rate")) {
          rateSelect.value = rateSelect.dataset.inScopeRate;
          delete rateSelect.dataset.inScopeRate;
        }
        var family = !zeroRate && code.indexOf("domestic_") === 0 ? code.slice(9) : "";
        if (rateSelect) syncRateOptions(rateSelect, date, family);
        var qtyMilli = parseDecimalToScaled(qtyInput ? qtyInput.value : "1", 1000);
        var priceCents = parseDecimalToScaled(priceInput ? priceInput.value : "0", 100);
        var rateBP = rateSelect ? parseInt(rateSelect.value || "0", 10) : 0;

        anyReverse = anyReverse || (reverse && liable);

        var net;
        var vat;
        var lineGross;
        if (gross && !reverse) {
          lineGross = halfUpDiv(qtyMilli * priceCents, 1000);
          vat = halfUpDiv(lineGross * rateBP, 10000 + rateBP);
          net = lineGross - vat;
        } else {
          net = halfUpDiv(qtyMilli * priceCents, 1000);
          vat = halfUpDiv(net * rateBP, 10000);
          lineGross = reverse ? net : net + vat;
        }

        totalNet += net;
        totalVAT += vat;
        totalGross += lineGross;

        if (netCell) netCell.textContent = formatEUR(net, docLang);
        if (vatCell) vatCell.textContent = formatEUR(vat, docLang);
        if (grossCell) grossCell.textContent = formatEUR(lineGross, docLang);
      });
      if (rcHint) rcHint.classList.toggle("is-hidden", !anyReverse);

      var netEl = form.querySelector("[data-total-net]");
      var vatEl = form.querySelector("[data-total-vat]");
      var grossEl = form.querySelector("[data-total-gross]");
      if (netEl) netEl.textContent = formatEUR(totalNet, docLang);
      if (vatEl) vatEl.textContent = formatEUR(totalVAT, docLang);
      if (grossEl) grossEl.textContent = formatEUR(totalGross, docLang);
    }

    if (addBtn && body) {
      addBtn.addEventListener("click", function () {
        var rows = body.querySelectorAll("[data-line-row]");
        if (rows.length === 0) return;
        var clone = rows[0].cloneNode(true);
        clone.querySelectorAll("input").forEach(function (inp) {
          if (inp.hasAttribute("data-line-qty")) {
            inp.value = "1";
          } else {
            inp.value = "";
          }
        });
        // A new line inherits the document, not the first line's VAT overrides.
        clone.querySelector("[data-line-code]").value = "";
        clone.querySelector("[data-line-grounds]").value = "";
        clone.querySelector('[name="line_account_id"]').value = "";
        var picker = clone.querySelector("[data-line-product]");
        if (picker) picker.value = "";
        var rate = clone.querySelector("[data-line-rate]");
        delete rate.dataset.inScopeRate;
        rate.value = document.documentElement.getAttribute("data-default-vat-bp");
        body.appendChild(clone);
        recalcInvoice();
      });
    }

    if (body) {
      body.addEventListener("click", function (e) {
        var btn = e.target.closest("[data-remove-line]");
        if (!btn) return;
        var rows = body.querySelectorAll("[data-line-row]");
        if (rows.length <= 1) return;
        var row = btn.closest("[data-line-row]");
        if (row) row.remove();
        recalcInvoice();
      });
      body.addEventListener("input", function (event) {
        pendingProduct.delete(event.target.closest("[data-line-row]"));
        recalcInvoice();
      });
      body.addEventListener("change", function (event) {
        var row = event.target.closest("[data-line-row]");
        if (!row) return;
        pendingProduct.delete(row);
        if (event.target.hasAttribute("data-line-product")) {
          applyProduct(row, event.target);
        } else if (event.target.name === "line_account_id") {
          var option = event.target.options[event.target.selectedIndex];
          if (option) applyAccount(row, option);
        }
        recalcInvoice();
      });
    }
    if (treatSel) {
      treatSel.addEventListener("change", recalcInvoice);
    }
    if (basisSel) {
      basisSel.addEventListener("change", recalcInvoice);
    }
    if (vatDateInput) {
      vatDateInput.addEventListener("input", recalcInvoice);
    }
    invoiceDate.addEventListener("input", recalcInvoice);
    recalcInvoice();
  });

    // Dynamic manual journal entry form + live balance check.
    mainEl.querySelectorAll("[data-journal-form]").forEach(function (form) {
    var body = form.querySelector("[data-jlines-body]");
    var addBtn = form.querySelector("[data-add-jline]");
    var debitOut = form.querySelector("[data-j-debit-total]");
    var creditOut = form.querySelector("[data-j-credit-total]");
    var diffOut = form.querySelector("[data-j-diff]");
    var statusBadge = form.querySelector("[data-j-status]");
    var okLabel = form.getAttribute("data-ok-label") || "Balanced";
    var badLabel = form.getAttribute("data-bad-label") || "Unbalanced";
    var journalDate = form.querySelector('[name="date"]');

    function recalcJournal() {
      var sumDebit = 0;
      var sumCredit = 0;
      body.querySelectorAll("[data-jline-row]").forEach(function (row) {
        var dInp = row.querySelector("[data-j-debit]");
        var cInp = row.querySelector("[data-j-credit]");
        var rate = row.querySelector('[name="line_vat_rate_bp"]');
        if (rate && journalDate) syncRateOptions(rate, journalDate.value);
        sumDebit += parseDecimalToScaled(dInp ? dInp.value : "0", 100);
        sumCredit += parseDecimalToScaled(cInp ? cInp.value : "0", 100);
      });
      var diff = sumDebit - sumCredit;
      if (debitOut) debitOut.textContent = formatEUR(sumDebit, docLang);
      if (creditOut) creditOut.textContent = formatEUR(sumCredit, docLang);
      if (diffOut) diffOut.textContent = formatEUR(diff, docLang);
      if (statusBadge) {
        if (sumDebit > 0 && diff === 0) {
          statusBadge.textContent = okLabel;
          statusBadge.className = "badge badge-success";
        } else {
          statusBadge.textContent = badLabel;
          statusBadge.className = "badge badge-danger";
        }
      }
    }

    if (addBtn && body) {
      addBtn.addEventListener("click", function () {
        var rows = body.querySelectorAll("[data-jline-row]");
        if (rows.length === 0) return;
        var clone = rows[0].cloneNode(true);
        clone.querySelectorAll("input").forEach(function (inp) {
          inp.value = "";
        });
        clone.querySelector('[name="line_account_id"]').value = "";
        clone.querySelector('[name="line_vat_class"]').value = "";
        clone.querySelector('[name="line_vat_rate_bp"]').value = "0";
        body.appendChild(clone);
        recalcJournal();
      });
    }

    if (body) {
      body.addEventListener("click", function (e) {
        var btn = e.target.closest("[data-remove-jline]");
        if (!btn) return;
        var rows = body.querySelectorAll("[data-jline-row]");
        if (rows.length <= 2) return;
        var row = btn.closest("[data-jline-row]");
        if (row) row.remove();
        recalcJournal();
      });
      body.addEventListener("input", recalcJournal);
      body.addEventListener("change", function (e) {
        if (e.target.name === "line_account_id") {
          var row = e.target.closest("[data-jline-row]");
          var option = e.target.options[e.target.selectedIndex];
          var desc = row.querySelector('[name="line_description"]');
          if (!desc.value && option.dataset.defaultDescription) desc.value = option.dataset.defaultDescription;
          var vatClass = row.querySelector('[name="line_vat_class"]');
          var rate = row.querySelector('[name="line_vat_rate_bp"]');
          vatClass.value = "";
          rate.value = "0";
          if (option.dataset.defaultTreatment === "domestic" && option.dataset.vatClass) {
            vatClass.value = option.dataset.vatClass;
            syncRateOptions(rate, journalDate.value, option.dataset.defaultFamily);
          }
        }
        recalcJournal();
      });
    }
    if (journalDate) journalDate.addEventListener("input", recalcJournal);
    recalcJournal();
  });
  }

  document.addEventListener("input", function (event) {
    var form = event.target.closest && event.target.closest("#main-content form");
    if (form) form.setAttribute("data-dirty", "1");
  });
  document.addEventListener("change", function (event) {
    var form = event.target.closest && event.target.closest("#main-content form");
    if (form) form.setAttribute("data-dirty", "1");
  });
  document.addEventListener("click", function (event) {
    var changed = event.target.closest && event.target.closest("[data-add-line], [data-remove-line], [data-add-jline], [data-remove-jline]");
    var form = changed && changed.closest("#main-content form");
    if (form) form.setAttribute("data-dirty", "1");
  });

  function refreshMainFragment() {
    var main = document.querySelector("#main-content");
    if (!main) return Promise.reject(new Error("Page content is unavailable."));
    return fetch(window.location.href, {
      credentials: "same-origin",
      headers: {"X-FK-Fragment": "main"}
    }).then(function (response) {
      if (!response.ok) throw new Error("Page refresh failed (" + response.status + ").");
      return response.text().then(function (html) { return {response: response, html: html}; });
    }).then(function (result) {
      main.innerHTML = result.html;
      var context = result.response.headers.get("X-FK-Page-Context");
      if (context) {
        var encoded = context.replace(/-/g, "+").replace(/_/g, "/");
        while (encoded.length % 4) encoded += "=";
        var binary = window.atob(encoded);
        var bytes = new Uint8Array(binary.length);
        for (var i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
        main.setAttribute("data-page-context", new TextDecoder().decode(bytes));
      }
      var resource = result.response.headers.get("X-FK-Page-Resource");
      if (resource) main.setAttribute("data-page-resource", resource);
      initMainBehaviors(main);
      return main;
    });
  }

  window.FKApp = Object.freeze({refreshMain: refreshMainFragment});
  initMainBehaviors(document.querySelector("#main-content"));

  function mountAssistantSurfaces() {
    if (!window.FKChat) return;
    var page = document.querySelector("[data-assistant-page]");
    if (page) window.FKChat.mountPage(page);
    var widget = document.querySelector("[data-chat-widget]");
    if (widget) window.FKChat.mountWidget(widget);
  }
  if (window.FKChat) mountAssistantSurfaces();
  else document.addEventListener("DOMContentLoaded", mountAssistantSurfaces, {once: true});
})();
