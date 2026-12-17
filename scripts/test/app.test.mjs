import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import test from "node:test";
import vm from "node:vm";

const app = readFileSync(new URL("../../internal/web/static/app.js", import.meta.url), "utf8");

function mountApp(controls, {mobile = new EventTarget(), lang = "en"} = {}) {
  vm.runInNewContext(app, {
    document: {
      documentElement: {lang},
      body: {classList: {add() {}}},
      querySelector: (selector) => controls[selector] || null,
      addEventListener() {}
    },
    window: {matchMedia: (query) => query.includes("max-width") ? mobile : new EventTarget()}
  });
}

function mountNavigation(matches = true) {
  const control = () => Object.assign(new EventTarget(), {
    attributes: new Map(),
    setAttribute(name, value) { this.attributes.set(name, value); },
    focus() { this.focused = true; },
    appendChild(child) { child.parent = this; }
  });
  const toggle = control();
  const menu = control();
  const current = control();
  const slot = control();
  const drawer = Object.assign(control(), {
    open: false,
    showModal() { this.open = true; },
    close() {
      this.open = false;
      this.dispatchEvent(new Event("close"));
    }
  });
  const mobile = Object.assign(control(), {matches});
  menu.querySelector = () => current;
  slot.appendChild(menu);
  mountApp({
    "[data-nav-toggle]": toggle, "[data-nav-menu]": menu,
    "[data-sidebar-slot]": slot, "[data-nav-drawer]": drawer
  }, {mobile});
  return {toggle, menu, slot, drawer, mobile, current};
}

test("mobile navigation reuses the desktop menu and restores focus after dismissal", () => {
  const {toggle, menu, slot, drawer} = mountNavigation();
  toggle.dispatchEvent(new Event("click"));
  assert.equal(drawer.open, true);
  assert.equal(menu.parent, drawer);
  assert.equal(toggle.attributes.get("aria-expanded"), "true");

  drawer.dispatchEvent(new Event("click"));
  assert.equal(drawer.open, false);
  assert.equal(menu.parent, slot);
  assert.equal(toggle.attributes.get("aria-expanded"), "false");
  assert.equal(toggle.focused, true);
});

test("desktop breakpoint closes the drawer and focuses the current navigation link", () => {
  const {toggle, slot, menu, drawer, mobile, current} = mountNavigation();
  toggle.dispatchEvent(new Event("click"));
  mobile.matches = false;
  mobile.dispatchEvent(new Event("change"));
  assert.equal(drawer.open, false);
  assert.equal(menu.parent, slot);
  assert.equal(current.focused, true);
  toggle.dispatchEvent(new Event("click"));
  assert.equal(drawer.open, false);
});

test("journal totals remain interactive and use the document language", () => {
  const debit = {value: "1255,25"};
  const credit = {value: ""};
  const row = {querySelector: (s) => ({"[data-j-debit]": debit, "[data-j-credit]": credit})[s]};
  const body = Object.assign(new EventTarget(), {querySelectorAll: () => [row]});
  const total = {};
  const difference = {};
  const status = {};
  const form = {
    getAttribute: () => null,
    querySelector: (s) => ({
      "[data-jlines-body]": body, "[data-j-debit-total]": total,
      "[data-j-diff]": difference, "[data-j-status]": status
    })[s]
  };
  mountApp({"#main-content": {
    querySelector: () => null,
    querySelectorAll: (s) => s === "[data-journal-form]" ? [form] : []
  }}, {lang: "fi"});
  assert.equal(total.textContent, "1 255,25 €");
  assert.equal(status.textContent, "Unbalanced");
  credit.value = debit.value;
  body.dispatchEvent(new Event("input"));
  assert.equal(difference.textContent, "0,00 €");
  assert.equal(status.textContent, "Balanced");
});
