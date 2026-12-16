// Runs in CI with `node --test internal/web/jstest/` (Node is a CI-only
// tool; nothing here ships). Checks the browser's live totals against the
// same fixtures as the Go calculator.
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const calc = require("../static/calc.js");

const fixtures = JSON.parse(fs.readFileSync(
  path.join(__dirname, "../../invoice/testdata/calc_fixtures.json"), "utf8"));

test("fixtures loaded", () => assert.ok(fixtures.cases.length >= 10));

for (const c of fixtures.cases) {
  test(c.name, () => {
    const lines = c.lines.map(l => {
      const price = calc.parseAmount(l.price, c.exponent);
      const taxBP = calc.parsePercent(l.tax);
      assert.notEqual(price, null, `price ${l.price}`);
      assert.notEqual(taxBP, null, `tax ${l.tax}`);
      if (l.kind === "fixed") return { kind: "fixed", qtyMilli: 1000n, price, taxBP };
      const qtyMilli = calc.parseQuantity(l.qty);
      assert.notEqual(qtyMilli, null, `qty ${l.qty}`);
      return { kind: "rate", qtyMilli, price, taxBP };
    });
    let value = 0n;
    if (c.discount.kind === "percent") value = calc.parsePercent(c.discount.value);
    if (c.discount.kind === "fixed") value = calc.parseAmount(c.discount.value, c.exponent);
    const got = calc.calculate(lines, { kind: c.discount.kind, value });
    const num = x => Number(x);
    assert.deepEqual({
      lineAmounts: got.lineAmounts.map(num),
      subtotal: num(got.subtotal),
      discount: num(got.discount),
      taxGroups: got.taxGroups.map(g => [num(g.rateBP), num(g.tax)]),
      tax: num(got.tax),
      total: num(got.total),
    }, c.want);
  });
}

test("parsing matches the server's rules", () => {
  assert.equal(calc.parseAmount("$1,234.50", 2), 123450n);
  assert.equal(calc.parseAmount("-$25", 2), -2500n);
  assert.equal(calc.parseAmount(".5", 2), 50n);
  assert.equal(calc.parseAmount("1.234", 2), null);
  assert.equal(calc.parseAmount("abc", 2), null);
  assert.equal(calc.parseAmount("1.2.3", 2), null);
  assert.equal(calc.parseAmount("1200.5", 0), null);
  assert.equal(calc.parseQuantity("7.5"), 7500n);
  assert.equal(calc.parseQuantity("1.2345"), null);
  assert.equal(calc.parsePercent("13.5%"), 1350n);
  assert.equal(calc.parsePercent("100.01"), null);
  assert.equal(calc.parsePercent(""), 0n);
});

test("formatting matches money.Format", () => {
  assert.equal(calc.formatAmount(500580n, 2, "$"), "$5,005.80");
  assert.equal(calc.formatAmount(5n, 2, "$"), "$0.05");
  assert.equal(calc.formatAmount(-2500n, 2, "$"), "-$25.00");
  assert.equal(calc.formatAmount(100000000n, 2, "$"), "$1,000,000.00");
  assert.equal(calc.formatAmount(1200n, 0, "¥"), "¥1,200");
  assert.equal(calc.formatAmount(123450n, 2, "CHF "), "CHF 1,234.50");
  assert.equal(calc.formatPercent(1300n), "13%");
  assert.equal(calc.formatPercent(825n), "8.25%");
  assert.equal(calc.formatPercent(1350n), "13.5%");
});

test("rounding half away from zero", () => {
  assert.equal(calc.mulDivRound(2125n, 8500n, 1000n), 18063n);
  assert.equal(calc.mulDivRound(-2125n, 8500n, 1000n), -18063n);
  assert.equal(calc.mulDivRound(1n, 1n, 3n), 0n);
  assert.equal(calc.mulDivRound(2n, 1n, 3n), 1n);
});
