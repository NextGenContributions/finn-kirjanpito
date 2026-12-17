# UI redesign

The authenticated workspace uses one grouped sidebar. At 840px and below, the same navigation moves into a native modal drawer, with Escape, backdrop dismissal, and focus restoration. Without JavaScript, the links remain visible inline. Language, appearance, and sign-out stay together at the foot of the sidebar. Products live under Sales; assets and accruals remain under Year End.

## Tokens and components

`internal/web/static/app.css` defines light, dark, and automatic dark themes. Neutral canvas and surfaces use `--bg`, `--surface`, and `--surface-muted`; a muted blue accent uses `--primary` and `--accent-soft`. `--border` is decorative; `--control-border` and the focus outline identify interactive controls at higher contrast. Statuses pair text with semantic color. The type scale uses system fonts (24–28px titles, 16–18px section headings, roughly 14–15px body, and 13px hints), with tabular figures for amounts. Spacing follows 4/8px steps, and cards use 12–16px corners and soft shadows.

- Page headers pair a title and subtitle with the main action. Use primary for the next step, secondary for a peer action, ghost for quiet navigation, and danger for destructive actions.
- Use the shared 18px inline SVG icons and `empty-panel` for first-use states with a next action. Form help and errors stay in context. Form grids use two columns when space permits and one on mobile.
- Ledger tables keep headers visible within the scroll region, align amounts to the right, and use written status pills. Only the table region scrolls horizontally when the data needs more room.

The app loads styles and scripts from its own static bundle. Standalone archived invoice HTML is not an app template: it retains its existing hashed stylesheet so issued documents remain readable offline and byte-for-byte unchanged.

## Page hierarchy and screenshot references

Dashboard puts work needing attention above the four KPIs. Pending VAT returns are collapsed by default, with a count and every period still reachable. VAT separates period status totals from the ledger and distinguishes local confirmation from submission to MyTax. Settings has one secondary navigation shared across its pages, starting with Company, Users, Assistant, API, and Backups.

Before: `/tmp/ui-before/dash.png`, `dark-dash.png`, `pvat.png`, `psettings.png`, `psales.png`, `ppurchases.png`. After captures use `ui-redesign/<page>-<light|dark>-<1440|390>.png` in the session artifacts, including `dashboard-light-1440.png`, `dashboard-dark-390.png`, `vat-light-390.png`, `settings-dark-1440.png`, and `drawer-dark-390.png`. Captures are review artifacts rather than shipped assets.

## Mobile

The sidebar becomes a native modal drawer at 840px and below; it retains the language and theme controls, traps focus, and closes on Escape, backdrop or navigation. At 760px and below, forms and multi-column content collapse, controls use larger touch targets, and safe-area insets protect the shell. Wide data tables scroll in keyboard-focusable, labelled regions; printing retains the desktop layout.

At 760px and below the floating assistant is a viewport-height bottom sheet, with a drag handle, a downward swipe or minimize button, a separately scrolling transcript, and a composer above the visual viewport's keyboard. Its resize handle and desktop dragging are disabled without overwriting the saved desktop geometry. The launcher and composer respect safe areas. Desktop retains its movable, resizable panel.

Software-keyboard and safe-area behaviour depends on browser viewport reporting; desktop browser emulation cannot replace testing on physical iOS and Android devices. Wide accounting tables still require horizontal scrolling on a phone.
