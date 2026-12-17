(function (root) {
  "use strict";

  var TAGS = new Set(["p", "br", "h1", "h2", "h3", "h4", "h5", "h6", "strong", "em", "del", "code", "pre", "blockquote", "hr", "ul", "ol", "li", "div", "table", "thead", "tbody", "tr", "th", "td", "a"]);
  var CLASSES = new Set(["md-table-wrap", "md-table", "md-align-left", "md-align-center", "md-align-right", "md-code-wrap"]);
  var ATTRS = new Set(["data-code-lang", "href", "target", "rel"]);

  function safeLink(url) {
    var value = String(url || "").trim();
    if (!value || /[\u0000-\u001f\u007f\\]/.test(value) || value.indexOf("//") === 0) return false;
    if (value.charAt(0) === "/") return true;
    try {
      var parsed = new root.URL(value);
      return (parsed.protocol === "http:" || parsed.protocol === "https:") && Boolean(parsed.hostname) &&
        !parsed.username && !parsed.password;
    } catch (error) {
      return false;
    }
  }

  function adoptSafeHTML(target, html) {
    if (!target || !root.DOMParser || !root.document) return;
    var parsed = new root.DOMParser().parseFromString(String(html || ""), "text/html");
    var labels = {};
    var labelRoot = target.closest && target.closest("[data-chat-i18n]");
    try { labels = JSON.parse(labelRoot && labelRoot.getAttribute("data-chat-i18n") || "{}"); } catch (error) {}
    function copyChildren(source, destination) {
      Array.prototype.forEach.call(source.childNodes, function (child) {
        if (child.nodeType === 3) {
          destination.appendChild(root.document.createTextNode(child.nodeValue || ""));
          return;
        }
        if (child.nodeType !== 1) return;
        var tag = child.tagName.toLowerCase();
        if (!TAGS.has(tag)) {
          if (["script", "style", "iframe", "object", "svg", "math"].indexOf(tag) >= 0) return;
          copyChildren(child, destination);
          return;
        }
        var clean = root.document.createElement(tag);
        Array.prototype.forEach.call(child.attributes, function (attribute) {
          var name = attribute.name.toLowerCase();
          var value = attribute.value;
          if (name === "class") {
            var classes = value.split(/\s+/).filter(function (item) { return CLASSES.has(item); });
            if (classes.length) clean.setAttribute("class", classes.join(" "));
          } else if (ATTRS.has(name)) {
            if (name === "href" && !safeLink(value)) return;
            if (name === "target" && value !== "_blank") return;
            if (name === "rel" && value !== "noopener noreferrer") return;
            clean.setAttribute(name, value);
          }
        });
        copyChildren(child, clean);
        destination.appendChild(clean);
      });
    }

    var fragment = root.document.createDocumentFragment();
    copyChildren(parsed.body, fragment);
    target.replaceChildren(fragment);
    Array.prototype.forEach.call(target.querySelectorAll(".md-code-wrap"), function (wrapper) {
      if (wrapper.querySelector("[data-chat-copy-code]")) return;
      var code = wrapper.querySelector("pre code");
      if (!code) return;
      var button = root.document.createElement("button");
      button.type = "button";
      button.setAttribute("data-chat-copy-code", "");
      button.textContent = translate(labels, "assistant.copy", "Copy");
      button.addEventListener("click", function () {
        var clipboard = root.navigator && root.navigator.clipboard;
        if (!clipboard || !clipboard.writeText) return;
        clipboard.writeText(code.textContent).then(function () {
          button.textContent = translate(labels, "assistant.copied", "Copied");
          root.setTimeout(function () { button.textContent = translate(labels, "assistant.copy", "Copy"); }, 1200);
        });
      });
      wrapper.appendChild(button);
    });
  }

  function stream(url, opts, handlers) {
    opts = opts || {};
    handlers = handlers || {};
    var controller = new root.AbortController();
    var externalSignal = opts.signal;
    var setTimer = opts.setTimeout || root.setTimeout.bind(root);
    var clearTimer = opts.clearTimeout || root.clearTimeout.bind(root);
    var timeout = Number.isFinite(opts.watchdogMs) ? opts.watchdogMs : 35000;
    var fetcher = opts.fetch || root.fetch.bind(root);
    var terminal = false;
    var aborted = false;

    if (externalSignal) {
      if (externalSignal.aborted) {
        aborted = true;
        controller.abort();
      } else {
        externalSignal.addEventListener("abort", function () {
          aborted = true;
          controller.abort();
        }, {once: true});
      }
    }

    function waitFor(promise) {
      var timer;
      return Promise.race([
        promise,
        new Promise(function (_, reject) {
          timer = setTimer(function () {
            var error = new Error("The connection stalled.");
            error.code = "stream_stalled";
            controller.abort();
            reject(error);
          }, timeout);
        })
      ]).then(function (value) {
        clearTimer(timer);
        return value;
      }, function (error) {
        clearTimer(timer);
        throw error;
      });
    }

    function emit(name, payload) {
      if (name === "done" || name === "message_done" || name === "turn_error" || name === "turn_aborted") terminal = true;
      if (handlers.onEvent) handlers.onEvent(name, payload);
    }

    function parseFrame(frame) {
      var eventName = "message";
      var data = [];
      var lines = frame.split(/\r\n|\r|\n/);
      lines.forEach(function (line) {
        if (line.charAt(0) === ":") {
          if (handlers.onHeartbeat) handlers.onHeartbeat(line.slice(1).trim());
        } else if (line.indexOf("event:") === 0) {
          eventName = line.slice(6).trim();
        } else if (line.indexOf("data:") === 0) {
          data.push(line.slice(5).replace(/^ /, ""));
        }
      });
      if (!data.length) return;
      var payload;
      try {
        payload = JSON.parse(data.join("\n"));
      } catch (error) {
        if (handlers.onParseError) handlers.onParseError(error, frame);
        return;
      }
      emit(eventName, payload);
    }

    var promise = (async function () {
      try {
        if (aborted) throw new DOMException("Aborted", "AbortError");
        var response = await waitFor(fetcher(url, {
          method: opts.method || "GET",
          credentials: "same-origin",
          headers: opts.headers || {},
          body: opts.body,
          signal: controller.signal
        }));
        if (!response.ok) {
          var body = await response.text();
          var requestError = new Error(body || "Request failed (" + response.status + ")");
          requestError.status = response.status;
          throw requestError;
        }
        if (!response.body || !response.body.getReader) throw new Error("Streaming is unavailable");

        var reader = response.body.getReader();
        var decoder = new root.TextDecoder();
        var pending = "";
        while (true) {
          var part = await waitFor(reader.read());
          pending += decoder.decode(part.value || new Uint8Array(), {stream: !part.done});
          var boundary;
          while ((boundary = pending.search(/\r?\n\r?\n/)) >= 0) {
            var frame = pending.slice(0, boundary);
            var separator = /^\r\n/.test(pending.slice(boundary)) ? 4 : 2;
            parseFrame(frame);
            pending = pending.slice(boundary + separator);
          }
          if (part.done) {
            pending += decoder.decode();
            if (pending.trim()) parseFrame(pending);
            break;
          }
        }
        if (!terminal) {
          emit("turn_error", {code: "stream_interrupted", message: "The response ended unexpectedly.", retryable: true});
        }
      } catch (error) {
        if (error && error.name === "AbortError") {
          if (!terminal) emit("turn_aborted", {});
        } else if (error && error.code === "stream_stalled") {
          if (!terminal) {
            emit("turn_error", {code: "stream_stalled", message: "The connection stalled. Please retry.", retryable: true});
            if (handlers.onError) handlers.onError(error);
          }
        } else {
          if (!terminal) {
            if (handlers.onError) handlers.onError(error);
            emit("turn_error", {code: "stream_interrupted", message: error && error.message || "The response ended unexpectedly.", retryable: !error || error.status !== 409});
          }
        }
      } finally {
        if (handlers.onTerminal) handlers.onTerminal();
      }
    })();

    return {
      promise: promise,
      abort: function () {
        aborted = true;
        controller.abort();
      }
    };
  }

  function translate(i18n, key, fallback) {
    return i18n && i18n[key] || fallback || key;
  }

  function formatCount(template, count) {
    return String(template).replace("%d", String(count));
  }

  function toolGroupSummary(tools, complete, i18n) {
    tools = tools || [];
    var running = tools.filter(function (tool) { return tool.status === "running"; }).length;
    var failed = tools.filter(function (tool) { return tool.is_error || tool.status === "failed"; });
    if (!tools.length && !complete) return translate(i18n, "assistant.working", "Assistant is working…");
    if (!complete && tools.length === 1 && running === 1) return "Running " + (tools[0].name || "tool") + "…";
    var summary;
    if (complete && tools.length === 1) {
      summary = translate(i18n, "assistant.tool_used_one", "Used 1 tool");
    } else {
      summary = formatCount(translate(i18n, "assistant.tool_used_many", "Used %d tools"), tools.length);
    }
    if (running) {
      var suffix = formatCount(translate(i18n, "assistant.tool_running_suffix", "%d running"), running);
      summary += " · " + suffix;
    }
    if (failed.length) {
      var failSuffix = formatCount(translate(i18n, "assistant.tool_failed_suffix", "%d failed"), failed.length);
      summary += " · " + failSuffix;
      var error = failed[0].summary || failed[0].error_message || "";
      if (error) summary += " · " + String(error).replace(/\s+/g, " ").slice(0, 100);
    }
    return summary;
  }

  function localTime(value) {
    if (!value) return "";
    var date = new Date(value);
    if (Number.isNaN(date.getTime())) return "";
    return new Intl.DateTimeFormat(undefined, {hour: "2-digit", minute: "2-digit", hourCycle: "h23"}).format(date);
  }

  function appendTimestamp(parent, value) {
    var time = localTime(value);
    if (!time || !root.document) return;
    var stamp = root.document.createElement("time");
    stamp.className = "chat-timestamp";
    stamp.dateTime = value;
    stamp.textContent = time;
    parent.appendChild(stamp);
  }

  function makeCopyButton(text, i18n) {
    var button = root.document.createElement("button");
    button.type = "button";
    button.className = "chat-copy-message";
    button.type = "button";
    var copyNS = "http://www.w3.org/2000/svg";
    var copyIcon = typeof root.document.createElementNS === "function" ? root.document.createElementNS(copyNS, "svg") : null;
    if (copyIcon) {
      copyIcon.setAttribute("viewBox", "0 0 24 24");
      copyIcon.setAttribute("width", "14");
      copyIcon.setAttribute("height", "14");
      copyIcon.setAttribute("fill", "none");
      copyIcon.setAttribute("stroke", "currentColor");
      copyIcon.setAttribute("stroke-width", "1.8");
      copyIcon.setAttribute("stroke-linecap", "round");
      copyIcon.setAttribute("stroke-linejoin", "round");
      copyIcon.setAttribute("aria-hidden", "true");
      copyIcon.setAttribute("class", "chat-copy-icon");
      var copyRect = root.document.createElementNS(copyNS, "rect");
      copyRect.setAttribute("x", "9"); copyRect.setAttribute("y", "9");
      copyRect.setAttribute("width", "11"); copyRect.setAttribute("height", "11");
      copyRect.setAttribute("rx", "2");
      var copyPath = root.document.createElementNS(copyNS, "path");
      copyPath.setAttribute("d", "M5 15V5a2 2 0 0 1 2-2h10");
      copyIcon.appendChild(copyRect); copyIcon.appendChild(copyPath);
    }
    var copyLabel = root.document.createElement("span");
    copyLabel.textContent = translate(i18n, "assistant.copy", "Copy");
    if (copyIcon) button.appendChild(copyIcon);
    button.appendChild(copyLabel);
    button.addEventListener("click", function () {
      var clipboard = root.navigator && root.navigator.clipboard;
      if (!clipboard || !clipboard.writeText) return;
      clipboard.writeText(text).then(function () {
        copyLabel.textContent = translate(i18n, "assistant.copied", "Copied");
        root.setTimeout(function () { copyLabel.textContent = translate(i18n, "assistant.copy", "Copy"); }, 1200);
      });
    });
    return button;
  }

  function renderUserTurn(turn, options) {
    options = options || {};
    if (!root.document) return null;
    var article = root.document.createElement("article");
    article.className = "chat-turn-user";
    var bubble = root.document.createElement("div");
    bubble.className = "chat-bubble chat-bubble-user";
    bubble.textContent = turn.content || "";
    article.appendChild(bubble);
    (turn.attachments || []).forEach(function (file) {
      var link = root.document.createElement("a");
      link.className = "chat-attachment-chip";
      link.href = "/assistant/api/attachments/" + encodeURIComponent(file.id);
      link.target = "_blank";
      link.rel = "noopener";
      link.textContent = file.filename || "";
      article.appendChild(link);
    });
    appendTimestamp(article, turn.created_at);
    return article;
  }

  function renderToolItem(tool, i18n, actions) {
    var details = root.document.createElement("details");
    details.className = "chat-tool-item";
    var summary = root.document.createElement("summary");
    var status = root.document.createElement("span");
    status.className = "chat-tool-status";
    status.textContent = tool.status === "running" ? "◌" : tool.is_error || tool.status === "failed" ? "✕" :
      tool.status === "awaiting_confirmation" ? "⏸" : tool.status === "cancelled" ? "⊘" : "✓";
    var name = root.document.createElement("span");
    name.className = "chat-tool-name";
    name.textContent = tool.name || "";
    var description = root.document.createElement("span");
    description.className = "chat-tool-summary";
    description.textContent = tool.summary || tool.args_summary || "";
    summary.append(status, name, description);
    if (tool.link && safeLink(tool.link) && tool.link.charAt(0) === "/") {
      var link = root.document.createElement("a");
      link.className = "chat-tool-link";
      link.href = tool.link;
      link.textContent = translate(i18n, "assistant.open_result", "Open result");
      link.addEventListener("click", function (event) { event.stopPropagation(); });
      summary.appendChild(link);
    }
    var detail = root.document.createElement("div");
    detail.className = "chat-tool-detail";
    [["assistant.tool_args_label", "Arguments", tool.args],
      ["assistant.tool_result_label", "Result", tool.is_error || tool.status === "failed" ? null : tool.result]].forEach(function (part) {
      if (part[2] == null) return;
      var section = root.document.createElement("div");
      var label = root.document.createElement("strong");
      label.textContent = translate(i18n, part[0], part[1]);
      var pre = root.document.createElement("pre");
      var code = root.document.createElement("code");
      code.textContent = typeof part[2] === "string" ? part[2] : JSON.stringify(part[2], null, 2);
      pre.appendChild(code);
      section.append(label, pre);
      detail.appendChild(section);
    });
    if (tool.is_error || tool.status === "failed") {
      var error = root.document.createElement("p");
      error.className = "chat-tool-error";
      error.textContent = tool.error_message || tool.summary || "";
      detail.appendChild(error);
    }
    details.append(summary, detail);
    details.addEventListener("toggle", function () {
      if (details.open && actions && actions.onToolOpen) actions.onToolOpen(tool);
    });
    return details;
  }

  function renderToolGroup(tools, complete, i18n, actions) {
    var details = root.document.createElement("details");
    details.className = "chat-tool-group";
    var summary = root.document.createElement("summary");
    summary.className = "chat-tool-group-summary";
    summary.textContent = toolGroupSummary(tools, complete, i18n);
    details.appendChild(summary);
    (tools || []).forEach(function (tool) { details.appendChild(renderToolItem(tool, i18n, actions)); });
    return details;
  }

  function renderConfirmationCard(confirmation, i18n, actions) {
    var card = root.document.createElement("article");
    card.className = "assistant-confirmation chat-confirm-card";
    var title = root.document.createElement("strong");
    title.textContent = confirmation.title || translate(i18n, "assistant.confirmation_pending", "Confirmation required");
    var text = root.document.createElement("p");
    text.textContent = confirmation.summary || confirmation.tool_name || "";
    card.append(title, text);
    [["confirm", translate(i18n, "assistant.confirm", "Confirm")], ["cancel", translate(i18n, "assistant.dismiss", "Cancel")]].forEach(function (entry) {
      var button = root.document.createElement("button");
      button.type = "button";
      button.className = "btn btn-sm " + (entry[0] === "confirm" ? "btn-primary" : "btn-ghost");
      button.textContent = entry[1];
      button.addEventListener("click", function () {
        if (actions && actions[entry[0]]) actions[entry[0]](confirmation, card);
      });
      card.appendChild(button);
    });
    return card;
  }

  function renderTurnError(turn, i18n, onRetry) {
    var error = root.document.createElement("div");
    error.className = "chat-turn-error";
    error.setAttribute("role", "alert");
    error.textContent = turn.error_message || translate(i18n, "assistant.stream_interrupted", "The response ended unexpectedly.");
    if (onRetry) {
      var retry = root.document.createElement("button");
      retry.type = "button";
      retry.className = "btn btn-sm btn-ghost";
      retry.setAttribute("data-chat-retry", "");
      retry.textContent = translate(i18n, "assistant.retry", "Retry");
      retry.addEventListener("click", onRetry);
      error.appendChild(retry);
    }
    return error;
  }

  function renderAssistantTurn(turn, options) {
    options = options || {};
    if (!root.document) return null;
    var article = root.document.createElement("article");
    article.className = "chat-turn-assistant";
    if (turn.tools && turn.tools.length) article.appendChild(renderToolGroup(turn.tools, true, options.i18n, options));
    (turn.confirmations || []).forEach(function (item) {
      article.appendChild(renderConfirmationCard(item, options.i18n, options.confirmationActions));
    });
    if (turn.content || turn.content_html) {
      var bubble = root.document.createElement("div");
      bubble.className = "chat-bubble chat-bubble-assistant";
      var body = root.document.createElement("div");
      body.className = "md-content";
      if (turn.content_html) adoptSafeHTML(body, turn.content_html);
      else body.textContent = turn.content || "";
      bubble.appendChild(body);
      bubble.appendChild(makeCopyButton(turn.content || "", options.i18n));
      appendTimestamp(bubble, turn.created_at);
      article.appendChild(bubble);
    }
    if (turn.status === "aborted") {
      var stopped = root.document.createElement("div");
      stopped.className = "chat-turn-aborted";
      stopped.textContent = translate(options.i18n, "assistant.turn_aborted", "Response stopped.");
      if (!turn.content && !(turn.tools || []).length && options.onRetry) {
        var retry = root.document.createElement("button");
        retry.type = "button";
        retry.className = "btn btn-sm btn-ghost";
        retry.textContent = translate(options.i18n, "assistant.retry", "Retry");
        retry.addEventListener("click", function () { options.onRetry(article); });
        stopped.appendChild(retry);
      }
      article.appendChild(stopped);
    } else if (turn.status === "error") {
      article.appendChild(renderTurnError(turn, options.i18n, options.onRetry && function () { options.onRetry(article); }));
    } else if (turn.notice_code === "max_iterations") {
      var notice = root.document.createElement("p");
      notice.className = "chat-turn-notice";
      notice.textContent = translate(options.i18n, "assistant.turn_max_iterations", "Reached the tool step limit for this turn.");
      article.appendChild(notice);
    }
    return article;
  }

  function renderEmptyState(i18n, onPrompt) {
    if (!root.document) return null;
    var box = root.document.createElement("div");
    box.className = "chat-empty-state";
    box.setAttribute("data-chat-empty", "");
    var title = root.document.createElement("h2");
    title.className = "section-title";
    title.textContent = translate(i18n, "assistant.welcome", "Ask the bookkeeping assistant");
    var subtitle = root.document.createElement("p");
    subtitle.className = "muted";
    subtitle.textContent = translate(i18n, "assistant.empty_subtitle", "");
    box.append(title, subtitle);
    var chips = root.document.createElement("div");
    chips.className = "chat-prompt-chips";
    [1, 2, 3].forEach(function (number) {
      var prompt = translate(i18n, "assistant.prompt_example_" + number, "");
      if (!prompt) return;
      var button = root.document.createElement("button");
      button.type = "button";
      button.className = "btn btn-sm btn-ghost";
      button.textContent = prompt;
      button.addEventListener("click", function () { if (onPrompt) onPrompt(prompt); });
      chips.appendChild(button);
    });
    box.appendChild(chips);
    return box;
  }

  function renderLoadingSkeleton() {
    if (!root.document) return null;
    var skeleton = root.document.createElement("div");
    skeleton.className = "chat-loading-skeleton";
    skeleton.setAttribute("aria-hidden", "true");
    for (var i = 0; i < 3; i++) {
      var bar = root.document.createElement("span");
      bar.className = "chat-skeleton-bar";
      skeleton.appendChild(bar);
    }
    return skeleton;
  }

  function createLiveAssistantTurn(container, options) {
    options = options || {};
    var i18n = options.i18n || {};
    var turn = root.document.createElement("article");
    turn.className = "chat-turn-assistant chat-turn-live";
    var status = root.document.createElement("div");
    status.className = "chat-thinking";
    status.setAttribute("role", "status");
    status.textContent = translate(i18n, "assistant.working", "Assistant is working…");
    turn.appendChild(status);
    container.appendChild(turn);
    var tools = [];
    var confirmations = [];
    var group = null;
    var bubble = null;
    var body = null;
    var finalized = false;

    function ensureGroup() {
      if (!group) {
        group = renderToolGroup(tools, false, i18n, options);
        if (status.parentNode === turn) {
          turn.insertBefore(group, status);
        } else if (bubble && bubble.parentNode === turn) {
          turn.insertBefore(group, bubble);
        } else {
          turn.appendChild(group);
        }
      }
      return group;
    }
    function updateSummary() {
      if (group) group.querySelector("summary").textContent = toolGroupSummary(tools, false, i18n);
    }
    function ensureBubble() {
      if (!bubble) {
        bubble = root.document.createElement("div");
        bubble.className = "chat-bubble chat-bubble-assistant";
        body = root.document.createElement("div");
        body.className = "md-content chat-streaming-text";
        bubble.appendChild(body);
        turn.appendChild(bubble);
      }
      return body;
    }
    return {
      element: turn,
      appendText: function (delta) {
        if (finalized || !String(delta || "").trim() && !body) return;
        var target = ensureBubble();
        target.textContent += delta || "";
        status.remove();
        if (options.scrollManager) options.scrollManager.scrollIfPinned();
      },
      addToolStart: function (tool) {
        if (finalized) return;
        var item = Object.assign({status: "running"}, tool);
        tools.push(item);
        var details = renderToolItem(item, i18n, options);
        ensureGroup().appendChild(details);
        status.remove();
        updateSummary();
      },
      addToolResult: function (result) {
        if (finalized) return;
        var item = null;
        for (var i = tools.length - 1; i >= 0; i--) {
          if (tools[i].call_id === result.call_id) { item = tools[i]; break; }
        }
        if (item) Object.assign(item, result);
        else {
          item = Object.assign({}, result);
          tools.push(item);
        }
        if (item.is_error || item.status === "failed") item.error_message = item.error_message || item.summary || "";
        if (group) {
          group.replaceWith(renderToolGroup(tools, false, i18n, options));
          group = turn.querySelector(".chat-tool-group");
        } else {
          group = ensureGroup();
          status.remove();
        }
      },
      addConfirmation: function (confirmation) {
        confirmations.push(confirmation);
        turn.appendChild(renderConfirmationCard(confirmation, i18n, options.confirmationActions));
      },
      finalize: function (payload, turnStatus, retry) {
        if (finalized) return;
        finalized = true;
        payload = payload || {};
        var projected = payload.turn || {
          content: payload.content != null ? payload.content : body && body.textContent || "",
          content_html: payload.content_html,
          created_at: payload.created_at,
          tools: tools,
          confirmations: confirmations,
          status: turnStatus || "completed",
          error_message: payload.error_message,
          notice_code: payload.notice_code
        };
        if (confirmations.length) projected.confirmations = confirmations;
        var rendered = renderAssistantTurn(projected, {i18n: i18n, onRetry: retry, confirmationActions: options.confirmationActions,
          onToolOpen: options.onToolOpen});
        turn.className = rendered.className;
        turn.replaceChildren.apply(turn, Array.prototype.slice.call(rendered.childNodes));
      },
      fail: function (payload, retry) {
        this.finalize(payload, "error", retry);
      },
      abort: function (payload) {
        this.finalize(payload, "aborted");
      }
    };
  }

  function shouldSendOnEnter(event, composing) {
    if (event.key !== "Enter") return false;
    if (composing || event.isComposing || event.keyCode === 229) return false;
    if (event.ctrlKey || event.metaKey) return true;
    return !event.shiftKey && !event.altKey;
  }

  function ComposerController(form, options) {
    options = options || {};
    this.form = form;
    this.options = options;
    this.input = form && form.querySelector("[data-chat-input], [name=message]");
    this.sendButton = form && form.querySelector("[data-chat-send], [type=submit]");
    this.stopButton = options.root && options.root.querySelector("[data-chat-stop]");
    this.composing = false;
    this.bind();
  }

  ComposerController.shouldSendOnEnter = shouldSendOnEnter;
  ComposerController.prototype.bind = function () {
    var self = this;
    if (!this.form || !this.input) return;
    this.input.addEventListener("compositionstart", function () { self.composing = true; });
    this.input.addEventListener("compositionend", function () { self.composing = false; });
    this.input.addEventListener("keydown", function (event) {
      if (!shouldSendOnEnter(event, self.composing)) return;
      event.preventDefault();
      if (self.form.requestSubmit) self.form.requestSubmit();
      else self.form.dispatchEvent(new root.Event("submit", {bubbles: true, cancelable: true}));
    });
    this.form.addEventListener("submit", function (event) {
      event.preventDefault();
      if (self.options.onSend) self.options.onSend(self.input.value);
    });
    var file = this.form.querySelector("[data-chat-file]");
    if (file) file.addEventListener("change", function () {
      if (file.files && file.files[0] && self.options.onAttach) self.options.onAttach(file.files[0], file);
    });
    if (this.stopButton) this.stopButton.addEventListener("click", function () {
      if (self.options.onStop) self.options.onStop();
    });
  };
  ComposerController.prototype.setBusy = function (busy) {
    if (this.input) this.input.disabled = Boolean(busy);
    if (this.sendButton) this.sendButton.hidden = Boolean(busy);
    if (this.stopButton) this.stopButton.hidden = !busy;
    var attachmentInput = this.form && this.form.querySelector("[data-chat-file]");
    if (attachmentInput) attachmentInput.disabled = Boolean(busy);
  };
  ComposerController.prototype.clear = function () {
    if (this.input) {
      this.input.value = "";
      this.input.dispatchEvent(new root.Event("input", {bubbles: true}));
    }
  };

  function ScrollManager(scroller, jumpButton, threshold) {
    this.scroller = scroller;
    this.jumpButton = jumpButton;
    this.threshold = Number.isFinite(threshold) ? threshold : 48;
    this.isPinnedToBottom = true;
    this.lastScrollTop = scroller ? scroller.scrollTop : 0;
    var self = this;
    if (scroller) {
      scroller.addEventListener("scroll", function () {
        var top = scroller.scrollTop;
        var near = scroller.scrollHeight - top - scroller.clientHeight <= self.threshold;
        if (near) self.isPinnedToBottom = true;
        else if (top < self.lastScrollTop - 2) self.isPinnedToBottom = false;
        self.lastScrollTop = top;
        if (self.jumpButton) self.jumpButton.hidden = self.isPinnedToBottom;
      });
      this.update();
    }
    if (jumpButton) jumpButton.addEventListener("click", function () { self.scrollToBottom(true); });
    if (scroller && typeof root.MutationObserver === "function") {
      this.observer = new root.MutationObserver(function () { self.scrollIfPinned(); });
      this.observer.observe(scroller, {childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ["open", "hidden"]});
    }
  }
  ScrollManager.prototype.update = function () {
    if (!this.scroller) return;
    var near = this.scroller.scrollHeight - this.scroller.scrollTop - this.scroller.clientHeight <= this.threshold;
    if (near) {
      this.isPinnedToBottom = true;
      this.lastScrollTop = this.scroller.scrollTop;
    }
    if (this.jumpButton) this.jumpButton.hidden = this.isPinnedToBottom;
  };
  ScrollManager.prototype.scrollIfPinned = function () {
    if (!this.scroller) return;
    if (this.isPinnedToBottom) {
      this.scroller.scrollTop = this.scroller.scrollHeight;
      this.lastScrollTop = this.scroller.scrollTop;
    }
    if (this.jumpButton) this.jumpButton.hidden = this.isPinnedToBottom;
  };
  ScrollManager.prototype.scrollToBottom = function (smooth) {
    if (!this.scroller) return;
    if (typeof this.scroller.scrollTo === "function") {
      this.scroller.scrollTo({top: this.scroller.scrollHeight, behavior: smooth ? "smooth" : "auto"});
    } else {
      this.scroller.scrollTop = this.scroller.scrollHeight;
    }
    this.isPinnedToBottom = true;
    this.lastScrollTop = this.scroller.scrollTop;
    if (this.jumpButton) this.jumpButton.hidden = true;
  };

  function responseJSON(response) {
    if (!response.ok) return response.text().then(function (message) {
      throw new Error(message || "Request failed (" + response.status + ")");
    });
    return response.json();
  }

  function createPopoverState(onChange) {
    var open = false;
    return {
      isOpen: function () { return open; },
      set: function (value) {
        var next = Boolean(value);
        if (next === open) return open;
        open = next;
        if (onChange) onChange(open);
        return open;
      },
      toggle: function () { return this.set(!open); }
    };
  }

  function clamp(value, minimum, maximum) {
    return Math.max(minimum, Math.min(maximum, value));
  }

  function SessionController(rootEl, hooks) {
    this.root = rootEl;
    this.hooks = hooks || {};
    this.conversationID = rootEl && rootEl.getAttribute("data-conversation-id") || "";
    this.pendingEntityURL = "";
    this.state = "idle";
    this.attached = [];
    this.lastPrompt = "";
    this.lastUserMessageID = 0;
    this.failedMessageID = 0;
    this.activeStream = null;
    this.titleVersion = 0;
    this.i18n = {};
    try { this.i18n = JSON.parse(rootEl && rootEl.getAttribute("data-chat-i18n") || "{}"); } catch (error) {}
    this.transcript = rootEl && (rootEl.querySelector("[data-chat-messages]") || rootEl.querySelector("[data-assistant-transcript]"));
    this.errorBox = rootEl && (rootEl.querySelector("[data-chat-error]") || rootEl.querySelector("[data-assistant-error]"));
    this.popover = rootEl && rootEl.querySelector("[data-chat-conversation-list]");
    var self = this;
    this.popoverState = createPopoverState(function (open) {
      var button = rootEl && rootEl.querySelector("[data-chat-conversations]");
      if (button) button.setAttribute("aria-expanded", open ? "true" : "false");
      if (self.popover) self.popover.hidden = !open;
    });
    var scrollRoot = this.transcript;
    this.scrollManager = new ScrollManager(scrollRoot, rootEl && rootEl.querySelector("[data-chat-jump-latest]"));
    this.turnRenderer = {
      renderUserTurn: renderUserTurn,
      renderAssistantTurn: renderAssistantTurn,
      createLiveAssistantTurn: createLiveAssistantTurn
    };
    var form = rootEl && (rootEl.querySelector("[data-chat-composer]") || rootEl.querySelector("[data-assistant-composer]"));
    this.composer = new ComposerController(form, {
      root: rootEl,
      onSend: function (message) { self.send(message); },
      onStop: function () { self.stop(); },
      onAttach: function (file, input) { self.uploadAttachment(file, input); }
    });
    this.bindControls();
    var initialTurns = this.transcript && this.transcript.getAttribute && this.transcript.getAttribute("data-chat-turns");
    if (initialTurns) {
      try { this.renderTranscript(JSON.parse(initialTurns)); }
      catch (error) { this.showToast(error.message); }
      this.transcript.removeAttribute("data-chat-turns");
    }
  }

  SessionController.prototype.csrf = function () {
    return this.root && this.root.getAttribute("data-csrf") || "";
  };
  SessionController.prototype.jsonHeaders = function () {
    return {"Content-Type": "application/json", "X-CSRF-Token": this.csrf()};
  };
  SessionController.prototype.busy = function (busy, state) {
    this.state = busy ? state || "streaming" : "idle";
    if (this.composer) this.composer.setBusy(busy);
    if (this.hooks.onBusyChange) this.hooks.onBusyChange(busy);
    var launcher = root.document && root.document.querySelector("[data-chat-launcher] [data-chat-busy]");
    if (launcher) launcher.hidden = !busy;
  };
  SessionController.prototype.clearTranscript = function () {
    if (this.transcript) this.transcript.replaceChildren();
    if (this.transcript) this.transcript.appendChild(renderEmptyState(this.i18n, this.send.bind(this)));
  };
  SessionController.prototype.startDraft = function () {
    this.conversationID = "";
    this.lastPrompt = "";
    this.lastUserMessageID = 0;
    this.failedMessageID = 0;
    this.lastAttachmentIDs = [];
    this.attached = [];
    this.hideToast();
    if (this.root) this.root.setAttribute("data-conversation-id", "");
    this.clearTranscript();
    this.persistWidgetState();
    var chips = this.root && this.root.querySelector("[data-chat-attached], [data-assistant-attached]");
    if (chips) chips.replaceChildren();
    this.pendingEntityURL = "";
    this.updateConversationTitle("");
    if (this.hooks.onPageDirty) this.hooks.onPageDirty(false);
    if (this.hooks.onDraftStarted) this.hooks.onDraftStarted();
    var input = this.composer && this.composer.input;
    if (input) {
      input.value = "";
      input.focus();
    }
  };
  SessionController.prototype.showToast = function (message, onRetry) {
    if (!this.errorBox) return;
    this.errorBox.hidden = false;
    this.errorBox.replaceChildren();
    this.errorBox.appendChild(root.document.createTextNode(message || translate(this.i18n, "assistant.stream_interrupted", "The response ended unexpectedly.")));
    if (onRetry) {
      var button = root.document.createElement("button");
      button.type = "button";
      button.className = "btn btn-sm btn-ghost";
      button.textContent = translate(this.i18n, "assistant.retry", "Retry");
      button.addEventListener("click", onRetry);
      this.errorBox.appendChild(button);
    }
    var close = root.document.createElement("button");
    close.type = "button";
    close.className = "chat-toast-close";
    close.setAttribute("aria-label", translate(this.i18n, "assistant.dismiss", "Dismiss"));
    close.textContent = "×";
    close.addEventListener("click", this.hideToast.bind(this));
    this.errorBox.appendChild(close);
  };
  SessionController.prototype.hideToast = function () {
    if (!this.errorBox) return;
    this.errorBox.hidden = true;
    this.errorBox.replaceChildren();
  };
  SessionController.prototype.updateConversationTitle = function (title) {
    if (!this.root) return;
    var titleNode = this.root.querySelector("[data-chat-title]");
    if (titleNode) titleNode.textContent = title;
    var fullLink = this.root.querySelector("[data-chat-full-link]");
    if (fullLink) fullLink.href = this.conversationID ? "/assistant/" + encodeURIComponent(this.conversationID) : "/assistant";
    var rename = this.root.querySelector("[data-chat-rename-input]");
    if (rename && root.document.activeElement !== rename) rename.value = title;
    if (this.conversationID && root.document) {
      Array.prototype.forEach.call(root.document.querySelectorAll("a[data-conversation-id], button[data-conversation-id]"), function (node) {
        if (node.getAttribute("data-conversation-id") === this.conversationID) {
          var label = node.querySelector("[data-conv-title]") || node.querySelector("strong");
          if (label) label.textContent = title;
        }
      }, this);
      if (this.popover) {
        var item = this.popover.querySelector('[data-conversation-id="' + CSS.escape(this.conversationID) + '"]');
        if (item) item.textContent = title;
      }
    }
    if (this.hooks.onTitleUpdated) this.hooks.onTitleUpdated(this.conversationID, title);
  };
  SessionController.prototype.onEvent = function (name, payload) {
    var self = this;
    if (name === "conversation_created") {
      this.conversationID = payload.conversation_id || "";
      if (this.root) this.root.setAttribute("data-conversation-id", this.conversationID);
      this.persistWidgetState();
      this.updateConversationTitle(payload.title || "");
      this.upsertConversation(payload);
      if (this.hooks.onConversationCreated) this.hooks.onConversationCreated(payload);
    } else if (name === "turn_start") {
      this.state = "streaming";
      if (payload.user_message_id) this.lastUserMessageID = payload.user_message_id;
      if (this.optimisticUser && this.transcript) {
        this.transcript.querySelectorAll("[data-chat-retry]").forEach(function (item) { item.remove(); });
        if (payload.created_at) appendTimestamp(this.optimisticUser, payload.created_at);
      }
      this.optimisticUser = null;
      if (this.retryPending && this.failedTurnElement) this.failedTurnElement.remove();
      this.retryPending = false;
      this.failedTurnElement = null;
      if (this.transcript && !this.liveTurn) {
        this.liveTurn = createLiveAssistantTurn(this.transcript, {i18n: this.i18n, scrollManager: this.scrollManager,
          onRetry: this.retry.bind(this),
          confirmationActions: {confirm: this.confirm.bind(this), cancel: this.cancelConfirm.bind(this)}});
      }
    } else if (name === "tool_start" && this.liveTurn) {
      this.liveTurn.addToolStart(payload);
    } else if (name === "tool_result" && this.liveTurn) {
      this.liveTurn.addToolResult(payload);
    } else if (name === "text_delta" && this.liveTurn) {
      this.liveTurn.appendText(payload.delta || "");
    } else if (name === "confirm_required" && this.liveTurn) {
      this.liveTurn.addConfirmation(payload);
    } else if (name === "message_done") {
      if (this.liveTurn) this.liveTurn.finalize(payload);
      this.liveTurn = null;
      this.busy(false);
      this.refreshDelayedTitle();
    } else if (name === "turn_error") {
      if (payload.message_id) this.failedMessageID = payload.message_id;
      var retryAction = payload.retryable === false ? null : function () { self.retry(); };
      if (this.liveTurn) {
        this.failedTurnElement = this.liveTurn.element;
        this.liveTurn.fail({
          content: payload.content || "",
          content_html: payload.partial_content_html || "",
          error_message: payload.message || "",
          error_code: payload.code || "",
          created_at: payload.created_at,
          turn: payload.turn
        }, retryAction);
      } else this.showToast(payload.message, retryAction);
      this.liveTurn = null;
      this.busy(false);
    } else if (name === "turn_aborted") {
      if (this.liveTurn) this.liveTurn.abort({
        content: payload.content || "",
        content_html: payload.partial_content_html || "",
        created_at: payload.created_at,
        turn: payload.turn
      });
      this.liveTurn = null;
      this.busy(false);
    } else if (name === "title_updated") {
      this.conversationID = payload.conversation_id || this.conversationID;
      if (this.root) this.root.setAttribute("data-conversation-id", this.conversationID);
      this.persistWidgetState();
      this.updateConversationTitle(payload.title || "");
      this.upsertConversation(payload);
    } else if (name === "page_dirty" && this.hooks.onPageDirty) {
      var entityURL = payload && typeof payload.entity_url === "string" && payload.entity_url.charAt(0) === "/" ? payload.entity_url : "";
      if (entityURL) this.pendingEntityURL = entityURL;
      this.hooks.onPageDirty(true, payload);
    } else if (name === "done") {
      this.busy(false);
    }
  };
  SessionController.prototype.persistWidgetState = function () {
    try {
      var current = JSON.parse(root.localStorage.getItem("fk_chat_ui_v2") || "{}");
      current.activeConvId = this.conversationID;
      root.localStorage.setItem("fk_chat_ui_v2", JSON.stringify(current));
    } catch (error) {}
  };
  SessionController.prototype.refreshDelayedTitle = function () {
    var self = this;
    var id = this.conversationID;
    var version = this.titleVersion;
    if (!id) return;
    root.setTimeout(function () {
      if (self.conversationID !== id || self.titleVersion !== version) return;
      root.fetch("/assistant/api/conversations/" + encodeURIComponent(id), {credentials: "same-origin"})
        .then(responseJSON).then(function (data) {
          if (self.conversationID !== id || self.titleVersion !== version || !data.conversation) return;
          self.updateConversationTitle(data.conversation.title || "");
          self.upsertConversation(data.conversation);
        }).catch(function (error) { self.showToast(error.message); });
    }, 6500);
  };
  SessionController.prototype.send = function (message, options) {
    options = options || {};
    var text = String(message == null ? this.composer && this.composer.input && this.composer.input.value || "" : message).trim();
    if (!text || this.state !== "idle") return Promise.resolve();
    this.hideToast();
    this.lastPrompt = text;
    var optimisticUser;
    var sendingAttachments = this.attached.slice();
    if (!options.retry && this.transcript) {
      this.transcript.querySelectorAll("[data-chat-empty]").forEach(function (item) { item.remove(); });
      optimisticUser = renderUserTurn({content: text, attachments: this.attached.map(function (item) {
        return {id: item.id, filename: item.filename};
      })}, {i18n: this.i18n});
      this.transcript.appendChild(optimisticUser);
      this.optimisticUser = optimisticUser;
      this.scrollManager.scrollIfPinned();
    }
    if (!options.retry) {
      this.lastUserMessageID = 0;
      this.failedMessageID = 0;
    }
    var attachmentIDs;
    if (options.retry) {
      attachmentIDs = this.lastAttachmentIDs || [];
    } else {
      attachmentIDs = this.attached.map(function (item) { return item.id; });
      this.lastAttachmentIDs = attachmentIDs.slice();
      this.attached = [];
      var attachedRoot = this.root && this.root.querySelector("[data-chat-attached], [data-assistant-attached]");
      if (attachedRoot) attachedRoot.replaceChildren();
    }
    if (this.composer) this.composer.clear();
    this.busy(true, "sending");
    var pageContext = {};
    var main = root.document && root.document.querySelector("#main-content");
    try { pageContext = JSON.parse(main && main.getAttribute("data-page-context") || "{}"); } catch (error) {}
    pageContext.route = pageContext.route || root.location && root.location.pathname || "";
    pageContext.title = pageContext.title || root.document && root.document.title || "";
    var payload = {conversation_id: this.conversationID, message: text, attachment_ids: attachmentIDs, page_context: pageContext};
    if (options.retry && this.lastUserMessageID && this.failedMessageID) {
      payload.retry_user_message_id = this.lastUserMessageID;
      payload.retry_assistant_message_id = this.failedMessageID;
      this.retryPending = true;
    }
    var self = this;
    var requestHandle;
    requestHandle = stream("/assistant/api/messages", {
      method: "POST",
      headers: this.jsonHeaders(),
      body: JSON.stringify(payload)
    }, {
      onEvent: function (name, data) { self.onEvent(name, data); },
      onError: function (error) {
        if (error.status === 409 && !options.retry) {
          if (optimisticUser) optimisticUser.remove();
          if (self.composer && self.composer.input) self.composer.input.value = text;
          sendingAttachments.forEach(function (item) { self.addAttachment(item); });
          self.showToast(error.message);
        } else self.showToast(error.message, function () { self.retry(); });
      },
      onTerminal: function () {
        if (self.activeStream === requestHandle) {
          self.optimisticUser = null;
          self.retryPending = false;
          self.activeStream = null;
          self.busy(false);
        }
      }
    });
    this.activeStream = requestHandle;
    return this.activeStream.promise;
  };
  SessionController.prototype.retry = function () {
    if (this.lastPrompt && this.lastUserMessageID && this.failedMessageID) return this.send(this.lastPrompt, {retry: true});
    if (this.lastPrompt && this.lastUserMessageID && this.conversationID) {
      var self = this;
      var conversationID = this.conversationID;
      var userID = this.lastUserMessageID;
      return root.fetch("/assistant/api/conversations/" + encodeURIComponent(conversationID), {credentials: "same-origin"})
        .then(responseJSON).then(function (data) {
          if (self.conversationID !== conversationID || self.lastUserMessageID !== userID) return;
          var turns = data.turns || [];
          var user = turns[turns.length - 2];
          var assistant = turns[turns.length - 1];
          if (!user || user.role !== "user" || user.message_id !== userID ||
              !assistant || assistant.role !== "assistant" || assistant.status !== "error" || !assistant.message_id) {
            throw new Error(translate(self.i18n, "assistant.stream_interrupted", "The response ended unexpectedly."));
          }
          self.failedMessageID = assistant.message_id;
          return self.send(self.lastPrompt, {retry: true});
        }).catch(function (error) { self.showToast(error.message); });
    }
    if (this.lastPrompt) this.showToast(translate(this.i18n, "assistant.stream_interrupted", "The response ended unexpectedly."));
    return Promise.resolve();
  };
  SessionController.prototype.stop = function () {
    if (this.activeStream) this.activeStream.abort();
  };
  SessionController.prototype.confirm = function (confirmation, card) {
    var self = this;
    if (!this.conversationID) return Promise.reject(new Error("No active conversation"));
    this.busy(true);
    var completed = false;
    var handle = stream("/assistant/api/conversations/" + encodeURIComponent(this.conversationID) + "/confirm", {
      method: "POST",
      headers: this.jsonHeaders(),
      body: JSON.stringify({token: confirmation.token})
    }, {
      onEvent: function (name, payload) {
        if (name === "turn_start") self.state = "streaming";
        if (name === "tool_result" && card) card.remove();
        if (name === "message_done") completed = true;
        self.onEvent(name, payload);
      },
      onError: function (error) { self.showToast(error.message); },
      onTerminal: function () {
        if (self.activeStream === handle) {
          self.activeStream = null;
          self.busy(false);
          if (completed) self.loadConversation(self.conversationID);
        }
      }
    });
    this.activeStream = handle;
    return handle.promise;
  };
  SessionController.prototype.cancelConfirm = function (confirmation, card) {
    var self = this;
    return root.fetch("/assistant/api/conversations/" + encodeURIComponent(this.conversationID) + "/cancel-confirm", {
      method: "POST", credentials: "same-origin", headers: this.jsonHeaders(),
      body: JSON.stringify({token: confirmation.token})
    }).then(responseJSON).then(function (result) {
      if (card) card.remove();
      if (result.turn && self.transcript) {
        var existing = self.transcript.querySelector(".chat-turn-assistant:last-of-type");
        if (existing) existing.replaceWith(renderAssistantTurn(result.turn, {i18n: self.i18n}));
      }
      return result;
    }).catch(function (error) { self.showToast(error.message); throw error; });
  };
  SessionController.prototype.renderTranscript = function (turns) {
    var self = this;
    self.lastPrompt = "";
    self.lastUserMessageID = 0;
    self.failedMessageID = 0;
    self.failedTurnElement = null;
    self.lastAttachmentIDs = [];
    if (self.transcript) self.transcript.replaceChildren();
    (turns || []).forEach(function (turn, index) {
      if (!self.transcript) return;
      if (turn.role === "user") {
        self.lastPrompt = turn.content || "";
        self.lastUserMessageID = turn.message_id || 0;
        self.lastAttachmentIDs = (turn.attachments || []).map(function (file) { return file.id; });
      }
      var retryPrompt = self.lastPrompt;
      var retryUserID = self.lastUserMessageID;
      var retryAttachmentIDs = (self.lastAttachmentIDs || []).slice();
      var rendered = turn.role === "user" ? renderUserTurn(turn, {i18n: self.i18n}) :
        renderAssistantTurn(turn, {i18n: self.i18n, onRetry: index === turns.length - 1 &&
          turn.status === "error" && turn.error_code !== "disabled" && retryUserID && turn.message_id ? function (article) {
          self.lastPrompt = retryPrompt;
          self.lastUserMessageID = retryUserID;
          self.failedMessageID = turn.message_id || 0;
          self.lastAttachmentIDs = retryAttachmentIDs;
          self.failedTurnElement = article;
          self.retry();
        } : null,
          confirmationActions: {confirm: self.confirm.bind(self), cancel: self.cancelConfirm.bind(self)}});
      if (rendered) self.transcript.appendChild(rendered);
    });
    if (self.transcript && !self.transcript.firstElementChild) self.clearTranscript();
  };
  SessionController.prototype.loadConversation = function (id) {
    var self = this;
    if (!id) return Promise.resolve();
    return root.fetch("/assistant/api/conversations/" + encodeURIComponent(id), {credentials: "same-origin"})
      .then(responseJSON).then(function (data) {
        self.conversationID = id;
        if (self.root) self.root.setAttribute("data-conversation-id", id);
        self.hideToast();
        if (data.conversation) self.updateConversationTitle(data.conversation.title || "");
        self.renderTranscript(data.turns || []);
        if (self.scrollManager) {
          self.scrollManager.scrollToBottom(false);
          if (typeof root.requestAnimationFrame === "function") {
            root.requestAnimationFrame(function () { self.scrollManager.scrollToBottom(false); });
          }
        }
        self.persistWidgetState();
        if (self.hooks.onConversationLoaded) self.hooks.onConversationLoaded(data);
        return data;
      }).catch(function (error) { self.showToast(error.message); throw error; });
  };
  SessionController.prototype.startTab = function (name) {
    if (!this.root) return;
    if (this.widgetState) this.widgetState.activeTab = name;
    this.root.querySelectorAll("[data-chat-tab]").forEach(function (tab) {
      var active = tab.getAttribute("data-chat-tab") === name;
      tab.setAttribute("aria-selected", active ? "true" : "false");
      tab.classList.toggle("is-active", active);
    });
    this.root.querySelectorAll("[data-chat-panel]").forEach(function (panel) {
      panel.hidden = panel.getAttribute("data-chat-panel") !== name;
    });
    try {
      var current = JSON.parse(root.localStorage.getItem("fk_chat_ui_v2") || "{}");
      current.activeTab = name;
      root.localStorage.setItem("fk_chat_ui_v2", JSON.stringify(current));
    } catch (error) {}
    if (name === "library") this.loadLibrary();
  };
  SessionController.prototype.loadLibrary = function () {
    var self = this;
    var library = this.root && this.root.querySelector("[data-chat-library]");
    if (!library) return Promise.resolve();
    return root.fetch("/assistant/api/attachments", {credentials: "same-origin"}).then(responseJSON).then(function (data) {
      library.replaceChildren();
      (data.attachments || []).forEach(function (file) { library.appendChild(self.makeLibraryRow(file)); });
      if (!data.attachments || !data.attachments.length) {
        var empty = root.document.createElement("p");
        empty.className = "muted";
        empty.textContent = translate(self.i18n, "assistant.library_empty", "No files");
        library.appendChild(empty);
      }
    }).catch(function (error) { self.showToast(error.message); });
  };
  SessionController.prototype.makeLibraryRow = function (file) {
    var self = this;
    var row = root.document.createElement("div");
    row.setAttribute("data-library-item", file.id);
    var label = root.document.createElement("strong");
    label.textContent = file.filename;
    var preview = root.document.createElement("a");
    preview.href = "/assistant/api/attachments/" + encodeURIComponent(file.id);
    preview.textContent = translate(this.i18n, "assistant.preview_download", "Preview");
    preview.target = "_blank";
    preview.rel = "noopener";
    var attach = root.document.createElement("button");
    attach.type = "button";
    attach.textContent = translate(this.i18n, "assistant.attach", "Attach");
    attach.addEventListener("click", function () { self.addAttachment(file); self.startTab("chat"); });
    var remove = root.document.createElement("button");
    remove.type = "button";
    remove.textContent = translate(this.i18n, "assistant.delete", "Delete");
    remove.addEventListener("click", function () { self.deleteAttachment(file.id, row); });
    row.append(label, preview, attach, remove);
    return row;
  };
  SessionController.prototype.addAttachment = function (file) {
    if (this.attached.some(function (item) { return item.id === file.id; })) return;
    this.attached.push(file);
    var target = this.root && this.root.querySelector("[data-chat-attached], [data-assistant-attached]");
    if (!target) return;
    var chip = root.document.createElement("span");
    chip.className = "chat-attachment-chip";
    chip.textContent = file.filename;
    var remove = root.document.createElement("button");
    remove.type = "button";
    remove.setAttribute("aria-label", translate(this.i18n, "assistant.remove_attachment", "Remove attachment"));
    remove.textContent = "×";
    var self = this;
    remove.addEventListener("click", function () {
      self.attached = self.attached.filter(function (item) { return item.id !== file.id; });
      chip.remove();
    });
    chip.appendChild(remove);
    target.appendChild(chip);
  };
  SessionController.prototype.uploadAttachment = function (file, input) {
    var self = this;
    var body = new FormData();
    body.append("file", file);
    body.append("conversation_id", this.conversationID);
    return root.fetch("/assistant/api/attachments", {
      method: "POST", credentials: "same-origin", headers: {"X-CSRF-Token": this.csrf()}, body: body
    }).then(responseJSON).then(function (item) {
      self.addAttachment(item);
      if (input) input.value = "";
      return item;
    }).catch(function (error) { self.showToast(error.message); throw error; });
  };
  SessionController.prototype.deleteAttachment = function (id, row) {
    var self = this;
    return root.fetch("/assistant/api/attachments/" + encodeURIComponent(id), {
      method: "DELETE", credentials: "same-origin", headers: {"X-CSRF-Token": this.csrf()}
    }).then(function (response) {
      if (!response.ok) return response.text().then(function (message) { throw new Error(message || "Delete failed"); });
      self.attached = self.attached.filter(function (item) { return item.id !== id; });
      if (row) row.remove();
    }).catch(function (error) { self.showToast(error.message); });
  };
  SessionController.prototype.loadConversationList = function () {
    var self = this;
    if (!this.popover) return Promise.resolve();
    return root.fetch("/assistant/api/conversations", {credentials: "same-origin"}).then(responseJSON).then(function (data) {
      self.popover.replaceChildren();
      var conversations = data.conversations || [];
      conversations.forEach(function (conversation) {
        var button = root.document.createElement("button");
        button.type = "button";
        button.setAttribute("role", "menuitem");
        button.setAttribute("data-conversation-id", conversation.id);
        button.textContent = conversation.title;
        self.popover.appendChild(button);
      });
      if (!conversations.length) {
        var empty = root.document.createElement("p");
        empty.className = "chat-empty-state";
        empty.setAttribute("data-no-conversations", "");
        empty.setAttribute("role", "none");
        empty.textContent = translate(self.i18n, "assistant.no_conversations", "No conversations yet.");
        self.popover.appendChild(empty);
      }
      return data;
    }).catch(function (error) { self.showToast(error.message); });
  };
  SessionController.prototype.closePopover = function () {
    this.popoverState.set(false);
  };
  SessionController.prototype.upsertConversation = function (conversation) {
    if (!this.root || !conversation.conversation_id && !conversation.id || !root.document) return;
    var id = conversation.conversation_id || conversation.id;
    var title = conversation.title || "";
    var list = this.root.querySelector("[data-assistant-sidebar-list], .assistant-conversations") || this.popover;
    var node = list && list.querySelector('[data-conversation-id="' + CSS.escape(id) + '"]');
    if (node) {
      var heading = node.querySelector("[data-conv-title]") || node.querySelector("strong");
      if (heading) heading.textContent = title;
    }
    if (!list) return;
    if (!node) {
      var empty = list.querySelector("[data-no-conversations]");
      if (empty) empty.remove();
      node = root.document.createElement("a");
      node.className = "assistant-conversation";
      node.setAttribute("data-conversation-id", id);
      if (list === this.popover) node.setAttribute("role", "menuitem");
      node.href = "/assistant/" + encodeURIComponent(id);
      var label = root.document.createElement("strong");
      label.setAttribute("data-conv-title", "");
      label.textContent = title;
      node.appendChild(label);
      list.prepend(node);
    }
    node.classList.add("is-active");
    Array.prototype.forEach.call(list.querySelectorAll("[data-conversation-id]"), function (item) {
      if (item !== node) item.classList.remove("is-active");
    });
  };
  SessionController.prototype.renameConversation = function (title) {
    var self = this;
    if (!this.conversationID) return Promise.resolve();
    this.titleVersion++;
    return root.fetch("/assistant/api/conversations/" + encodeURIComponent(this.conversationID), {
      method: "PATCH", credentials: "same-origin", headers: this.jsonHeaders(), body: JSON.stringify({title: title})
    }).then(responseJSON).then(function (data) {
      self.updateConversationTitle(data.title);
      return data;
    }).catch(function (error) { self.showToast(error.message); throw error; });
  };
  SessionController.prototype.deleteConversation = function () {
    var self = this;
    if (!this.conversationID) return Promise.resolve();
    var id = this.conversationID;
    return root.fetch("/assistant/api/conversations/" + encodeURIComponent(id), {
      method: "DELETE", credentials: "same-origin", headers: {"X-CSRF-Token": this.csrf()}
    }).then(function (response) {
      if (!response.ok) return response.text().then(function (message) { throw new Error(message || "Delete failed"); });
      root.document.querySelectorAll('a[data-conversation-id="' + CSS.escape(id) + '"]').forEach(function (item) { item.remove(); });
      self.startDraft();
    }).catch(function (error) { self.showToast(error.message); throw error; });
  };
  SessionController.prototype.bindControls = function () {
    if (!this.root) return;
    var self = this;
    this.root.querySelectorAll("[data-chat-tab]").forEach(function (tab) {
      tab.addEventListener("click", function () { self.startTab(tab.getAttribute("data-chat-tab")); });
    });
    var conversations = this.root.querySelector("[data-chat-conversations]");
    if (conversations) conversations.addEventListener("click", function () {
      var expanded = self.popoverState.toggle();
      if (expanded) self.loadConversationList();
    });
    var newButton = this.root.querySelector("[data-chat-new]");
    if (newButton) newButton.addEventListener("click", function (event) {
      if (newButton.tagName === "A") event.preventDefault();
      self.closePopover();
      self.startTab("chat");
      self.startDraft();
    });
    this.root.addEventListener("click", function (event) {
      var link = event.target.closest("[data-conversation-id]");
      if (link && (link.tagName === "A" || link.getAttribute("role") === "menuitem")) {
        if (link.tagName === "A") event.preventDefault();
        self.closePopover();
        self.loadConversation(link.getAttribute("data-conversation-id"));
      }
      var attach = event.target.closest("[data-library-attach]");
      if (attach) {
        var row = attach.closest("[data-library-item]");
        if (row) {
          self.addAttachment({id: attach.getAttribute("data-library-attach"), filename: row.querySelector("strong").textContent});
          self.startTab("chat");
        }
      }
      var remove = event.target.closest("[data-library-delete]");
      if (remove) self.deleteAttachment(remove.getAttribute("data-library-delete"), remove.closest("[data-library-item]"));
      var prompt = event.target.closest("[data-prompt-chip]");
      if (prompt) self.send(prompt.textContent.trim());
    });
    var renameForm = this.root.querySelector("[data-chat-rename-form], .assistant-rename");
    if (renameForm) {
      var renameInput = renameForm.querySelector("[data-chat-rename-input], [name=title]");
      var titleNode = this.root.querySelector("[data-chat-title]");
      var renameStart = this.root.querySelector("[data-chat-rename-start]");
      var renameCancel = renameForm.querySelector("[data-chat-rename-cancel]");
      var openRename = function () {
        if (!self.conversationID) return;
        renameForm.hidden = false;
        if (titleNode) titleNode.hidden = true;
        if (renameStart) renameStart.hidden = true;
        if (renameInput) { renameInput.focus(); if (renameInput.select) renameInput.select(); }
      };
      var closeRename = function () {
        renameForm.hidden = true;
        if (titleNode) titleNode.hidden = false;
        if (renameStart) renameStart.hidden = false;
      };
      if (renameStart) renameStart.addEventListener("click", openRename);
      if (renameCancel) renameCancel.addEventListener("click", closeRename);
      if (renameInput) renameInput.addEventListener("keydown", function (event) {
        if (event.key === "Escape") { event.preventDefault(); closeRename(); }
      });
      renameForm.addEventListener("submit", function (event) {
        event.preventDefault();
        var title = renameInput ? renameInput.value.trim() : "";
        if (!title) { closeRename(); return; }
        self.renameConversation(title);
        closeRename();
      });
    }
    var deleteForm = this.root.querySelector("[data-chat-delete-form]");
    if (deleteForm) deleteForm.addEventListener("submit", function (event) {
      event.preventDefault();
      self.deleteConversation();
    });
    var refresh = this.root.querySelector("[data-chat-refresh]");
    if (refresh) refresh.addEventListener("click", function () { if (self.hooks.onPageDirty) self.hooks.onPageDirty(false, {refresh: true}); });
  };

  function clampWidgetGeometry(geometry, viewport) {
    viewport = viewport || {width: root.innerWidth || 0, height: root.innerHeight || 0};
    var maxWidth = Math.max(1, Math.min(720, viewport.width - 16));
    var maxHeight = Math.max(1, Math.min(viewport.height * 0.85, viewport.height - 16));
    var width = Math.min(320, maxWidth);
    var height = Math.min(400, maxHeight);
    var w = clamp(Number.isFinite(geometry.w) ? geometry.w : 400, width, maxWidth);
    var h = clamp(Number.isFinite(geometry.h) ? geometry.h : 560, height, maxHeight);
    return {
      w: w,
      h: h,
      right: clamp(Number.isFinite(geometry.right) ? geometry.right : 20, 8, Math.max(8, viewport.width - w - 8)),
      bottom: clamp(Number.isFinite(geometry.bottom) ? geometry.bottom : 20, 8, Math.max(8, viewport.height - h - 8))
    };
  }

  function dragWidgetGeometry(start, dx, dy, viewport) {
    return clampWidgetGeometry({
      w: start.w,
      h: start.h,
      right: start.right - dx,
      bottom: start.bottom - dy
    }, viewport);
  }

  function resizeWidgetGeometry(start, dx, dy, viewport) {
    return clampWidgetGeometry({
      w: start.w - dx,
      h: start.h - dy,
      right: start.right,
      bottom: start.bottom
    }, viewport);
  }

  function mobileSheetViewport(viewport, layoutHeight) {
    var top = Math.max(0, viewport ? viewport.offsetTop : 0);
    var height = viewport ? viewport.height : layoutHeight;
    return {top: top, height: Math.max(0, height)};
  }

  function shouldMinimizeSheet(dx, dy) {
    return dy > 80 && dy > Math.abs(dx) * 1.5;
  }

  function readWidgetState() {
    var saved = {};
    try { saved = JSON.parse(root.localStorage.getItem("fk_chat_ui_v2") || "{}"); } catch (error) {}
    if (!saved || typeof saved !== "object" || Array.isArray(saved)) saved = {};
    return {
      open: typeof saved.open === "boolean" ? saved.open : false,
      w: Number.isFinite(saved.w) ? saved.w : 400,
      h: Number.isFinite(saved.h) ? saved.h : 560,
      right: Number.isFinite(saved.right) ? saved.right : 20,
      bottom: Number.isFinite(saved.bottom) ? saved.bottom : 20,
      activeConvId: typeof saved.activeConvId === "string" ? saved.activeConvId : "",
      activeTab: saved.activeTab === "library" ? "library" : "chat"
    };
  }

  function mountWidget(element) {
    var state = readWidgetState();
    var mobileSheet = root.matchMedia("(max-width: 760px)");
    var geometry = mobileSheet.matches
      ? {w: state.w, h: state.h, right: state.right, bottom: state.bottom}
      : clampWidgetGeometry(state, {width: root.innerWidth || 0, height: root.innerHeight || 0});
    var launcher = root.document && root.document.querySelector("[data-chat-launcher]");
    var launcherWrap = root.document && root.document.querySelector("[data-chat-launcher-wrap]");
    var dragHandle = element && element.querySelector("[data-chat-drag-handle]");
    var resizeHandle = element && element.querySelector("[data-chat-resize]");
    var updates = element && element.querySelector("[data-chat-updates]");
    var session = new SessionController(element, {
      onPageDirty: function (dirty, detail) {
        if (detail && detail.refresh) {
          var target = session.pendingEntityURL;
          var path = root.location ? root.location.pathname || "" : "";
          if (target && target !== path && /\/new$/.test(path) && target.indexOf("/new") === -1) {
            session.pendingEntityURL = "";
            if (root.location && root.location.assign) {
              root.location.assign(target);
              return;
            }
          }
          if (root.FKApp && root.FKApp.refreshMain) {
            root.FKApp.refreshMain().then(function () {
              session.pendingEntityURL = "";
              if (updates) updates.hidden = true;
            }).catch(function (error) {
              session.showToast(error.message);
            });
          } else if (root.location && root.location.reload) root.location.reload();
          return;
        }
        if (updates) updates.hidden = !dirty;
      }
    });
    session.widgetState = state;

    function saveState() {
      state.w = geometry.w;
      state.h = geometry.h;
      state.right = geometry.right;
      state.bottom = geometry.bottom;
      state.activeConvId = session.conversationID;
      try { root.localStorage.setItem("fk_chat_ui_v2", JSON.stringify(state)); } catch (error) {}
    }

    function applyGeometry() {
      element.style.setProperty("--chat-w", geometry.w + "px");
      element.style.setProperty("--chat-h", geometry.h + "px");
      element.style.setProperty("--chat-right", geometry.right + "px");
      element.style.setProperty("--chat-bottom", geometry.bottom + "px");
    }

    function updateMobileSheet() {
      var mobile = mobileSheet.matches;
      if (root.document && root.document.body) {
        root.document.body.classList.toggle("has-chat-sheet", mobile && state.open);
      }
      if (!mobile) return;
      var viewport = mobileSheetViewport(root.visualViewport, root.innerHeight || 0);
      element.style.setProperty("--chat-viewport-top", viewport.top + "px");
      element.style.setProperty("--chat-viewport-height", viewport.height + "px");
    }

    function setOpen(open, returnFocus) {
      state.open = Boolean(open);
      element.hidden = !state.open;
      if (launcherWrap) launcherWrap.hidden = state.open;
      if (launcher) launcher.setAttribute("aria-expanded", state.open ? "true" : "false");
      if (!state.open) session.closePopover();
      updateMobileSheet();
      saveState();
      if (state.open) {
        var input = element.querySelector("[data-chat-message], [data-chat-input], [name=message]");
        if (mobileSheet.matches) element.focus();
        else if (input && !input.disabled) input.focus();
        else {
          var stop = element.querySelector("[data-chat-stop]");
          if (stop && !stop.hidden) stop.focus();
        }
      } else if (returnFocus && launcher) launcher.focus();
    }

    function resetGeometry() {
      geometry = clampWidgetGeometry({w: 400, h: 560, right: 20, bottom: 20},
        {width: root.innerWidth || 0, height: root.innerHeight || 0});
      applyGeometry();
      saveState();
    }

    function focusableElements() {
      if (!element) return [];
      return Array.prototype.slice.call(element.querySelectorAll(
        'a[href], button:not([disabled]), input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])'
      )).filter(function (node) {
        return !node.hidden && !node.closest("[hidden], .is-hidden") && node.getAttribute("aria-hidden") !== "true";
      });
    }

    function bindPointer(handle, isResize) {
      if (!handle) return;
      var activePointer = null;
      var startX = 0;
      var startY = 0;
      var start = null;
      handle.addEventListener("pointerdown", function (event) {
        if (mobileSheet.matches) return;
        if (event.button !== 0 || !isResize && event.target.closest("button, a, input, [data-chat-conversation-list]")) return;
        event.preventDefault();
        activePointer = event.pointerId;
        startX = event.clientX;
        startY = event.clientY;
        var rect = element.getBoundingClientRect();
        start = {
          w: rect.width,
          h: rect.height,
          right: (root.innerWidth || 0) - rect.right,
          bottom: (root.innerHeight || 0) - rect.bottom
        };
        element.classList.add(isResize ? "is-resizing" : "is-dragging");
        handle.setPointerCapture(event.pointerId);
      });
      handle.addEventListener("pointermove", function (event) {
        if (event.pointerId !== activePointer || !start) return;
        var dx = event.clientX - startX;
        var dy = event.clientY - startY;
        geometry = isResize
          ? resizeWidgetGeometry(start, dx, dy, {width: root.innerWidth || 0, height: root.innerHeight || 0})
          : dragWidgetGeometry(start, dx, dy, {width: root.innerWidth || 0, height: root.innerHeight || 0});
        applyGeometry();
      });
      function finish(event) {
        if (event.pointerId !== activePointer) return;
        activePointer = null;
        start = null;
        element.classList.remove("is-dragging", "is-resizing");
        saveState();
      }
      handle.addEventListener("pointerup", finish);
      handle.addEventListener("pointercancel", finish);
    }

    applyGeometry();
    if (!state.activeConvId && session.conversationID) state.activeConvId = session.conversationID;
    session.conversationID = state.activeConvId;
    if (state.activeConvId && element) element.setAttribute("data-conversation-id", state.activeConvId);
    setOpen(state.open, false);
    session.startTab(state.activeTab);
    bindPointer(dragHandle, false);
    bindPointer(resizeHandle, true);

    if (dragHandle) {
      var sheetStart = null;
      dragHandle.addEventListener("touchstart", function (event) {
        if (!mobileSheet.matches || event.touches.length !== 1 || event.target.closest("button, a, input")) return;
        sheetStart = {x: event.touches[0].clientX, y: event.touches[0].clientY};
      }, {passive: true});
      dragHandle.addEventListener("touchend", function (event) {
        if (sheetStart && event.changedTouches.length &&
          shouldMinimizeSheet(event.changedTouches[0].clientX - sheetStart.x, event.changedTouches[0].clientY - sheetStart.y)) {
          setOpen(false, true);
        }
        sheetStart = null;
      });
      dragHandle.addEventListener("touchcancel", function () { sheetStart = null; });
    }

    if (launcher) launcher.addEventListener("click", function () { setOpen(true, false); });
    var minimize = element && element.querySelector("[data-chat-minimize]");
    if (minimize) minimize.addEventListener("click", function () { setOpen(false, true); });
    if (dragHandle) dragHandle.addEventListener("dblclick", function (event) {
      if (!mobileSheet.matches && !event.target.closest("button, a, input")) resetGeometry();
    });
    if (resizeHandle) resizeHandle.addEventListener("dblclick", function () {
      if (!mobileSheet.matches) resetGeometry();
    });
    if (root.addEventListener) root.addEventListener("resize", function () {
      updateMobileSheet();
      if (!mobileSheet.matches) {
        geometry = clampWidgetGeometry(geometry, {width: root.innerWidth || 0, height: root.innerHeight || 0});
        applyGeometry();
        saveState();
      }
    });
    if (root.visualViewport) {
      root.visualViewport.addEventListener("resize", updateMobileSheet);
      root.visualViewport.addEventListener("scroll", updateMobileSheet);
    }
    if (root.document) {
      root.document.addEventListener("pointerdown", function (event) {
        if (!session.popoverState.isOpen()) return;
        var conversations = element.querySelector("[data-chat-conversations]");
        if (!element.contains(event.target) || !session.popover.contains(event.target) &&
          !conversations.contains(event.target)) session.closePopover();
      });
      root.document.addEventListener("input", updatePageDirty);
      root.document.addEventListener("change", updatePageDirty);
      root.document.addEventListener("click", updatePageDirty);
    }
    function updatePageDirty(event) {
      var form = event.target.closest && event.target.closest("#main-content form");
      if (form && updates) {
        if (event.type === "input" || event.type === "change") form.setAttribute("data-dirty", "1");
        if (form.getAttribute("data-dirty") === "1") updates.hidden = false;
      }
    }
    if (root.document && updates && root.document.querySelector("#main-content form[data-dirty='1']")) {
      updates.hidden = false;
    }
    if (element) element.addEventListener("keydown", function (event) {
      if (event.key === "Escape") {
        if (session.popoverState.isOpen()) {
          session.closePopover();
          var conversations = element.querySelector("[data-chat-conversations]");
          if (conversations) conversations.focus();
        } else setOpen(false, true);
        event.preventDefault();
        return;
      }
      if (event.key !== "Tab") return;
      var focusable = focusableElements();
      if (!focusable.length) {
        event.preventDefault();
        element.focus();
        return;
      }
      var first = focusable[0];
      var last = focusable[focusable.length - 1];
      if (event.shiftKey && (root.document.activeElement === first || root.document.activeElement === element)) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && root.document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
    });
    if (session.conversationID) {
      session.loadConversation(state.activeConvId);
    } else if (session.transcript && !session.transcript.firstElementChild) session.clearTranscript();
    return session;
  }

  function mountPage(element) {
    var defaultDocumentTitle = root.document ? root.document.title : "";
    var titleSuffix = root.document ? root.document.title.split(" — ").slice(-1)[0] : "";
    var session = new SessionController(element, {
      onConversationCreated: function (conversation) {
        updatePageConversation(conversation.conversation_id, conversation.title);
      },
      onTitleUpdated: function (id, title) {
        updatePageConversation(id, title);
        if (id && root.document) root.document.title = title + " — " + titleSuffix;
      },
      onConversationLoaded: function (data) {
        var title = data.conversation && data.conversation.title || "";
        updatePageConversation(session.conversationID, title);
        if (root.document) root.document.title = (title || defaultDocumentTitle.split(" — ")[0]) + " — " + titleSuffix;
      },
      onDraftStarted: function () {
        updatePageConversation("", "");
        if (root.document) root.document.title = defaultDocumentTitle;
      }
    });

    function updatePageConversation(id, title) {
      if (!element) return;
      var activeID = id || "";
      var header = element.querySelector("[data-chat-conv-header]");
      if (header) header.hidden = !activeID;
      var heading = element.querySelector("[data-chat-title]");
      if (heading) heading.textContent = title || "";
      var renameForm = element.querySelector("[data-chat-rename-form]");
      if (renameForm) {
        renameForm.action = activeID ? "/assistant/" + encodeURIComponent(activeID) + "/rename" : "";
        var input = renameForm.querySelector("[data-chat-rename-input]");
        if (input && root.document.activeElement !== input) input.value = title || "";
      }
      var deleteForm = element.querySelector("[data-chat-delete-form]");
      if (deleteForm) deleteForm.action = activeID ? "/assistant/" + encodeURIComponent(activeID) + "/delete" : "";
      element.querySelectorAll("[data-assistant-sidebar-list] [data-conversation-id]").forEach(function (item) {
        item.classList.toggle("is-active", item.getAttribute("data-conversation-id") === activeID);
      });
      if (root.history && root.location) {
        var path = activeID ? "/assistant/" + encodeURIComponent(activeID) : "/assistant";
        if (root.location.pathname !== path) root.history.replaceState(null, "", path);
      }
    }

    var titleNode = element.querySelector("[data-chat-title]");
    updatePageConversation(session.conversationID, titleNode && titleNode.textContent || "");
    if (session.scrollManager && session.transcript && session.transcript.children.length) {
      session.scrollManager.scrollToBottom(false);
    }
    return session;
  }

  root.FKChat = Object.freeze({
    SafeHTML: Object.freeze({adoptSafeHTML: adoptSafeHTML, isSafeLink: safeLink}),
    StreamClient: Object.freeze({stream: stream}),
    TurnRenderer: Object.freeze({
      renderUserTurn: renderUserTurn,
      renderAssistantTurn: renderAssistantTurn,
      createLiveAssistantTurn: createLiveAssistantTurn,
      renderConfirmationCard: renderConfirmationCard,
      renderEmptyState: renderEmptyState,
      renderLoadingSkeleton: renderLoadingSkeleton,
      renderTurnError: renderTurnError,
      toolGroupSummary: toolGroupSummary
    }),
    ComposerController: ComposerController,
    ScrollManager: ScrollManager,
    SessionController: SessionController,
    WidgetGeometry: Object.freeze({
      clamp: clampWidgetGeometry,
      drag: dragWidgetGeometry,
      resize: resizeWidgetGeometry,
      mobileViewport: mobileSheetViewport,
      shouldMinimizeSheet: shouldMinimizeSheet
    }),
    PopoverState: createPopoverState,
    mountWidget: mountWidget,
    mountPage: mountPage
  });
})(typeof window !== "undefined" ? window : globalThis);
