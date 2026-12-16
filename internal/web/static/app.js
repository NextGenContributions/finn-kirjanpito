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
          themeForm.querySelector("button").textContent = themeForm.getAttribute("data-" + mode + "-label");
          themeForm.querySelector('[name="theme"]').value = mode === "system" ? "light" : mode === "light" ? "dark" : "system";
        }).catch(function () { themeForm.submit(); });
    });
  }
  var navToggle = document.querySelector("[data-nav-toggle]");
  var navMenu = document.querySelector("[data-nav-menu]");
  if (navToggle && navMenu) {
    navToggle.addEventListener("click", function () {
      var expanded = navMenu.classList.toggle("is-open");
      navToggle.setAttribute("aria-expanded", expanded ? "true" : "false");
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

  var docLang = document.documentElement.lang === "fi" ? "fi" : "en";

  function renderSafeMarkdown(target, source) {
    target.replaceChildren();
    var lines = String(source || "").split("\n");
    var paragraph = [];
    var list = null;
    var code = null;
    function inline(container, text) {
      var tokenPattern = /\*\*[^*\n]+\*\*|`[^`\n]+`|\[[^\]\n]+\]\((?:https?:\/\/|\/)[^)]+\)/g;
      var last = 0;
      var match;
      while ((match = tokenPattern.exec(text)) !== null) {
        container.appendChild(document.createTextNode(text.slice(last, match.index)));
        var token = match[0];
        var node;
        if (token.indexOf("**") === 0) {
          node = document.createElement("strong");
          node.textContent = token.slice(2, -2);
        } else if (token.charAt(0) === "`") {
          node = document.createElement("code");
          node.textContent = token.slice(1, -1);
        } else {
          var parts = token.slice(1, -1).split("](");
          var href = parts[1];
          if (href.indexOf("//") !== 0 && (href.charAt(0) === "/" || /^https?:\/\//i.test(href))) {
            node = document.createElement("a");
            node.textContent = parts[0];
            node.href = href;
            if (/^https?:\/\//i.test(href)) node.rel = "noopener noreferrer";
          } else {
            node = document.createTextNode(token);
          }
        }
        container.appendChild(node);
        last = tokenPattern.lastIndex;
      }
      container.appendChild(document.createTextNode(text.slice(last)));
    }
    function flushParagraph() {
      if (!paragraph.length) return;
      var p = document.createElement("p");
      inline(p, paragraph.join(" "));
      target.appendChild(p);
      paragraph = [];
    }
    function flushList() {
      if (!list) return;
      target.appendChild(list);
      list = null;
    }
    lines.forEach(function (line) {
      if (line.indexOf("```") === 0) {
        flushParagraph();
        flushList();
        if (code) {
          target.appendChild(code);
          code = null;
        } else {
          code = document.createElement("pre");
          code.appendChild(document.createElement("code"));
        }
        return;
      }
      if (code) {
        code.firstChild.appendChild(document.createTextNode(line + "\n"));
        return;
      }
      var heading = /^(#{1,3})\s+(.+)$/.exec(line);
      if (heading) {
        flushParagraph();
        flushList();
        var title = document.createElement("h" + heading[1].length);
        inline(title, heading[2]);
        target.appendChild(title);
        return;
      }
      var item = /^\s*[-*]\s+(.+)$/.exec(line);
      if (item) {
        flushParagraph();
        if (!list) list = document.createElement("ul");
        var li = document.createElement("li");
        inline(li, item[1]);
        list.appendChild(li);
        return;
      }
      flushList();
      if (!line.trim()) flushParagraph();
      else paragraph.push(line.trim());
    });
    flushParagraph();
    flushList();
    if (code) target.appendChild(code);
  }

  function appendAssistantMessage(transcriptEl, role, text, labels) {
    var article = document.createElement("article");
    article.className = "assistant-message " + (role === "user" ? "assistant-message-user" : "assistant-message-agent");
    var heading = document.createElement("h3");
    heading.textContent = role === "user" ? labels.you : labels.name;
    var body = document.createElement("div");
    if (text) renderSafeMarkdown(body, text);
    article.appendChild(heading);
    article.appendChild(body);
    transcriptEl.appendChild(article);
    transcriptEl.scrollTop = transcriptEl.scrollHeight;
    return {article: article, body: body};
  }

  function appendAttachmentLinks(message, files) {
    (files || []).forEach(function (file) {
      var id = file.attachment_id || file.id;
      if (!id || !file.filename) return;
      var link = document.createElement("a");
      link.className = "assistant-attachment-chip";
      link.href = "/assistant/api/attachments/" + encodeURIComponent(id);
      link.target = "_blank";
      link.rel = "noopener";
      link.textContent = file.filename;
      message.article.appendChild(link);
    });
  }

  function appendAssistantTool(transcriptEl, payload, labels) {
    var card = document.createElement("details");
    card.className = "assistant-tool-row";
    var heading = document.createElement("summary");
    heading.textContent = payload.name || "";
    var detail = document.createElement("p");
    detail.textContent = formatToolArgs(payload.args_summary);
    card.appendChild(heading);
    card.appendChild(detail);
    if (payload.summary) {
      var result = document.createElement("p");
      result.textContent = payload.summary;
      card.appendChild(result);
    }

    function formatToolArgs(value) {
      if (value == null || value === "") return "";
      if (typeof value === "string") return value;
      try { return JSON.stringify(value, null, 2); } catch (error) { return ""; }
    }
    if (payload.link) {
      var link = document.createElement("a");
      link.href = payload.link;
      link.textContent = labels.open;
      card.appendChild(link);
    }
    transcriptEl.appendChild(card);
    return card;
  }

  function consumeSSE(response, onEvent) {
    if (!response.ok) return response.text().then(function (text) { throw new Error(text || "Request failed"); });
    if (!response.body) return Promise.reject(new Error("Streaming is unavailable"));
    var reader = response.body.getReader();
    var decoder = new TextDecoder();
    var pending = "";
    function parseFrame(frame) {
      var eventName = "message";
      var data = [];
      frame.split("\n").forEach(function (line) {
        if (line.indexOf("event:") === 0) eventName = line.slice(6).trim();
        else if (line.indexOf("data:") === 0) data.push(line.slice(5).trim());
      });
      if (data.length) onEvent(eventName, JSON.parse(data.join("\n")));
    }
    function read() {
      return reader.read().then(function (part) {
        pending += decoder.decode(part.value || new Uint8Array(), {stream: !part.done}).replace(/\r\n/g, "\n");
        var boundary;
        while ((boundary = pending.indexOf("\n\n")) >= 0) {
          parseFrame(pending.slice(0, boundary));
          pending = pending.slice(boundary + 2);
        }
        if (part.done) {
          if (pending) parseFrame(pending);
          return;
        }
        return read();
      });
    }
    return read();
  }

  function initMainBehaviors(mainEl) {
    if (!mainEl) return;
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

    // Dynamic sales / purchase invoice form lines & live totals.
    mainEl.querySelectorAll("[data-invoice-form]").forEach(function (form) {
    var mode = form.getAttribute("data-invoice-form"); // "sales" or "purchase"
    var vatReg = form.getAttribute("data-vat-registered") === "1";
    var body = form.querySelector("[data-lines-body]");
    var addBtn = form.querySelector("[data-add-line]");
    var treatSel = form.querySelector("[data-vat-treatment]");
    var contactSel = form.querySelector("[data-contact-select]");
    var contactNameInput = form.querySelector("[data-contact-name]");
    var rcHint = form.querySelector("[data-rc-hint]");

    if (contactSel && contactNameInput) {
      contactSel.addEventListener("change", function () {
        var opt = contactSel.options[contactSel.selectedIndex];
        if (opt && opt.value) {
          contactNameInput.value = opt.getAttribute("data-name") || opt.textContent.trim();
        }
      });
    }

    function recalcInvoice() {
      var treat = treatSel ? treatSel.value : "domestic";
      if (rcHint) {
        if (treat === "reverse_charge" || treat === "eu_b2b") {
          rcHint.classList.remove("is-hidden");
        } else {
          rcHint.classList.add("is-hidden");
        }
      }

      var totalNet = 0;
      var totalVAT = 0;
      var totalGross = 0;

      body.querySelectorAll("[data-line-row]").forEach(function (row) {
        var qtyInput = row.querySelector("[data-line-qty]");
        var priceInput = row.querySelector("[data-line-price]");
        var rateSelect = row.querySelector("[data-line-rate]");
        var netCell = row.querySelector("[data-line-net]");
        var vatCell = row.querySelector("[data-line-vat]");
        var grossCell = row.querySelector("[data-line-gross]");

        var qtyMilli = parseDecimalToScaled(qtyInput ? qtyInput.value : "1", 1000);
        var priceCents = parseDecimalToScaled(priceInput ? priceInput.value : "0", 100);
        var rateBP = rateSelect ? parseInt(rateSelect.value || "0", 10) : 0;

        if (!vatReg) {
          rateBP = 0;
        } else if (mode === "sales" && treat !== "domestic") {
          rateBP = 0;
        } else if (mode === "purchase" && treat === "exempt") {
          rateBP = 0;
        } else if (mode === "purchase" && (treat === "reverse_charge" || treat === "eu_b2b") && rateBP === 0) {
          rateBP = parseInt(document.documentElement.getAttribute("data-default-vat-bp"), 10);
        }

        var net = halfUpDiv(qtyMilli * priceCents, 1000);
        var vat = halfUpDiv(net * rateBP, 10000);
        var gross = net + vat;
        if (mode === "purchase" && (treat === "reverse_charge" || treat === "eu_b2b")) {
          gross = net;
        }

        totalNet += net;
        totalVAT += vat;
        totalGross += gross;

        if (netCell) netCell.textContent = formatEUR(net, docLang);
        if (vatCell) vatCell.textContent = formatEUR(vat, docLang);
        if (grossCell) grossCell.textContent = formatEUR(gross, docLang);
      });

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
      body.addEventListener("input", recalcInvoice);
      body.addEventListener("change", recalcInvoice);
    }
    if (treatSel) {
      treatSel.addEventListener("change", recalcInvoice);
    }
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

    function recalcJournal() {
      var sumDebit = 0;
      var sumCredit = 0;
      body.querySelectorAll("[data-jline-row]").forEach(function (row) {
        var dInp = row.querySelector("[data-j-debit]");
        var cInp = row.querySelector("[data-j-credit]");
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
      body.addEventListener("change", recalcJournal);
    }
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

  var assistantPage = document.querySelector("[data-assistant-page]");
  if (assistantPage) {
    var transcript = assistantPage.querySelector("[data-assistant-transcript]");
    var composer = assistantPage.querySelector("[data-assistant-composer]");
    var csrf = assistantPage.getAttribute("data-csrf");
    var conversationID = assistantPage.getAttribute("data-conversation-id");
    var attached = [];
    var activeAssistantMessage = null;
    var activeToolRow = null;
    var errorBox = assistantPage.querySelector("[data-assistant-error]");

    function attachPageFile(item) {
      if (attached.some(function (file) { return file.id === item.id; })) return;
      attached.push(item);
      var label = document.createElement("span");
      label.className = "assistant-attachment-chip";
      label.setAttribute("data-attachment-id", item.id);
      label.textContent = item.filename;
      assistantPage.querySelector("[data-assistant-attached]").appendChild(label);
    }

    assistantPage.querySelectorAll("[data-assistant-tab]").forEach(function (tab) {
      tab.addEventListener("click", function () {
        var target = tab.getAttribute("data-assistant-tab");
        assistantPage.querySelectorAll("[data-assistant-tab]").forEach(function (button) {
          var active = button === tab;
          button.classList.toggle("btn-primary", active);
          button.classList.toggle("btn-ghost", !active);
          button.setAttribute("aria-pressed", active ? "true" : "false");
        });
        assistantPage.querySelectorAll("[data-assistant-panel]").forEach(function (panel) {
          panel.hidden = panel.getAttribute("data-assistant-panel") !== target;
        });
      });
    });

    function appendMessage(role, text) {
      return appendAssistantMessage(transcript, role, text, {
        you: assistantPage.getAttribute("data-you-label"),
        name: assistantPage.getAttribute("data-name-label")
      });
    }

    function showStreamError(message) {
      errorBox.hidden = false;
      errorBox.textContent = message || assistantPage.getAttribute("data-error-label");
      var reconnect = document.createElement("button");
      reconnect.type = "button";
      reconnect.className = "btn btn-sm btn-ghost";
      reconnect.textContent = assistantPage.getAttribute("data-reconnect-label");
      reconnect.addEventListener("click", function () { window.location.reload(); });
      errorBox.appendChild(document.createTextNode(" "));
      errorBox.appendChild(reconnect);
    }

    function consumeEvents(response, onEvent) {
      return consumeSSE(response, onEvent).catch(function () {
        showStreamError(assistantPage.getAttribute("data-error-label"));
      });
    }

    function submitConfirmation(token, button) {
      var card = button.closest(".assistant-confirmation");
      card.querySelectorAll("button").forEach(function (item) { item.disabled = true; });
      fetch("/assistant/" + encodeURIComponent(conversationID) + "/confirm", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
        body: JSON.stringify({token: token})
      }).then(function (response) {
        activeAssistantMessage = null;
        activeToolRow = null;
        return consumeSSE(response, function (name, payload) {
          if (name === "tool_result") card.remove();
          handleEvent(name, payload);
        });
      }).catch(function (error) {
        card.querySelectorAll("button").forEach(function (item) { item.disabled = false; });
        showStreamError(error.message);
      });
    }

    function cancelConfirmation(token, button) {
      var card = button.closest(".assistant-confirmation");
      card.querySelectorAll("button").forEach(function (item) { item.disabled = true; });
      fetch("/assistant/api/conversations/" + encodeURIComponent(conversationID) + "/cancel-confirm", {
        method: "POST", credentials: "same-origin",
        headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
        body: JSON.stringify({token: token})
      }).then(function (response) {
        if (!response.ok) return response.text().then(function (text) { throw new Error(text || "Request failed"); });
        window.location.reload();
      }).catch(function (error) {
        card.querySelectorAll("button").forEach(function (item) { item.disabled = false; });
        showStreamError(error.message);
      });
    }

    function handleEvent(eventName, payload) {
      if (eventName === "message_start") {
        activeAssistantMessage = null;
        activeToolRow = null;
        activeAssistantMessage = appendMessage("assistant", "");
      } else if (eventName === "text_delta") {
        if (!activeAssistantMessage) activeAssistantMessage = appendMessage("assistant", "");
        activeAssistantMessage.body.textContent += payload.delta || "";
        transcript.scrollTop = transcript.scrollHeight;
      } else if (eventName === "tool_start") {
        activeAssistantMessage = null;
        activeToolRow = null;
        activeToolRow = appendAssistantTool(transcript, payload, {
          open: assistantPage.getAttribute("data-open-label")
        });
      } else if (eventName === "tool_result") {
        if (!activeToolRow) {
          activeToolRow = document.createElement("article");
          activeToolRow.className = "assistant-tool-row";
          transcript.appendChild(activeToolRow);
        }
        var summary = document.createElement("p");
        summary.textContent = payload.summary || "";
        activeToolRow.appendChild(summary);
        var status = document.createElement("span");
        status.className = "badge " + (payload.is_error ? "badge-danger" : "badge-success");
        status.textContent = payload.is_error ? assistantPage.getAttribute("data-tool-error-label") : assistantPage.getAttribute("data-tool-success-label");
        activeToolRow.appendChild(status);
        if (payload.link) {
          var link = document.createElement("a");
          link.href = payload.link;
          link.textContent = assistantPage.getAttribute("data-open-label");
          activeToolRow.appendChild(link);
        }
        activeToolRow = null;
      } else if (eventName === "confirm_required") {
        var card = document.createElement("article");
        card.className = "assistant-confirmation";
        var message = document.createElement("p");
        message.textContent = payload.summary || payload.tool_name || "";
        var button = document.createElement("button");
        button.type = "button";
        button.className = "btn btn-primary";
        button.textContent = assistantPage.getAttribute("data-confirm-label");
        button.addEventListener("click", function () { submitConfirmation(payload.token, button); });
        var cancel = document.createElement("button");
        cancel.type = "button";
        cancel.className = "btn btn-ghost";
        cancel.textContent = assistantPage.getAttribute("data-cancel-label");
        cancel.addEventListener("click", function () { cancelConfirmation(payload.token, cancel); });
        card.appendChild(message);
        card.appendChild(button);
        card.appendChild(cancel);
        transcript.appendChild(card);
      } else if (eventName === "error") {
        showStreamError(payload.message);
      } else if (eventName === "done") {
        if (activeAssistantMessage) renderSafeMarkdown(activeAssistantMessage.body, activeAssistantMessage.body.textContent);
        activeAssistantMessage = null;
        activeToolRow = null;
      }
    }

    if (composer) {
      composer.addEventListener("submit", function (event) {
        event.preventDefault();
        var field = composer.querySelector("[name=message]");
        var message = field.value.trim();
        if (!message) return;
        if (errorBox) {
          errorBox.hidden = true;
          errorBox.textContent = "";
        }
        appendAttachmentLinks(appendMessage("user", message), attached);
        activeAssistantMessage = null;
        activeToolRow = null;
        var attachmentIDs = attached.map(function (item) { return item.id; });
        attached = [];
        assistantPage.querySelector("[data-assistant-attached]").textContent = "";
        field.value = "";
        fetch("/assistant/" + encodeURIComponent(conversationID) + "/message", {
          method: "POST",
          credentials: "same-origin",
          headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
          body: JSON.stringify({
            message: message,
            attachment_ids: attachmentIDs,
            page_context: {route: window.location.pathname, title: document.title, resource: "assistant"}
          })
        }).then(function (response) {
          return consumeEvents(response, handleEvent);
        }).catch(function (error) {
          showStreamError(error.message);
        });
      });

      var fileInput = assistantPage.querySelector("[data-assistant-file]");
      if (fileInput) {
        fileInput.addEventListener("change", function () {
          if (!fileInput.files || !fileInput.files.length) return;
          var file = fileInput.files[0];
          var data = new FormData();
          data.append("file", file);
          fetch("/assistant/" + encodeURIComponent(conversationID) + "/attachments", {
            method: "POST",
            credentials: "same-origin",
            headers: {"X-CSRF-Token": csrf},
            body: data
          }).then(function (response) {
            if (!response.ok) return response.text().then(function (text) { throw new Error(text || "Upload failed"); });
            return response.json();
          }).then(function (item) {
            attachPageFile(item);
            var panel = assistantPage.querySelector('[data-assistant-panel="library"]');
            var list = panel.querySelector(".assistant-library-list");
            if (!list) {
              var emptyLabel = panel.querySelector(".muted");
              if (emptyLabel) emptyLabel.remove();
              list = document.createElement("ul");
              list.className = "assistant-library-list";
              panel.appendChild(list);
            }
            var row = document.createElement("li");
            row.setAttribute("data-library-item", item.id);
            var info = document.createElement("div");
            var filename = document.createElement("strong");
            filename.textContent = item.filename;
            var metadata = document.createElement("span");
            metadata.textContent = item.mime + " · " + item.size + " bytes";
            info.appendChild(filename);
            info.appendChild(metadata);
            var actions = document.createElement("div");
            actions.className = "btn-group";
            var open = document.createElement("a");
            open.className = "btn btn-sm btn-ghost";
            open.href = "/assistant/library/" + encodeURIComponent(item.id);
            open.target = "_blank";
            open.rel = "noopener";
            open.textContent = assistantPage.getAttribute("data-preview-label");
            actions.appendChild(open);
            var attach = document.createElement("button");
            attach.type = "button";
            attach.className = "btn btn-sm btn-ghost";
            attach.setAttribute("data-library-attach", item.id);
            attach.textContent = assistantPage.getAttribute("data-attach-label");
            actions.appendChild(attach);
            var remove = document.createElement("button");
            remove.type = "button";
            remove.className = "btn btn-sm btn-ghost";
            remove.setAttribute("data-library-delete", item.id);
            remove.textContent = assistantPage.getAttribute("data-delete-label");
            actions.appendChild(remove);
            row.appendChild(info);
            row.appendChild(actions);
            list.prepend(row);
            fileInput.value = "";
          }).catch(function (error) {
            showStreamError(error.message);
          });
        });
      }

      assistantPage.querySelectorAll("[data-confirm-token]").forEach(function (button) {
        button.addEventListener("click", function () {
          submitConfirmation(button.getAttribute("data-confirm-token"), button);
        });
        assistantPage.querySelectorAll("[data-cancel-confirm-token]").forEach(function (button) {
          button.addEventListener("click", function () {
            cancelConfirmation(button.getAttribute("data-cancel-confirm-token"), button);
          });
        });
      });
    }

    assistantPage.addEventListener("click", function (event) {
      var attachButton = event.target.closest("[data-library-attach]");
      if (attachButton && composer) {
        var row = attachButton.closest("[data-library-item]");
        attachPageFile({id: attachButton.getAttribute("data-library-attach"), filename: row.querySelector("strong").textContent});
        assistantPage.querySelector('[data-assistant-tab="chat"]').click();
      }
      var button = event.target.closest("[data-library-delete]");
      if (button) {
        var id = button.getAttribute("data-library-delete");
        fetch("/assistant/library/" + encodeURIComponent(id), {
          method: "DELETE",
          credentials: "same-origin",
          headers: {"X-CSRF-Token": csrf}
        }).then(function (response) {
          if (!response.ok) throw new Error("Delete failed");
          attached = attached.filter(function (file) { return file.id !== id; });
          var chip = assistantPage.querySelector('[data-attachment-id="' + CSS.escape(id) + '"]');
          if (chip) chip.remove();
          var item = assistantPage.querySelector('[data-library-item="' + CSS.escape(id) + '"]');
          if (item) {
            item.remove();
            var list = assistantPage.querySelector(".assistant-library-list");
            if (list && !list.children.length) {
              var empty = document.createElement("p");
              empty.className = "muted";
              empty.textContent = assistantPage.getAttribute("data-empty-library-label");
              list.replaceWith(empty);
            }
          }
        }).catch(function (error) {
          showStreamError(error.message);
        });
      }
    });
  }

  initMainBehaviors(document.querySelector("#main-content"));

  var chatWidget = document.querySelector("[data-chat-widget]");
  if (chatWidget) {
    var launcher = document.querySelector("[data-chat-launcher]");
    var launcherWrap = document.querySelector(".fk-chat-launcher-wrap");
    var messages = chatWidget.querySelector("[data-chat-messages]");
    var composer = chatWidget.querySelector("[data-chat-composer]");
    var messageField = composer.querySelector("[name=message]");
    var popover = chatWidget.querySelector("[data-chat-conversation-list]");
    var updatesPill = chatWidget.querySelector("[data-chat-updates]");
    var errorBox = chatWidget.querySelector("[data-chat-error]");
    var libraryRoot = chatWidget.querySelector("[data-chat-library]");
    var csrf = chatWidget.getAttribute("data-csrf");
    var attached = [];
    var activeMessage = null;
    var activeTool = null;
    var currentConversation = "";
    var activeRequest = null;
    var lastMessage = "";
    var refreshTimer = 0;
    var storageKey = "fk_chat_ui_v1";
    var state = {open: false, w: 400, h: 560, right: 20, bottom: 20, activeConvId: ""};
    function attachWidgetFile(item) {
      if (attached.some(function (file) { return file.id === item.id; })) return;
      attached.push(item);
      var chip = document.createElement("span");
      chip.className = "assistant-attachment-chip";
      chip.setAttribute("data-attachment-id", item.id);
      chip.textContent = item.filename;
      chatWidget.querySelector("[data-chat-attached]").appendChild(chip);
    }
    try {
      var stored = JSON.parse(window.localStorage.getItem(storageKey) || "{}");
      if (stored && typeof stored === "object") {
        state.open = stored.open === true;
        ["w", "h", "right", "bottom"].forEach(function (key) {
          if (Number.isFinite(Number(stored[key]))) state[key] = Number(stored[key]);
        });
        if (typeof stored.activeConvId === "string") state.activeConvId = stored.activeConvId;
      }
    } catch (error) {
      // Storage may be disabled; the widget remains usable for this page view.
    }

    function saveState() {
      try { window.localStorage.setItem(storageKey, JSON.stringify(state)); } catch (error) {}
    }
    function setGeometry() {
      chatWidget.style.setProperty("--chat-w", Math.round(state.w) + "px");
      chatWidget.style.setProperty("--chat-h", Math.round(state.h) + "px");
      chatWidget.style.setProperty("--chat-right", Math.round(state.right) + "px");
      chatWidget.style.setProperty("--chat-bottom", Math.round(state.bottom) + "px");
    }
    function setOpen(open) {
      state.open = open;
      chatWidget.classList.toggle("is-hidden", !open);
      launcherWrap.classList.toggle("is-hidden", open);
      launcher.setAttribute("aria-expanded", open ? "true" : "false");
      if (open) {
        chatWidget.focus();
        if (!messages.children.length) messageField.focus();
        loadConversationList();
      } else {
        launcher.focus();
      }
      saveState();
    }
    function setBusy(busy) {
      launcher.querySelector("[data-chat-busy]").hidden = !busy;
      composer.querySelector('[type="submit"]').hidden = busy;
      chatWidget.querySelector("[data-chat-stop]").hidden = !busy;
    }
    function showError(text) {
      errorBox.hidden = false;
      errorBox.textContent = text || chatWidget.getAttribute("data-error-label");
      var retry = document.createElement("button");
      retry.type = "button";
      retry.className = "btn btn-sm btn-ghost";
      retry.textContent = chatWidget.getAttribute("data-reconnect-label");
      retry.addEventListener("click", function () {
        errorBox.hidden = true;
        errorBox.replaceChildren();
        if (lastMessage) sendMessage(lastMessage);
      });
      errorBox.appendChild(document.createTextNode(" "));
      errorBox.appendChild(retry);
    }
    function labels() {
      return {
        you: chatWidget.getAttribute("data-you-label"),
        name: chatWidget.getAttribute("data-name-label"),
        open: chatWidget.getAttribute("data-open-label")
      };
    }
    function clearTranscript() {
      messages.replaceChildren();
      activeMessage = null;
      activeTool = null;
    }
    function renderHistory(data) {
      clearTranscript();
      var toolResults = {};
      (data.messages || []).forEach(function (message) {
        if (message.role === "tool" && message.tool_call_id) toolResults[message.tool_call_id] = message;
      });
      (data.messages || []).forEach(function (message) {
        if (message.role === "user") {
          appendAttachmentLinks(appendAssistantMessage(messages, "user", message.content, labels()), message.content_parts);
        } else if (message.role === "assistant") {
          if (message.content) appendAssistantMessage(messages, "assistant", message.content, labels());
          (message.tool_calls || []).forEach(function (call) {
            var result = toolResults[call.id] || {};
            appendAssistantTool(messages, {
              name: call.name,
              args_summary: call.args,
              summary: call.status === "awaiting_confirmation" ? chatWidget.getAttribute("data-confirm-label") : (result.tool_summary || ""),
              link: result.tool_link || ""
            }, labels());
          });
        }
      });
      (data.pending_confirmations || []).forEach(addConfirmation);
    }
    function loadConversation(id) {
      currentConversation = id;
      state.activeConvId = id;
      saveState();
      chatWidget.querySelector("[data-chat-full-link]").href = "/assistant?c=" + encodeURIComponent(id);
      fetch("/assistant/api/conversations/" + encodeURIComponent(id), {credentials: "same-origin"})
        .then(function (response) {
          if (!response.ok) throw new Error("Unable to load conversation");
          return response.json();
        }).then(renderHistory).catch(showError);
    }
    function createConversation() {
      return fetch("/assistant/api/conversations", {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
        body: JSON.stringify({title: ""})
      }).then(function (response) {
        if (!response.ok) throw new Error("Unable to create conversation");
        return response.json();
      }).then(function (conversation) {
        currentConversation = conversation.id;
        state.activeConvId = conversation.id;
        chatWidget.querySelector("[data-chat-full-link]").href = "/assistant?c=" + encodeURIComponent(conversation.id);
        clearTranscript();
        saveState();
        return conversation.id;
      });
    }
    function loadConversationList() {
      fetch("/assistant/api/conversations", {credentials: "same-origin"})
        .then(function (response) {
          if (!response.ok) throw new Error("Unable to load conversations");
          return response.json();
        }).then(function (data) {
          popover.replaceChildren();
          var create = document.createElement("button");
          create.type = "button";
          create.className = "btn btn-sm btn-primary";
          create.textContent = chatWidget.getAttribute("data-new-label") || "New conversation";
          create.addEventListener("click", function () {
            createConversation().then(function () {
              popover.classList.add("is-hidden");
              chatWidget.querySelector("[data-chat-conversations]").setAttribute("aria-expanded", "false");
              clearTranscript();
            }).catch(showError);
          });
          popover.appendChild(create);
          (data.conversations || []).forEach(function (conversation) {
            var item = document.createElement("button");
            item.type = "button";
            item.className = "btn btn-sm btn-ghost";
            item.textContent = conversation.title || chatWidget.getAttribute("data-no-conversations-label");
            item.addEventListener("click", function () {
              popover.classList.add("is-hidden");
              chatWidget.querySelector("[data-chat-conversations]").setAttribute("aria-expanded", "false");
              loadConversation(conversation.id);
            });
            popover.appendChild(item);
          });
          if (!currentConversation && state.activeConvId) {
            var found = (data.conversations || []).some(function (item) { return item.id === state.activeConvId; });
            if (found) loadConversation(state.activeConvId);
          }
        }).catch(showError);
    }
    function ensureConversation() {
      return currentConversation ? Promise.resolve(currentConversation) : createConversation();
    }
    function pageContext() {
      var main = document.querySelector("#main-content");
      try { return JSON.parse(main.getAttribute("data-page-context") || "{}"); } catch (error) { return {}; }
    }
    function addConfirmation(payload) {
      var card = document.createElement("article");
      card.className = "assistant-confirmation";
      var title = document.createElement("strong");
      title.textContent = chatWidget.getAttribute("data-confirm-label");
      var summary = document.createElement("p");
      summary.textContent = payload.summary || payload.tool_name || "";
      var confirm = document.createElement("button");
      var cancel = document.createElement("button");
      confirm.type = "button";
      confirm.className = "btn btn-danger";
      confirm.textContent = chatWidget.getAttribute("data-confirm-label");
      confirm.addEventListener("click", function () {
        confirm.disabled = true;
        cancel.disabled = true;
        var controller = new AbortController();
        activeRequest = controller;
        setBusy(true);
        fetch("/assistant/" + encodeURIComponent(currentConversation) + "/confirm", {
          method: "POST", credentials: "same-origin",
          signal: controller.signal,
          headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
          body: JSON.stringify({token: payload.token})
        }).then(function (response) { return consumeSSE(response, function (name, result) {
          if (name === "tool_result") card.remove();
          handleEvent(name, result);
        }); })
          .catch(function (error) {
            if (error.name !== "AbortError") {
              confirm.disabled = false;
              cancel.disabled = false;
              showError(error.message);
            }
          }).then(function () {
            if (activeRequest === controller) {
              activeRequest = null;
              setBusy(false);
            }
          });
      });
      cancel.type = "button";
      cancel.className = "btn btn-ghost";
      cancel.textContent = chatWidget.getAttribute("data-cancel-label");
      cancel.addEventListener("click", function () {
        confirm.disabled = true;
        cancel.disabled = true;
        fetch("/assistant/api/conversations/" + encodeURIComponent(currentConversation) + "/cancel-confirm", {
          method: "POST", credentials: "same-origin",
          headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
          body: JSON.stringify({token: payload.token})
        }).then(function (response) {
          if (!response.ok) return response.text().then(function (text) { throw new Error(text || "Request failed"); });
          return loadConversation(currentConversation);
        }).catch(function (error) {
          confirm.disabled = false;
          cancel.disabled = false;
          showError(error.message);
        });
      });
      card.append(title, summary, confirm, cancel);
      messages.appendChild(card);
      messages.scrollTop = messages.scrollHeight;
    }
    function handleEvent(name, payload) {
      if (name === "message_start") {
        activeMessage = null;
        activeTool = null;
        activeMessage = appendAssistantMessage(messages, "assistant", "", labels());
      }
      else if (name === "text_delta") {
        if (!activeMessage) activeMessage = appendAssistantMessage(messages, "assistant", "", labels());
        activeMessage.body.textContent += payload.delta || "";
        messages.scrollTop = messages.scrollHeight;
      } else if (name === "tool_start") {
        activeMessage = null;
        activeTool = null;
        activeTool = appendAssistantTool(messages, payload, labels());
      } else if (name === "tool_result") {
        if (!activeTool) activeTool = appendAssistantTool(messages, payload, labels());
        var result = document.createElement("p");
        result.textContent = payload.summary || "";
        activeTool.appendChild(result);
        var status = document.createElement("span");
        status.className = "badge " + (payload.is_error ? "badge-danger" : "badge-success");
        status.textContent = payload.is_error ? chatWidget.getAttribute("data-tool-error-label") : chatWidget.getAttribute("data-tool-success-label");
        activeTool.appendChild(status);
        if (payload.link) {
          var link = document.createElement("a");
          link.href = payload.link;
          link.textContent = labels().open;
          activeTool.appendChild(link);
        }
        activeTool.open = true;
        activeTool = null;
      } else if (name === "confirm_required") addConfirmation(payload);
      else if (name === "page_dirty") schedulePageRefresh(payload.resources || []);
      else if (name === "error") showError(payload.message);
      else if (name === "done") {
        if (activeMessage) renderSafeMarkdown(activeMessage.body, activeMessage.body.textContent);
        activeMessage = null;
        activeTool = null;
      }
    }
    function sendMessage(message) {
      if (!message.trim()) return;
      errorBox.hidden = true;
      errorBox.replaceChildren();
      lastMessage = message;
      setBusy(true);
      var controller = new AbortController();
      activeRequest = controller;
      ensureConversation().then(function (id) {
        var attachmentIDs = attached.map(function (item) { return item.id; });
        var sentAttachments = attached;
        attached = [];
        chatWidget.querySelector("[data-chat-attached]").replaceChildren();
        appendAttachmentLinks(appendAssistantMessage(messages, "user", lastMessage, labels()), sentAttachments);
        return fetch("/assistant/" + encodeURIComponent(id) + "/message", {
          method: "POST", credentials: "same-origin", signal: controller.signal,
          headers: {"Content-Type": "application/json", "X-CSRF-Token": csrf},
          body: JSON.stringify({message: lastMessage, attachment_ids: attachmentIDs, page_context: pageContext()})
        }).then(function (response) { return consumeSSE(response, handleEvent); });
      }).catch(function (error) {
        if (error.name !== "AbortError") showError(error.message);
      }).then(function () {
        if (activeRequest === controller) {
          activeRequest = null;
          setBusy(false);
        }
      });
    }
    function renderLibrary() {
      fetch("/assistant/api/attachments", {credentials: "same-origin"})
        .then(function (response) {
          if (!response.ok) throw new Error("Unable to load files");
          return response.json();
        }).then(function (data) {
          libraryRoot.replaceChildren();
          var list = document.createElement("ul");
          list.className = "assistant-library-list";
          (data.attachments || []).forEach(function (file) {
            var row = document.createElement("li");
            row.setAttribute("data-library-item", file.id);
            var info = document.createElement("div");
            var filename = document.createElement("strong");
            filename.textContent = file.filename;
            var meta = document.createElement("span");
            meta.textContent = file.mime + " · " + file.size + " bytes";
            info.append(filename, meta);
            var actions = document.createElement("div");
            actions.className = "btn-group";
            var preview = document.createElement("a");
            preview.className = "btn btn-sm btn-ghost";
            preview.href = "/assistant/api/attachments/" + encodeURIComponent(file.id);
            preview.target = "_blank";
            preview.rel = "noopener";
            preview.textContent = chatWidget.getAttribute("data-preview-label");
            var attach = document.createElement("button");
            attach.type = "button";
            attach.className = "btn btn-sm btn-ghost";
            attach.textContent = chatWidget.getAttribute("data-attach-label");
            attach.addEventListener("click", function () {
              attachWidgetFile(file);
              switchTab("chat");
              messageField.focus();
            });
            var remove = document.createElement("button");
            remove.type = "button";
            remove.className = "btn btn-sm btn-ghost";
            remove.textContent = chatWidget.getAttribute("data-delete-label");
            remove.addEventListener("click", function () {
              fetch("/assistant/api/attachments/" + encodeURIComponent(file.id), {
                method: "DELETE", credentials: "same-origin", headers: {"X-CSRF-Token": csrf}
              }).then(function (response) {
                if (!response.ok) throw new Error("Unable to delete file");
                attached = attached.filter(function (item) { return item.id !== file.id; });
                var chip = chatWidget.querySelector('[data-attachment-id="' + CSS.escape(file.id) + '"]');
                if (chip) chip.remove();
                row.remove();
              }).catch(showError);
            });
            actions.append(preview, attach, remove);
            row.append(info, actions);
            list.appendChild(row);
          });
          if (list.children.length) libraryRoot.appendChild(list);
          else {
            var empty = document.createElement("p");
            empty.className = "muted";
            empty.textContent = chatWidget.getAttribute("data-empty-library-label");
            libraryRoot.appendChild(empty);
          }
        }).catch(showError);
    }
    function switchTab(tabName) {
      chatWidget.querySelectorAll("[data-chat-tab]").forEach(function (tab) {
        var selected = tab.getAttribute("data-chat-tab") === tabName;
        tab.classList.toggle("btn-primary", selected);
        tab.classList.toggle("btn-ghost", !selected);
        tab.setAttribute("aria-pressed", selected ? "true" : "false");
      });
      chatWidget.querySelectorAll("[data-chat-panel]").forEach(function (panel) {
        panel.hidden = panel.getAttribute("data-chat-panel") !== tabName;
      });
      if (tabName === "library") renderLibrary();
    }

    setGeometry();
    launcher.addEventListener("click", function () { setOpen(true); });
    chatWidget.querySelector("[data-chat-minimize]").addEventListener("click", function () { setOpen(false); });
    chatWidget.querySelector("[data-chat-conversations]").addEventListener("click", function (event) {
      var button = event.currentTarget;
      var expanded = button.getAttribute("aria-expanded") !== "true";
      button.setAttribute("aria-expanded", expanded ? "true" : "false");
      popover.classList.toggle("is-hidden", !expanded);
      if (expanded) loadConversationList();
    });
    chatWidget.querySelectorAll("[data-chat-tab]").forEach(function (tab) {
      tab.addEventListener("click", function () { switchTab(tab.getAttribute("data-chat-tab")); });
    });
    composer.addEventListener("submit", function (event) {
      event.preventDefault();
      if (activeRequest) return;
      var text = messageField.value.trim();
      if (!text) return;
      messageField.value = "";
      sendMessage(text);
    });
    messageField.addEventListener("keydown", function (event) {
      if (event.key === "Enter" && !event.shiftKey) {
        event.preventDefault();
        composer.requestSubmit();
      }
    });
    composer.querySelector("[data-chat-file]").addEventListener("change", function (event) {
      var file = event.target.files && event.target.files[0];
      if (!file) return;
      ensureConversation().then(function (id) {
        var form = new FormData();
        form.append("file", file);
        return fetch("/assistant/" + encodeURIComponent(id) + "/attachments", {
          method: "POST", credentials: "same-origin", headers: {"X-CSRF-Token": csrf}, body: form
        });
      }).then(function (response) {
        if (!response.ok) throw new Error("Unable to upload file");
        return response.json();
      }).then(function (item) {
        attachWidgetFile(item);
        event.target.value = "";
      }).catch(showError);
    });
    chatWidget.querySelector("[data-chat-refresh]").addEventListener("click", function () { refreshPage(true); });
    chatWidget.querySelector("[data-chat-stop]").addEventListener("click", function () {
      var request = activeRequest;
      activeRequest = null;
      if (request) request.abort();
      setBusy(false);
    });
    chatWidget.addEventListener("keydown", function (event) {
      if (event.key === "Escape") {
        popover.classList.add("is-hidden");
        setOpen(false);
      } else if (event.key === "Tab" && state.open) {
        var focusable = Array.prototype.slice.call(chatWidget.querySelectorAll('button:not([disabled]),a[href],textarea,input:not([disabled])')).filter(function (el) { return !el.hidden && !el.closest("[hidden]"); });
        if (!focusable.length) return;
        if (event.shiftKey && document.activeElement === focusable[0]) {
          event.preventDefault();
          focusable[focusable.length - 1].focus();
        } else if (!event.shiftKey && document.activeElement === focusable[focusable.length - 1]) {
          event.preventDefault();
          focusable[0].focus();
        }
      }
    });
    var dragHandle = chatWidget.querySelector("[data-chat-drag-handle]");
    dragHandle.addEventListener("pointerdown", function (event) {
      if (window.matchMedia("(max-width: 760px)").matches || event.target.closest("button,a")) return;
      var x = event.clientX, y = event.clientY, right = state.right, bottom = state.bottom;
      dragHandle.setPointerCapture(event.pointerId);
      function move(e) {
        state.right = Math.max(0, Math.min(window.innerWidth - 80, right - (e.clientX - x)));
        state.bottom = Math.max(0, Math.min(window.innerHeight - 80, bottom + (e.clientY - y)));
        setGeometry();
      }
      function end() {
        dragHandle.removeEventListener("pointermove", move);
        dragHandle.removeEventListener("pointerup", end);
        saveState();
      }
      dragHandle.addEventListener("pointermove", move);
      dragHandle.addEventListener("pointerup", end);
    });
    var resizeHandle = chatWidget.querySelector("[data-chat-resize]");
    resizeHandle.addEventListener("pointerdown", function (event) {
      var x = event.clientX, y = event.clientY, width = state.w, height = state.h;
      resizeHandle.setPointerCapture(event.pointerId);
      function move(e) {
        state.w = Math.max(320, Math.min(Math.min(window.innerWidth * .9, 720), width - (e.clientX - x)));
        state.h = Math.max(400, Math.min(window.innerHeight * .85, height - (e.clientY - y)));
        setGeometry();
      }
      function end() {
        resizeHandle.removeEventListener("pointermove", move);
        resizeHandle.removeEventListener("pointerup", end);
        saveState();
      }
      resizeHandle.addEventListener("pointermove", move);
      resizeHandle.addEventListener("pointerup", end);
    });
    if (state.open) {
      chatWidget.classList.remove("is-hidden");
      launcherWrap.classList.add("is-hidden");
      launcher.setAttribute("aria-expanded", "true");
      if (state.activeConvId) loadConversation(state.activeConvId);
    }
  }

  function schedulePageRefresh(resources) {
    var main = document.querySelector("#main-content");
    if (!main) return;
    var resource = main.getAttribute("data-page-resource") || "";
    if (resource !== "dashboard" && resources.indexOf(resource) < 0) return;
    window.clearTimeout(refreshTimer);
    refreshTimer = window.setTimeout(function () { refreshPage(false); }, 500);
  }

  function refreshPage(force) {
    var main = document.querySelector("#main-content");
    var widget = document.querySelector("[data-chat-widget]");
    if (!main || !widget) return;
    var active = document.activeElement;
    var focusedText = active && main.contains(active) && /^(INPUT|TEXTAREA|SELECT)$/.test(active.tagName);
    var hasDirtyForm = Boolean(main.querySelector('form[data-dirty="1"]'));
    var pill = widget.querySelector("[data-chat-updates]");
    if (!force && (focusedText || hasDirtyForm)) {
      pill.classList.remove("is-hidden");
      return;
    }
    fetch(window.location.href, {credentials: "same-origin", headers: {"X-FK-Fragment": "main", "Accept": "text/html"}})
      .then(function (response) {
        if (!response.ok) throw new Error("Page refresh failed");
        return response.text().then(function (html) { return {html: html, headers: response.headers}; });
      }).then(function (result) {
        var headers = result.headers;
        var scrollY = window.scrollY;
        main.innerHTML = result.html;
        var context = headers.get("X-FK-Page-Context");
        if (context) {
          var encoded = context.replace(/-/g, "+").replace(/_/g, "/");
          while (encoded.length % 4) encoded += "=";
          var binary = window.atob(encoded);
          var bytes = new Uint8Array(binary.length);
          for (var i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
          main.setAttribute("data-page-context", new TextDecoder("utf-8").decode(bytes));
        }
        var resource = headers.get("X-FK-Page-Resource");
        if (resource) main.setAttribute("data-page-resource", resource);
        pill.classList.add("is-hidden");
        initMainBehaviors(main);
        window.scrollTo(window.scrollX, scrollY);
      }).catch(function (error) {
        widget.querySelector("[data-chat-error]").textContent = error.message;
        widget.querySelector("[data-chat-error]").hidden = false;
      });
  }
})();
