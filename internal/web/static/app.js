// tinvoice progressive enhancement (design §8.3). Every form works without
// this file; it only makes the invoice form nicer to use:
//   - a line's Fixed/Rate choice hides the quantity and unit boxes
//   - add, remove and reorder lines
//   - live totals with the server's rounding (calc.js)
//   - the currency and due date follow the chosen client
//   - the project list and PO # follow the chosen client and project
//   - leaving the page with unsaved changes asks for confirmation
// and, further down, the send checklist, the list filters and the
// unsaved-changes prompt on the Settings pages.
(function () {
  "use strict";
  document.documentElement.classList.add("js");

  const form = document.getElementById("invoice-form");
  const C = window.tinvoiceCalc;
  if (!form || !C) return;

  const lines = document.getElementById("lines");
  const template = document.getElementById("line-template");
  const client = form.querySelector("#client_id");
  const issue = form.querySelector("#issue_date");
  const due = form.querySelector("#due_date");
  const discKind = form.querySelector("#discount_kind");
  const discValue = form.querySelector("#discount_value");

  let exponent = Number(form.dataset.exponent || 2);
  let symbol = form.dataset.symbol || "$";

  // ---------- rows ----------

  const rows = () => [...lines.querySelectorAll(".line:not(.line-head)")];

  function enhanceRow(row) {
    row.querySelector(".line-tools").hidden = false;
    row.dataset.kind = row.querySelector('[name="line_kind"]').value;
  }

  form.querySelectorAll(".nojs").forEach(el => { el.hidden = true; });
  rows().forEach(enhanceRow);

  // Without JS the form shows several blank rows; keep one spare.
  const isBlank = row => ["line_desc", "line_qty", "line_price"]
    .every(n => row.querySelector(`[name="${n}"]`).value.trim() === "");
  const blanks = rows().filter(isBlank);
  blanks.slice(1).forEach(r => r.remove());

  const addBtn = document.getElementById("add-line");
  addBtn.hidden = false;
  addBtn.addEventListener("click", () => {
    const row = template.content.firstElementChild.cloneNode(true);
    lines.appendChild(row);
    enhanceRow(row);
    row.querySelector('[name="line_desc"]').focus();
    recalc();
  });

  lines.addEventListener("click", e => {
    const btn = e.target.closest("button");
    if (!btn) return;
    const row = btn.closest(".line");
    if (btn.hasAttribute("data-remove")) {
      // Keep the keyboard user in the list: focus the neighbouring line.
      let target = row;
      if (rows().length > 1) {
        const all = rows(), i = all.indexOf(row);
        target = all[i + 1] || all[i - 1];
        row.remove();
      } else {
        row.querySelectorAll('input[type="text"]').forEach(i => {
          if (i.name !== "line_unit" && i.name !== "line_tax") i.value = "";
        });
      }
      target.querySelector('[name="line_desc"]').focus();
    } else if (btn.dataset.move === "-1") {
      const prev = row.previousElementSibling;
      if (prev && !prev.classList.contains("line-head")) lines.insertBefore(row, prev);
      btn.focus();
    } else if (btn.dataset.move === "1") {
      const next = row.nextElementSibling;
      if (next) lines.insertBefore(next, row);
      btn.focus();
    }
    recalc();
  });

  // ---------- client → currency and due date ----------

  function addDays(ymd, days) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(ymd.trim());
    if (!m) return null;
    const d = new Date(Date.UTC(+m[1], +m[2] - 1, +m[3]));
    if (d.getUTCMonth() !== +m[2] - 1) return null; // e.g. 2026-02-30
    d.setUTCDate(d.getUTCDate() + days);
    return d.toISOString().slice(0, 10);
  }

  const selected = () => client.options[client.selectedIndex];
  const terms = () => Number((selected() && selected().dataset.terms) || NaN);
  const expectedDue = () => (Number.isNaN(terms()) ? null : addDays(issue.value, terms()));

  // The due date follows the terms until it's edited by hand.
  let dueTouched = due.value !== "" && due.value !== expectedDue();
  due.addEventListener("input", () => { dueTouched = due.value.trim() !== ""; });

  function followClient() {
    const opt = selected();
    if (opt && opt.dataset.currency) {
      exponent = Number(opt.dataset.exponent);
      symbol = opt.dataset.symbol;
      document.getElementById("currency-code").textContent = opt.dataset.currency;
    }
    if (!dueTouched) {
      const d = expectedDue();
      if (d) due.value = d;
    }
  }
  client.addEventListener("change", followClient);
  issue.addEventListener("input", followClient);

  // ---------- client → projects and PO # ----------

  // Only the chosen client's projects are offered. The PO # follows the
  // project's default, else the client's, until it's edited by hand.
  const project = form.querySelector("#project_id");
  const po = form.querySelector("#po");
  const expectedPO = () => {
    const p = project && project.options[project.selectedIndex];
    if (p && p.value && p.dataset.po) return p.dataset.po;
    const c = selected();
    return (c && c.dataset.po) || "";
  };
  let poTouched = po && po.value !== expectedPO();
  if (po) po.addEventListener("input", () => { poTouched = true; });

  function filterProjects() {
    if (!project) return;
    [...project.options].forEach(o => {
      if (!o.value) return;
      const mine = o.dataset.client === client.value;
      o.hidden = !mine;
      o.disabled = !mine;
    });
    const cur = project.options[project.selectedIndex];
    if (cur && cur.value && cur.disabled) project.value = "";
  }
  function followDefaults() {
    if (po && !poTouched) po.value = expectedPO();
  }
  // "New project for this client" follows the chosen client.
  const newProject = document.getElementById("new-project");
  const noClient = document.getElementById("new-project-none");
  function followProjectLink() {
    if (!newProject) return;
    const has = client.value !== "";
    newProject.hidden = !has;
    if (noClient) noClient.hidden = has;
    if (has) newProject.href = newProject.href.replace(/\/clients\/\d*\/projects/, "/clients/" + client.value + "/projects");
  }
  client.addEventListener("change", () => { filterProjects(); followDefaults(); followProjectLink(); });
  if (project) project.addEventListener("change", followDefaults);
  filterProjects();

  // ---------- live totals ----------

  const fmt = m => C.formatAmount(m, exponent, symbol);
  const val = (row, name) => row.querySelector(`[name="${name}"]`).value;

  function recalc() {
    const parsed = [];
    let ok = true;
    rows().forEach(row => {
      const out = row.querySelector(".line-amount");
      if (isBlank(row)) { out.textContent = ""; return; }
      const kind = val(row, "line_kind");
      const price = C.parseAmount(val(row, "line_price"), exponent);
      const taxBP = C.parsePercent(val(row, "line_tax"));
      const qtyMilli = kind === "fixed" ? 1000n : C.parseQuantity(val(row, "line_qty"));
      if (price === null || taxBP === null || qtyMilli === null) {
        out.textContent = "";
        ok = false;
        return;
      }
      parsed.push({ row, line: { kind, qtyMilli, price, taxBP } });
    });

    let discount = { kind: "none", value: 0n };
    if (discKind.value === "percent") discount = { kind: "percent", value: C.parsePercent(discValue.value || "0") };
    if (discKind.value === "fixed") discount = { kind: "fixed", value: C.parseAmount(discValue.value || "0", exponent) };
    if (discount.value === null || discount.value < 0n) ok = false;
    discValue.disabled = discKind.value === "none";

    const set = (id, text) => { document.getElementById(id).textContent = text; };
    const taxes = document.getElementById("t-taxes");
    taxes.replaceChildren();
    const discEls = form.querySelectorAll(".t-discount");
    if (!ok) {
      set("t-subtotal", "—");
      set("t-total", "—");
      discEls.forEach(el => { el.hidden = true; });
      return;
    }
    const t = C.calculate(parsed.map(p => p.line), discount);
    parsed.forEach((p, i) => { p.row.querySelector(".line-amount").textContent = fmt(t.lineAmounts[i]); });
    set("t-subtotal", fmt(t.subtotal));
    set("t-discount", "−" + fmt(t.discount));
    discEls.forEach(el => { el.hidden = t.discount === 0n; });
    t.taxGroups.forEach(g => {
      const dt = document.createElement("dt");
      dt.textContent = "Tax " + C.formatPercent(g.rateBP);
      const dd = document.createElement("dd");
      dd.textContent = fmt(g.tax);
      taxes.append(dt, dd);
    });
    set("t-total", fmt(t.total));
  }

  form.addEventListener("input", recalc);
  form.addEventListener("change", e => {
    if (e.target.name === "line_kind") e.target.closest(".line").dataset.kind = e.target.value;
    recalc();
  });

  // ---------- unsaved changes ----------

  // Typing, picking or moving lines marks the form as changed; a form
  // re-shown after a failed save or "Add 5 more rows" starts out changed,
  // because what's on screen was never saved. Saving clears the flag so the
  // submit itself doesn't trigger the warning.
  let dirty = form.hasAttribute("data-unsaved");
  const markDirty = () => { dirty = true; };
  form.addEventListener("input", markDirty);
  form.addEventListener("change", markDirty);
  lines.addEventListener("click", e => { if (e.target.closest("button")) markDirty(); });
  addBtn.addEventListener("click", markDirty);
  form.addEventListener("submit", () => { dirty = false; });
  window.addEventListener("beforeunload", e => {
    if (!dirty) return;
    e.preventDefault();
    e.returnValue = ""; // older browsers need this to show the prompt
  });

  followClient();
  recalc();
})();

// Gmail send checklist (design §6). The server records each step whatever
// happens here; this only ticks the steps off straight away, since step 2
// answers in a new tab and this page wouldn't otherwise know.
(function () {
  "use strict";
  const panel = document.querySelector(".send-panel");
  if (!panel) return;

  function tick(id) {
    const step = document.getElementById(id);
    if (!step) return;
    step.classList.add("done");
    step.querySelector(".step-time").textContent = "just now";
  }

  const pdf = panel.querySelector("#step-pdf a");
  if (pdf) pdf.addEventListener("click", () => tick("step-pdf"));

  // Check the email here before opening Gmail, so a mistake is shown on
  // this page rather than in the new tab. The server checks again; these
  // rules mirror sendCompose (send_handlers.go).
  const compose = document.getElementById("compose-form");
  const maxRecipients = 20, maxURL = 8000;
  const emailRe = /^[^\s@<>(),;:"]+@[^\s@<>(),;:"]+\.[^\s@<>(),;:"]+$/;

  function addresses(text) {
    return text.split(/[,;\n\r]+/).map(s => s.trim()).filter(Boolean).map(s => {
      const m = /<([^>]*)>\s*$/.exec(s); // "Sam <sam@example.com>"
      return m ? m[1].trim() : s;
    });
  }

  function showError(name, message) {
    const el = compose.querySelector(`.field-error[data-for="${name}"]`);
    el.textContent = message || "";
    el.hidden = !message;
    el.closest(".field").classList.toggle("has-error", Boolean(message));
  }

  function check() {
    const val = n => compose.querySelector(`[name="${n}"]`).value;
    const errs = {};
    const to = addresses(val("to")), cc = addresses(val("cc"));
    const badTo = to.find(a => !emailRe.test(a)), badCC = cc.find(a => !emailRe.test(a));
    if (badTo) errs.to = `"${badTo}" isn't a valid email address.`;
    else if (to.length === 0) errs.to = "Add at least one address.";
    if (badCC) errs.cc = `"${badCC}" isn't a valid email address.`;
    if (!errs.to && to.length + cc.length > maxRecipients) errs.to = `Send to at most ${maxRecipients} addresses.`;
    const subject = val("subject").trim();
    if (subject === "") errs.subject = "Add a subject.";
    else if ([...subject].length > 300) errs.subject = "Keep the subject to 300 characters.";
    // Roughly the compose URL's length; the server has the exact check.
    if (!errs.subject && encodeURIComponent(val("to") + val("cc") + subject + val("body")).length + 120 > maxURL) {
      errs.body = "The email is too long to open in Gmail. Shorten the body.";
    }
    ["to", "cc", "subject", "body"].forEach(n => showError(n, errs[n]));
    return Object.keys(errs);
  }

  if (compose) {
    compose.addEventListener("submit", e => {
      const bad = check();
      if (bad.length > 0) {
        e.preventDefault();
        compose.querySelector(`[name="${bad[0]}"]`).focus();
        return;
      }
      tick("step-compose");
    });
  }
})();

// Invoice list filters (PRD D2): apply as soon as they change, so there's
// no Apply button to press. Choices apply at once; the search box and the
// dates wait until typing pauses, and a date only once it's complete.
// The page reloads with the new results, so the box being typed in gets
// its focus back.
(function () {
  "use strict";
  document.documentElement.classList.add("js");
  const form = document.getElementById("invoice-filters");
  if (!form) return;
  const dateRe = /^\d{4}-\d{2}-\d{2}$/;
  let timer = null, last = new URLSearchParams(new FormData(form)).toString();

  function apply(source) {
    clearTimeout(timer);
    const now = new URLSearchParams(new FormData(form)).toString();
    if (now === last) return;
    last = now;
    if (source && source.id) {
      try { sessionStorage.setItem("tinvoice-filter-focus", source.id); } catch (e) { /* private mode */ }
    }
    form.requestSubmit ? form.requestSubmit() : form.submit();
  }

  form.addEventListener("change", e => {
    if (e.target.tagName === "SELECT") apply(e.target);
  });
  form.addEventListener("input", e => {
    const el = e.target;
    if (el.tagName !== "INPUT") return;
    const v = el.value.trim();
    if (el.name !== "q" && v !== "" && !dateRe.test(v)) { clearTimeout(timer); return; }
    clearTimeout(timer);
    timer = setTimeout(() => apply(el), 500);
  });

  // Put the cursor back where it was typing.
  let id = null;
  try { id = sessionStorage.getItem("tinvoice-filter-focus"); sessionStorage.removeItem("tinvoice-filter-focus"); } catch (e) { /* ignore */ }
  const el = id && document.getElementById(id);
  if (el && el.tagName === "INPUT") {
    el.focus();
    const n = el.value.length;
    try { el.setSelectionRange(n, n); } catch (e) { /* search inputs in some browsers */ }
  }
})();

// Unsaved settings (Settings pages). Leaving a page through a link while a
// form marked data-guard has changes asks first: Save (then go on to the
// link), Undo changes (go on without saving), or Keep editing. Closing or
// reloading the tab gets the browser's own prompt. A form re-shown after a
// failed save is marked data-unsaved, since what's on screen was never saved.
(function () {
  "use strict";
  const forms = [...document.querySelectorAll("form[data-guard]")];
  if (forms.length === 0) return;

  const snapshot = form => [...new FormData(form)]
    .filter(([name]) => name !== "next")
    .map(([name, v]) => name + "=" + (typeof v === "string" ? v : v.name + ":" + v.size))
    .join("&");
  const initial = new Map(forms.map(f => [f, snapshot(f)]));
  const changed = f => f.hasAttribute("data-unsaved") || snapshot(f) !== initial.get(f);
  const dirtyForms = () => forms.filter(changed);

  let leaving = false;
  forms.forEach(f => f.addEventListener("submit", () => { leaving = true; }));
  window.addEventListener("beforeunload", e => {
    if (leaving || dirtyForms().length === 0) return;
    e.preventDefault();
    e.returnValue = "";
  });

  // The prompt, built once.
  const dialog = document.createElement("dialog");
  dialog.className = "unsaved-dialog";
  dialog.setAttribute("aria-labelledby", "unsaved-title");
  const title = document.createElement("h2");
  title.id = "unsaved-title";
  title.textContent = "Save your changes?";
  const text = document.createElement("p");
  const buttons = document.createElement("div");
  buttons.className = "actions";
  const button = (label, cls) => {
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = label;
    if (cls) b.className = cls;
    buttons.appendChild(b);
    return b;
  };
  const save = button("Save");
  const undo = button("Undo changes", "secondary");
  const stay = button("Keep editing", "link");
  dialog.append(title, text, buttons);
  document.body.appendChild(dialog);

  let target = null;
  stay.addEventListener("click", () => dialog.close());
  undo.addEventListener("click", () => {
    leaving = true;
    forms.forEach(f => f.reset());
    window.location.href = target;
  });
  save.addEventListener("click", () => {
    const form = dirtyForms()[0];
    let next = form.querySelector('input[name="next"]');
    if (!next) {
      next = document.createElement("input");
      next.type = "hidden";
      next.name = "next";
      form.appendChild(next);
    }
    const u = new URL(target);
    next.value = u.pathname + u.search;
    dialog.close();
    form.requestSubmit ? form.requestSubmit() : form.submit();
  });

  document.addEventListener("click", e => {
    const a = e.target.closest("a[href]");
    if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    if (a.target === "_blank" || a.hasAttribute("download")) return;
    const u = new URL(a.href, window.location.href);
    if (u.origin !== window.location.origin) return;
    if (u.pathname === window.location.pathname && u.search === window.location.search && u.hash) return;
    const dirty = dirtyForms();
    if (dirty.length === 0) return;
    e.preventDefault();
    target = u.href;
    text.textContent = "You've changed " + dirty.map(f => f.dataset.guard).join(" and ") +
      " but haven't saved." + (dirty.length > 1 ? " Save keeps " + dirty[0].dataset.guard + " only." : "");
    dialog.showModal();
    save.focus();
  });
})();
