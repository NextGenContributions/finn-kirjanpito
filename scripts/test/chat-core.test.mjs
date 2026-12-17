import assert from "node:assert/strict";
import {execFileSync} from "node:child_process";
import {readFileSync} from "node:fs";
import {fileURLToPath} from "node:url";
import test from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../internal/web/static/chat-core.js", import.meta.url), "utf8");
vm.runInThisContext(source, {filename: "chat-core.js"});
const {ComposerController, PopoverState, ScrollManager, SessionController, StreamClient, TurnRenderer, WidgetGeometry} = globalThis.FKChat;

test("chat scripts parse as ES2018", () => {
  const parser = `
    const acorn = require("internal/deps/acorn/acorn/dist/acorn");
    const fs = require("fs");
    process.argv.slice(1).forEach((path) => acorn.parse(fs.readFileSync(path, "utf8"), {ecmaVersion: 2018}));
  `;
  execFileSync(process.execPath, ["--expose-internals", "-e", parser,
    fileURLToPath(new URL("../../internal/web/static/chat-core.js", import.meta.url)),
    fileURLToPath(new URL("../../internal/web/static/app.js", import.meta.url))]);
});

function responseWithChunks(chunks) {
  let index = 0;
  return {
    ok: true,
    body: {
      getReader() {
        return {
          read() {
            if (index < chunks.length) return Promise.resolve({done: false, value: chunks[index++]});
            return Promise.resolve({done: true, value: undefined});
          }
        };
      }
    }
  };
}

test("SSE parser handles split UTF-8 frames, pings, malformed JSON, and missing terminal", async () => {
  const encoder = new TextEncoder();
  const frame = encoder.encode('event: text_delta\ndata: {"delta":"€"}\n\n: ping\n\nevent: nope\ndata: {bad}\n\n');
  const split = frame.indexOf(0xe2) + 1;
  const chunks = [frame.slice(0, split), frame.slice(split)];
  const events = [];
  let heartbeats = 0;
  let parseErrors = 0;
  let terminals = 0;
  await StreamClient.stream("/events", {
    fetch: async () => responseWithChunks(chunks),
    watchdogMs: 1000
  }, {
    onEvent: (name, data) => events.push([name, data]),
    onHeartbeat: () => heartbeats++,
    onParseError: () => parseErrors++,
    onTerminal: () => terminals++
  }).promise;

  assert.deepEqual(events[0], ["text_delta", {delta: "€"}]);
  assert.equal(heartbeats, 1);
  assert.equal(parseErrors, 1);
  assert.equal(events.at(-1)[0], "turn_error");
  assert.equal(events.at(-1)[1].code, "stream_interrupted");
  assert.equal(terminals, 1);
});

test("35-second watchdog is reset by a ping and reports a stalled stream", async () => {
  let now = 0;
  let nextTimer = 1;
  const timers = new Map();
  const setTimeout = (callback, delay) => {
    const id = nextTimer++;
    timers.set(id, {at: now + delay, callback});
    return id;
  };
  const clearTimeout = (id) => timers.delete(id);
  const advance = async (ms) => {
    now += ms;
    for (const [id, timer] of [...timers]) {
      if (timer.at <= now) {
        timers.delete(id);
        timer.callback();
      }
    }
    await new Promise((resolve) => setImmediate(resolve));
  };
  let reads = 0;
  const response = {
    ok: true,
    body: {
      getReader() {
        return {
          read() {
            reads++;
            if (reads === 1) return Promise.resolve({done: false, value: new TextEncoder().encode(": ping\n\n")});
            return new Promise(() => {});
          }
        };
      }
    }
  };
  const events = [];
  const handle = StreamClient.stream("/events", {
    fetch: async () => response,
    watchdogMs: 35000,
    setTimeout,
    clearTimeout
  }, {onEvent: (name, payload) => events.push([name, payload])});
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(reads, 2);
  await advance(34000);
  assert.equal(events.length, 0);
  await advance(1000);
  assert.equal(events[0][0], "turn_error");
  assert.equal(events[0][1].code, "stream_stalled");
  await handle.promise;
});

test("composer Enter behavior preserves newlines and guards IME input", () => {
  const key = (overrides = {}) => ({key: "Enter", ...overrides});
  assert.equal(ComposerController.shouldSendOnEnter(key(), false, false), true);
  assert.equal(ComposerController.shouldSendOnEnter(key({shiftKey: true}), false, false), false);
  assert.equal(ComposerController.shouldSendOnEnter(key({isComposing: true}), false, false), false);
  assert.equal(ComposerController.shouldSendOnEnter(key({keyCode: 229}), false, false), false);
  assert.equal(ComposerController.shouldSendOnEnter(key(), true, false), false);
  assert.equal(ComposerController.shouldSendOnEnter(key({ctrlKey: true}), false, true), true);
  assert.equal(ComposerController.shouldSendOnEnter(key({metaKey: true}), false, true), true);
  assert.equal(ComposerController.shouldSendOnEnter(key(), false, true), true);
});

test("terminal stream events do not produce a fallback error on EOF", async () => {
  for (const terminal of ["message_done", "turn_error", "turn_aborted", "done"]) {
    const events = [];
    await StreamClient.stream("/events", {
      fetch: async () => responseWithChunks([new TextEncoder().encode(`event: ${terminal}\ndata: {}\n\n`)]),
      watchdogMs: 1000
    }, {onEvent: (name) => events.push(name)}).promise;
    assert.deepEqual(events, [terminal]);
  }
});

test("transport failure after a terminal event does not display another error", async () => {
  let reads = 0;
  const events = [];
  let errors = 0;
  const response = {ok: true, body: {getReader: () => ({read() {
    if (reads++ === 0) return Promise.resolve({done: false, value: new TextEncoder().encode('event: message_done\ndata: {}\n\n')});
    return Promise.reject(new Error("connection lost"));
  }})}};
  await StreamClient.stream("/events", {fetch: async () => response}, {
    onEvent: (name) => events.push(name), onError: () => errors++
  }).promise;
  assert.deepEqual(events, ["message_done"]);
  assert.equal(errors, 0);
});

test("widget drag and resize geometry use the correct signs and clamp inside the viewport", () => {
  const viewport = {width: 1000, height: 800};
  const start = {w: 400, h: 560, right: 50, bottom: 40};
  assert.deepEqual(WidgetGeometry.drag(start, 30, 20, viewport),
    {w: 400, h: 560, right: 20, bottom: 20});
  assert.deepEqual(WidgetGeometry.drag(start, -1000, -1000, viewport),
    {w: 400, h: 560, right: 592, bottom: 232});
  assert.deepEqual(WidgetGeometry.resize(start, -100, -100, viewport),
    {w: 500, h: 660, right: 50, bottom: 40});
  assert.deepEqual(WidgetGeometry.resize(start, 500, 500, viewport),
    {w: 320, h: 400, right: 50, bottom: 40});
  assert.deepEqual(WidgetGeometry.clamp({w: 700, h: 650, right: 500, bottom: 200},
    {width: 360, height: 800}), {w: 344, h: 650, right: 8, bottom: 142});
});

test("conversation popover state opens, toggles, and closes idempotently", () => {
  const changes = [];
  const popover = PopoverState((open) => changes.push(open));
  assert.equal(popover.isOpen(), false);
  assert.equal(popover.toggle(), true);
  assert.equal(popover.isOpen(), true);
  assert.equal(popover.set(false), false);
  assert.equal(popover.set(false), false);
  assert.deepEqual(changes, [true, false]);
});

test("tool grouping summaries reflect thinking, running, counts, and failures", () => {
  const summary = TurnRenderer.toolGroupSummary;
  assert.equal(summary([], false, {}), "Assistant is working…");
  assert.equal(summary([{name: "vat_return_get", status: "running"}], false, {}), "Running vat_return_get…");
  assert.equal(summary([{status: "succeeded"}, {status: "succeeded"}], true, {}), "Used 2 tools");
  assert.equal(summary([{status: "failed", is_error: true, summary: "Not available"}], true, {}),
    "Used 1 tool · 1 failed · Not available");
});

test("scroll manager follows only while pinned and exposes jump-to-latest", () => {
  const listeners = {};
  const scroller = {
    scrollHeight: 1000,
    scrollTop: 900,
    clientHeight: 100,
    addEventListener(name, callback) { listeners[name] = callback; },
    scrollTo({top}) { this.scrollTop = top; }
  };
  const jump = {hidden: true, addEventListener(name, callback) { listeners["jump-" + name] = callback; }};
  const manager = new ScrollManager(scroller, jump);
  assert.equal(manager.isPinnedToBottom, true);
  scroller.scrollTop = 500;
  listeners.scroll();
  assert.equal(manager.isPinnedToBottom, false);
  assert.equal(jump.hidden, false);
  manager.scrollIfPinned();
  assert.equal(scroller.scrollTop, 500);
  listeners["jump-click"]();
  assert.equal(scroller.scrollTop, 1000);
  assert.equal(jump.hidden, true);
});

test("scroll manager keeps following when new content grows without a user scroll", () => {
  const listeners = {};
  const scroller = {
    scrollHeight: 1000,
    scrollTop: 900,
    clientHeight: 100,
    addEventListener(name, callback) { listeners[name] = callback; },
    scrollTo({top}) { this.scrollTop = top; }
  };
  const jump = {hidden: true, addEventListener(name, callback) { listeners["jump-" + name] = callback; }};
  const manager = new ScrollManager(scroller, jump);
  scroller.scrollHeight = 1400;
  listeners.scroll();
  assert.equal(manager.isPinnedToBottom, true);
  manager.scrollIfPinned();
  assert.equal(scroller.scrollTop, 1400);
  assert.equal(jump.hidden, true);
});


test("conversation title updates only touch matching list entries", () => {
  const oldDocument = globalThis.document;
  const labelA = {textContent: "A"};
  const labelB = {textContent: "B"};
  const entry = (id, label) => ({
    getAttribute: (name) => name === "data-conversation-id" ? id : null,
    querySelector: () => label
  });
  const root = {
    document: {
      querySelectorAll: (selector) => {
        assert.equal(selector, "a[data-conversation-id], button[data-conversation-id]");
        return [entry("c1", labelA), entry("c2", labelB)];
      }
    },
    querySelector: () => null
  };
  const session = Object.create(SessionController.prototype);
  session.root = root;
  session.conversationID = "c1";
  session.popover = null;
  session.hooks = {};
  globalThis.document = root.document;
  try {
    session.updateConversationTitle("Renamed");
    assert.equal(labelA.textContent, "Renamed");
    assert.equal(labelB.textContent, "B");
  } finally {
    globalThis.document = oldDocument;
  }
});
test("draft send posts to the canonical messages endpoint without pre-creating a conversation", async () => {
  const requests = [];
  const oldFetch = globalThis.fetch;
  globalThis.fetch = async (url, options) => {
    requests.push({url, options});
    return responseWithChunks([new TextEncoder().encode(
      'event: conversation_created\ndata: {"conversation_id":"new-id","title":"Draft title"}\n\n' +
      'event: done\ndata: {"stopped_reason":"stop"}\n\n'
    )]);
  };
  const root = {
    getAttribute(name) { return name === "data-csrf" ? "token" : ""; },
    setAttribute() {},
    querySelector() { return null; },
    querySelectorAll() { return []; },
    addEventListener() {}
  };
  try {
    const session = new SessionController(root);
    await session.send("Check VAT");
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url, "/assistant/api/messages");
    assert.equal(requests[0].options.method, "POST");
    assert.equal(JSON.parse(requests[0].options.body).conversation_id, "");
    assert.equal(JSON.parse(requests[0].options.body).message, "Check VAT");
    assert.equal(session.conversationID, "new-id");
    assert.equal(requests.some((request) => request.url === "/assistant/api/conversations"), false);
  } finally {
    globalThis.fetch = oldFetch;
  }
});

test("clearing a draft clears the previous conversation title", () => {
  const oldDocument = globalThis.document;
  const title = {textContent: "Previous chat"};
  globalThis.document = {activeElement: null, querySelectorAll: () => []};
  try {
    const session = Object.create(SessionController.prototype);
    session.root = {querySelector: (selector) => selector === "[data-chat-title]" ? title : null};
    session.conversationID = "";
    session.hooks = {};
    session.updateConversationTitle("");
    assert.equal(title.textContent, "");
  } finally {
    globalThis.document = oldDocument;
  }
});

test("server-rendered library attach selects the chat tab", () => {
  const listeners = {};
  const session = Object.create(SessionController.prototype);
  session.root = {
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener: (name, handler) => { listeners[name] = handler; }
  };
  let attached;
  let selected;
  session.addAttachment = (file) => { attached = file; };
  session.startTab = (name) => { selected = name; };
  session.bindControls();
  const row = {querySelector: () => ({textContent: "receipt.pdf"})};
  const attach = {getAttribute: () => "file-1", closest: () => row};
  listeners.click({target: {closest: (selector) => selector === "[data-library-attach]" ? attach : null}});
  assert.deepEqual(attached, {id: "file-1", filename: "receipt.pdf"});
  assert.equal(selected, "chat");
});

test("widget launcher and minimize controls open and close the widget", () => {
  const oldDocument = globalThis.document;
  const oldMatchMedia = globalThis.matchMedia;
  globalThis.matchMedia = () => ({matches: false});
  const listeners = {};
  const launcher = {
    addEventListener: (name, fn) => { listeners.launch = fn; },
    setAttribute() {}, focus() {}
  };
  const minimize = {addEventListener: (name, fn) => { listeners.minimize = fn; }};
  const launcherWrap = {hidden: false};
  globalThis.document = {
    querySelector(selector) {
      if (selector === "[data-chat-launcher]") return launcher;
      if (selector === "[data-chat-launcher-wrap]") return launcherWrap;
      return null;
    },
    addEventListener() {}
  };
  const widget = {
    hidden: true, style: {setProperty() {}},
    getAttribute: () => "", setAttribute() {}, addEventListener() {},
    querySelector: (selector) => selector === "[data-chat-minimize]" ? minimize : null,
    querySelectorAll: () => []
  };
  try {
    globalThis.FKChat.mountWidget(widget);
    listeners.launch();
    assert.equal(widget.hidden, false);
    assert.equal(launcherWrap.hidden, true);
    listeners.minimize();
    assert.equal(widget.hidden, true);
    assert.equal(launcherWrap.hidden, false);
  } finally {
    globalThis.document = oldDocument;
    globalThis.matchMedia = oldMatchMedia;
  }
});

test("mobile sheet tracks the visual viewport and only dismisses deliberate downward swipes", () => {
  assert.deepEqual(WidgetGeometry.mobileViewport({offsetTop: 24, height: 480}, 844), {top: 24, height: 480});
  assert.deepEqual(WidgetGeometry.mobileViewport(null, 844), {top: 0, height: 844});
  assert.equal(WidgetGeometry.shouldMinimizeSheet(10, 100), true);
  assert.equal(WidgetGeometry.shouldMinimizeSheet(100, 100), false);
  assert.equal(WidgetGeometry.shouldMinimizeSheet(0, 80), false);
  assert.equal(WidgetGeometry.shouldMinimizeSheet(0, -100), false);
});

test("dynamic library attach selects the chat tab", () => {
  const oldDocument = globalThis.document;
  globalThis.document = {
    createElement() {
      return {
        children: [], listeners: {},
        setAttribute() {}, addEventListener(name, fn) { this.listeners[name] = fn; },
        append(...items) { this.children.push(...items); }
      };
    }
  };
  try {
    const session = Object.create(SessionController.prototype);
    session.i18n = {};
    let attached;
    let tab;
    session.addAttachment = (file) => { attached = file; };
    session.startTab = (name) => { tab = name; };
    const file = {id: "file-1", filename: "receipt.pdf"};
    const row = session.makeLibraryRow(file);
    row.children[2].listeners.click();
    assert.equal(attached, file);
    assert.equal(tab, "chat");
  } finally {
    globalThis.document = oldDocument;
  }
});

test("delayed title refresh updates the active conversation but not a manual rename", async () => {
  const oldTimeout = globalThis.setTimeout;
  const oldFetch = globalThis.fetch;
  let callback;
  let delay;
  globalThis.setTimeout = (fn, ms) => { callback = fn; delay = ms; };
  globalThis.fetch = async () => ({ok: true, json: async () => ({conversation: {id: "c1", title: "Generated"}})});
  try {
    const session = Object.create(SessionController.prototype);
    session.conversationID = "c1";
    session.titleVersion = 0;
    let updated = "";
    session.updateConversationTitle = (title) => { updated = title; };
    session.upsertConversation = () => {};
    session.showToast = (message) => { throw new Error(message); };
    session.refreshDelayedTitle();
    assert.ok(delay > 4000);
    callback();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(updated, "Generated");
    session.refreshDelayedTitle();
    session.titleVersion++;
    updated = "Manual";
    callback();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(updated, "Manual");
  } finally {
    globalThis.setTimeout = oldTimeout;
    globalThis.fetch = oldFetch;
  }
});

test("a newly inserted conversation has its initial title", () => {
  const oldDocument = globalThis.document;
  const oldCSS = globalThis.CSS;
  const list = {
    children: [],
    querySelector: () => null,
    querySelectorAll() { return this.children; },
    prepend(node) { this.children.unshift(node); }
  };
  globalThis.document = {
    createElement() {
      return {
        children: [], classList: {add() {}, remove() {}},
        setAttribute() {}, appendChild(child) { this.children.push(child); }
      };
    }
  };
  globalThis.CSS = {escape: (value) => value};
  try {
    const session = Object.create(SessionController.prototype);
    session.root = {querySelector: () => list};
    session.popover = null;
    session.upsertConversation({conversation_id: "c1", title: "Initial title"});
    assert.equal(list.children[0].children[0].textContent, "Initial title");
  } finally {
    globalThis.document = oldDocument;
    globalThis.CSS = oldCSS;
  }
});

test("retry sends the original user and failed assistant identities", async () => {
  const oldFetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push(JSON.parse(options.body));
    const data = requests.length === 1 ?
      'event: turn_start\ndata: {"user_message_id":17}\n\nevent: turn_error\ndata: {"message_id":18,"message":"Failed"}\n\n' :
      'event: turn_start\ndata: {"user_message_id":17}\n\nevent: done\ndata: {}\n\n';
    return responseWithChunks([new TextEncoder().encode(data)]);
  };
  const root = {
    getAttribute: (name) => name === "data-conversation-id" ? "c1" : "",
    setAttribute() {}, querySelector: () => null, querySelectorAll: () => [], addEventListener() {}
  };
  try {
    const session = new SessionController(root);
    await session.send("Retry me");
    await session.retry();
    assert.equal(requests[1].retry_user_message_id, 17);
    assert.equal(requests[1].retry_assistant_message_id, 18);
  } finally {
    globalThis.fetch = oldFetch;
  }
});

test("page transcript hydration matches a live failed turn and Retry reuses persisted identities", async () => {
  const oldDocument = globalThis.document;
  const oldFetch = globalThis.fetch;
  class Element {
    constructor(tag) {
      this.tagName = tag.toUpperCase();
      this.nodeType = 1;
      this.childNodes = [];
      this.attributes = {};
      this.listeners = {};
      this.className = "";
      this.textContent = "";
    }
    setAttribute(name, value) { this.attributes[name] = String(value); }
    getAttribute(name) { return Object.hasOwn(this.attributes, name) ? this.attributes[name] : null; }
    removeAttribute(name) { delete this.attributes[name]; }
    appendChild(child) {
      if (child.parentNode) child.remove();
      child.parentNode = this;
      this.childNodes.push(child);
      return child;
    }
    append(...children) { children.forEach((child) => this.appendChild(child)); }
    replaceChildren(...children) {
      this.childNodes.forEach((child) => { child.parentNode = null; });
      this.childNodes = [];
      this.append(...children);
    }
    remove() {
      if (!this.parentNode) return;
      this.parentNode.childNodes = this.parentNode.childNodes.filter((child) => child !== this);
      this.parentNode = null;
    }
    insertBefore(child, reference) {
      const index = this.childNodes.indexOf(reference);
      child.parentNode = this;
      this.childNodes.splice(index < 0 ? this.childNodes.length : index, 0, child);
    }
    replaceWith(other) {
      const parent = this.parentNode;
      const index = parent.childNodes.indexOf(this);
      this.parentNode = null;
      other.parentNode = parent;
      parent.childNodes[index] = other;
    }
    addEventListener(name, fn) { this.listeners[name] = fn; }
    querySelector(selector) {
      return this.childNodes.find((child) => selector === "summary" ? child.tagName === "SUMMARY" :
        selector === ".chat-tool-group" && child.className === "chat-tool-group") || null;
    }
    querySelectorAll() { return []; }
    get firstElementChild() { return this.childNodes[0] || null; }
  }
  globalThis.document = {
    createElement: (tag) => new Element(tag),
    querySelector: () => null,
    querySelectorAll: () => []
  };
  const requests = [];
  globalThis.fetch = async (url, options) => {
    requests.push({url, body: JSON.parse(options.body)});
    return responseWithChunks([new TextEncoder().encode(
      'event: turn_start\ndata: {"user_message_id":17}\n\nevent: done\ndata: {}\n\n')]);
  };
  const timestamp = "2026-12-16T12:00:00Z";
  const tool = {call_id: "call-1", name: "docs_search", status: "failed", is_error: true, summary: "Not available"};
  const turns = [
    {role: "user", message_id: 17, content: "Retry me", attachments: [{id: "a1", filename: "file.pdf"}]},
    {role: "assistant", message_id: 18, status: "error", error_code: "provider_error",
      error_message: "Failed", content: "Partial", created_at: timestamp, tools: [tool]}
  ];
  const transcript = new Element("div");
  transcript.setAttribute("data-chat-turns", JSON.stringify(turns));
  const page = {
    getAttribute: (name) => name === "data-conversation-id" ? "c1" : "",
    setAttribute() {}, addEventListener() {}, querySelectorAll: () => [],
    querySelector: (selector) => selector === "[data-chat-messages]" ? transcript : null
  };
  const snapshot = (node) => ({
    tag: node.tagName, className: node.className, attributes: node.attributes,
    text: node.textContent, dateTime: node.dateTime || "", children: node.childNodes.map(snapshot)
  });
  try {
    const session = new SessionController(page);
    const hydrated = transcript.childNodes[1];
    const liveContainer = new Element("div");
    const live = TurnRenderer.createLiveAssistantTurn(liveContainer, {});
    live.addToolStart({call_id: tool.call_id, name: tool.name});
    live.addToolResult({...tool, summary: "intermediate"});
    live.appendText("Partial");
    live.fail({turn: turns[1]}, () => {});
    assert.deepEqual(snapshot(hydrated), snapshot(live.element));
    const completed = {...turns[1], status: "completed", error_message: "", tools: [{...tool, status: "succeeded", is_error: false}]};
    const expected = TurnRenderer.renderAssistantTurn(completed, {});
    const liveCompleted = TurnRenderer.createLiveAssistantTurn(new Element("div"), {});
    liveCompleted.finalize({turn: completed});
    assert.deepEqual(snapshot(expected), snapshot(liveCompleted.element));
    const error = hydrated.childNodes.find((node) => node.className === "chat-turn-error");
    const retry = error.childNodes.find((node) => node.getAttribute("data-chat-retry") !== null);
    assert.ok(retry, "hydrated error has an actionable Retry hook");
    retry.listeners.click();
    await session.activeStream.promise;
    assert.equal(requests[0].url, "/assistant/api/messages");
    assert.equal(requests[0].body.retry_user_message_id, 17);
    assert.equal(requests[0].body.retry_assistant_message_id, 18);
    assert.deepEqual(requests[0].body.attachment_ids, ["a1"]);
    assert.equal(transcript.childNodes.includes(hydrated), false);
  } finally {
    globalThis.document = oldDocument;
    globalThis.fetch = oldFetch;
  }
});

test("retry does not submit a new user message when the failed turn identity is unknown", async () => {
  const session = Object.create(SessionController.prototype);
  session.lastPrompt = "Retry me";
  session.lastUserMessageID = 17;
  session.failedMessageID = 0;
  session.i18n = {};
  let requests = 0;
  let error;
  session.send = () => { requests++; };
  session.showToast = (message) => { error = message; };
  await session.retry();
  assert.equal(requests, 0);
  assert.ok(error);
});

test("retry recovers the failed turn identity after a truncated stream", async () => {
  const oldFetch = globalThis.fetch;
  const session = Object.create(SessionController.prototype);
  session.conversationID = "c1";
  session.lastPrompt = "Retry me";
  session.lastUserMessageID = 17;
  session.failedMessageID = 0;
  session.i18n = {};
  session.showToast = (message) => { throw new Error(message); };
  let sent;
  session.send = (text, options) => { sent = {text, options, failedID: session.failedMessageID}; };
  globalThis.fetch = async () => ({ok: true, json: async () => ({turns: [
    {role: "user", message_id: 17}, {role: "assistant", message_id: 18, status: "error"}
  ]})});
  try {
    await session.retry();
    assert.deepEqual(sent, {text: "Retry me", options: {retry: true}, failedID: 18});
  } finally {
    globalThis.fetch = oldFetch;
  }
});

test("ten tool calls render in one collapsed group", () => {
  const oldDocument = globalThis.document;
  function element(tag) {
    return {
      tagName: tag, children: [], className: "", open: false,
      appendChild(child) { this.children.push(child); return child; },
      append(...children) { this.children.push(...children); },
      addEventListener() {}, setAttribute() {}
    };
  }
  globalThis.document = {createElement: element};
  try {
    const tools = Array.from({length: 10}, (_, i) => ({name: "tool_" + i, status: "succeeded"}));
    const article = TurnRenderer.renderAssistantTurn({tools}, {});
    assert.equal(article.children.length, 1);
    const group = article.children[0];
    assert.equal(group.className, "chat-tool-group");
    assert.equal(group.open, false);
    assert.equal(group.children.filter((child) => child.className === "chat-tool-item").length, 10);
    assert.equal(group.children[0].textContent, "Used 10 tools");
  } finally {
    globalThis.document = oldDocument;
  }
});

test("page and widget load rendered tables and actionable confirmations", async () => {
  const oldDocument = globalThis.document;
  const oldParser = globalThis.DOMParser;
  const oldFetch = globalThis.fetch;
  class Element {
    constructor(tag, nodeType = 1, value = "") {
      this.tagName = tag.toUpperCase();
      this.nodeType = nodeType;
      this.nodeValue = value;
      this.childNodes = [];
      this.attributes = [];
      this.listeners = {};
    }
    setAttribute(name, value) { this.attributes.push({name, value}); }
    getAttribute(name) { const attr = this.attributes.find((item) => item.name === name); return attr && attr.value; }
    appendChild(child) {
      if (child.nodeType === 11) this.childNodes.push(...child.childNodes);
      else this.childNodes.push(child);
      return child;
    }
    append(...children) { children.forEach((child) => this.appendChild(child)); }
    replaceChildren(...children) { this.childNodes = []; this.append(...children); }
    addEventListener(name, fn) { this.listeners[name] = fn; }
    querySelectorAll() { return []; }
    closest() { return null; }
    get firstElementChild() { return this.childNodes.find((child) => child.nodeType === 1); }
  }
  const element = (tag) => new Element(tag);
  globalThis.document = {
    createElement: element,
    createDocumentFragment: () => new Element("fragment", 11),
    createTextNode: (text) => new Element("text", 3, text),
    querySelectorAll: () => []
  };
  globalThis.DOMParser = class {
    parseFromString(html) {
      const body = element("body");
      const stack = [body];
      (html.match(/<[^>]+>|[^<]+/g) || []).forEach((token) => {
        if (token.startsWith("</")) {
          stack.pop();
        } else if (token.startsWith("<")) {
          const tag = /^<([a-z]+)/.exec(token);
          if (!tag) throw new Error("unsupported fixture markup");
          const node = element(tag[1]);
          const cls = /class="([^"]*)"/.exec(token);
          if (cls) node.setAttribute("class", cls[1]);
          stack[stack.length - 1].appendChild(node);
          if (!token.endsWith("/>")) stack.push(node);
        } else {
          stack[stack.length - 1].appendChild(globalThis.document.createTextNode(token));
        }
      });
      return {body};
    }
  };
  globalThis.fetch = async () => ({ok: true, json: async () => ({
    conversation: {title: "VAT"},
    turns: [{role: "assistant", content: "VAT", content_html: "<div class=\"md-table-wrap\"><table class=\"md-table\"><tbody><tr><td>VAT</td></tr></tbody></table></div>",
      confirmations: [{token: "token-1", summary: "File VAT"}]}]
  })});
  const find = (node, predicate) => predicate(node) ? node :
    (node.childNodes || []).map((child) => find(child, predicate)).find(Boolean);
  try {
    for (const surface of ["page", "widget"]) {
      const transcript = element("div");
      const root = {
        getAttribute: () => "", setAttribute() {}, addEventListener() {},
        querySelector: (selector) => selector === "[data-chat-messages]" ? transcript : null,
        querySelectorAll: () => []
      };
      const session = new SessionController(root);
      let confirmed;
      session.confirm = (confirmation) => { confirmed = confirmation.token; };
      await session.loadConversation(surface);
      const table = find(transcript, (node) => node.tagName === "TABLE");
      const card = find(transcript, (node) => node.className === "assistant-confirmation chat-confirm-card");
      assert.ok(table, surface + " table");
      assert.ok(card, surface + " confirmation");
      card.childNodes.find((node) => node.tagName === "BUTTON").listeners.click();
      assert.equal(confirmed, "token-1");
    }
  } finally {
    globalThis.document = oldDocument;
    globalThis.DOMParser = oldParser;
    globalThis.fetch = oldFetch;
  }
});

test("HTTP conflict becomes a visible stream error", async () => {
  const oldDocument = globalThis.document;
  const errorBox = {
    hidden: true, children: [],
    replaceChildren() { this.children = []; },
    appendChild(child) { this.children.push(child); }
  };
  globalThis.document = {
    createTextNode: (text) => ({textContent: text}),
    createElement: () => ({addEventListener() {}, setAttribute() {}})
  };
  const session = Object.create(SessionController.prototype);
  session.errorBox = errorBox;
  session.i18n = {};
  session.busy = () => {};
  const events = [];
  try {
    await StreamClient.stream("/events", {
      fetch: async () => ({ok: false, status: 409, text: async () => "Another assistant turn is already running."})
    }, {onEvent: (name, payload) => { events.push([name, payload]); session.onEvent(name, payload); }}).promise;
    assert.equal(events.length, 1);
    assert.equal(events[0][0], "turn_error");
    assert.equal(errorBox.hidden, false);
    assert.match(errorBox.children[0].textContent, /already running/);
  } finally {
    globalThis.document = oldDocument;
  }
});

test("HTTP conflict removes the unpersisted bubble and restores the composer", async () => {
  const oldDocument = globalThis.document;
  const oldFetch = globalThis.fetch;
  const transcript = {
    children: [], scrollHeight: 0, scrollTop: 0, clientHeight: 100,
    addEventListener() {}, querySelectorAll: () => [],
    appendChild(node) {
      this.children.push(node);
      node.remove = () => { this.children = this.children.filter((item) => item !== node); };
    }
  };
  globalThis.document = {
    querySelector: () => null,
    createElement: () => ({children: [], appendChild(child) { this.children.push(child); }})
  };
  globalThis.fetch = async () => ({ok: false, status: 409, text: async () => "Another turn is running"});
  const root = {
    getAttribute: (name) => name === "data-conversation-id" ? "c1" : "",
    setAttribute() {}, querySelector: (selector) => selector === "[data-chat-messages]" ? transcript : null,
    querySelectorAll: () => [], addEventListener() {}
  };
  try {
    const session = new SessionController(root);
    session.composer.input = {value: "Keep my message"};
    session.composer.clear = () => { session.composer.input.value = ""; };
    let error;
    session.showToast = (message) => { error = message; };
    await session.send("Keep my message");
    assert.equal(transcript.children.length, 0);
    assert.equal(session.composer.input.value, "Keep my message");
    assert.match(error, /running/);
  } finally {
    globalThis.document = oldDocument;
    globalThis.fetch = oldFetch;
  }
});
