// tinvoice live totals: a port of internal/money and invoice.Calculate.
// It must give exactly the server's figures; both are tested against
// internal/invoice/testdata/calc_fixtures.json. BigInt keeps it exact.
// The server's numbers are always the ones stored; this is a preview.
(function (root) {
  "use strict";

  const TEN = 10n;

  function pow10(n) { return TEN ** BigInt(n); }

  // a×b÷d rounded half away from zero.
  function mulDivRound(a, b, d) {
    let num = a * b;
    let den = d;
    const neg = (num < 0n) !== (den < 0n);
    if (num < 0n) num = -num;
    if (den < 0n) den = -den;
    let q = num / den;
    const r = num % den;
    if (2n * r >= den) q += 1n;
    return neg ? -q : q;
  }

  // Floor division (rounds toward −∞), with a non-negative remainder.
  function divMod(a, b) {
    let q = a / b;
    let r = a % b;
    if (r !== 0n && (r < 0n) !== (b < 0n)) { q -= 1n; r += b; }
    return [q, r];
  }

  // Reads an unsigned decimal with at most `places` decimals, ignoring
  // thousands commas, as an integer scaled by 10^places. null if invalid.
  function parseFixed(s, places) {
    if (s === "") return null;
    let [intPart, frac] = s.split(".", 2);
    const hasDot = s.includes(".");
    if (s.split(".").length > 2) return null;
    intPart = intPart.replace(/,/g, "");
    if (intPart === "") intPart = "0";
    frac = frac || "";
    if (!/^\d+$/.test(intPart) || (hasDot && !/^\d+$/.test(frac))) return null;
    if (frac.length > places) return null;
    return BigInt(intPart + frac.padEnd(places, "0"));
  }

  function stripSign(s) {
    s = s.trim();
    if (s.startsWith("-")) return [true, s.slice(1).trim()];
    return [false, s];
  }

  // "1,234.50", "$1,234.50", "-25", "¥1,200" → minor units, or null.
  function parseAmount(s, exponent) {
    let [neg, rest] = stripSign(String(s));
    rest = rest.replace(/^[^\d.,-]+/, "").trim(); // a currency symbol or code
    if (rest.startsWith("-") && !neg) [neg, rest] = [true, rest.slice(1).trim()];
    const n = parseFixed(rest, exponent);
    if (n === null) return null;
    return neg ? -n : n;
  }

  // "7.5" → 7500n thousandths, or null.
  function parseQuantity(s) {
    const [neg, rest] = stripSign(String(s));
    const n = parseFixed(rest, 3);
    if (n === null) return null;
    return neg ? -n : n;
  }

  // "13", "13.5%" → basis points; "" → 0n; null if invalid or over 100%.
  function parsePercent(s) {
    const t = String(s).trim().replace(/%$/, "").trim();
    if (t === "") return 0n;
    const n = parseFixed(t, 2);
    if (n === null || n > 10000n) return null;
    return n;
  }

  // lines: [{kind, qtyMilli, price, taxBP}] (BigInt); discount: {kind, value}.
  function calculate(lines, discount) {
    const amounts = lines.map(l =>
      mulDivRound(l.kind === "fixed" ? 1000n : l.qtyMilli, l.price, 1000n));
    const subtotal = amounts.reduce((a, b) => a + b, 0n);

    let disc = 0n;
    if (subtotal > 0n) {
      if (discount.kind === "percent") disc = mulDivRound(subtotal, discount.value, 10000n);
      else if (discount.kind === "fixed") disc = discount.value < subtotal ? discount.value : subtotal;
    }

    const shares = amounts.map(() => 0n);
    if (disc !== 0n && subtotal > 0n) {
      const rems = [];
      let allotted = 0n;
      amounts.forEach((a, i) => {
        const [q, r] = divMod(a * disc, subtotal);
        shares[i] = q;
        allotted += q;
        rems.push({ i, r });
      });
      rems.sort((x, y) => (x.r > y.r ? -1 : x.r < y.r ? 1 : x.i - y.i));
      for (let k = 0; allotted < disc; k++) {
        shares[rems[k % rems.length].i] += 1n;
        allotted += 1n;
      }
    }

    const bases = new Map();
    lines.forEach((l, i) => {
      bases.set(l.taxBP, (bases.get(l.taxBP) || 0n) + amounts[i] - shares[i]);
    });
    const taxGroups = [...bases.keys()]
      .filter(r => r > 0n)
      .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
      .map(r => ({ rateBP: r, base: bases.get(r), tax: mulDivRound(bases.get(r), r, 10000n) }));
    const tax = taxGroups.reduce((a, g) => a + g.tax, 0n);
    return { lineAmounts: amounts, subtotal, discount: disc, taxGroups, tax, total: subtotal - disc + tax };
  }

  // Minor units → "$1,234.50" / "-$25.00", like money.Format.
  function formatAmount(m, exponent, symbol) {
    const neg = m < 0n;
    let s = (neg ? -m : m).toString();
    let frac = "";
    if (exponent > 0) {
      s = s.padStart(exponent + 1, "0");
      frac = "." + s.slice(-exponent);
      s = s.slice(0, -exponent);
    }
    s = s.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
    return (neg ? "-" : "") + symbol + s + frac;
  }

  // Basis points → "13%", "8.25%".
  function formatPercent(bp) {
    const s = (bp / 100n).toString();
    const frac = (bp % 100n).toString().padStart(2, "0").replace(/0+$/, "");
    return s + (frac ? "." + frac : "") + "%";
  }

  const api = { mulDivRound, parseAmount, parseQuantity, parsePercent, calculate, formatAmount, formatPercent, pow10 };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.tinvoiceCalc = api;
})(typeof globalThis !== "undefined" ? globalThis : this);
