class _ extends Error {
  code;
  status;
  constructor(e, t, n) {
    super(t), this.name = "ReadError", this.code = e, this.status = n;
  }
}
class h extends Error {
  at;
  constructor(e, t) {
    super(`${e} at ${t}`), this.name = "ExprError", this.at = t;
  }
}
const S = {
  sum: "sum",
  count: "count",
  avg: "avg",
  mean: "avg",
  min: "min",
  max: "max",
  distinct: "distinct"
}, E = /[A-Za-z_][A-Za-z0-9_.]*/y;
function D(r) {
  let e = 0;
  const t = () => {
    for (; r[e] === " " || r[e] === "	"; ) e++;
  }, n = (l) => {
    if (t(), r[e] === '"') {
      const c = r.indexOf('"', e + 1);
      if (c < 0) throw new h("The quote is not closed", e);
      const u = r.slice(e + 1, c);
      if (u === "") throw new h(`Expected ${l}`, e);
      return e = c + 1, u;
    }
    E.lastIndex = e;
    const a = E.exec(r);
    if (!a) throw new h(`Expected ${l}`, e);
    return e += a[0].length, a[0];
  }, s = n("a function name"), i = S[s.toLowerCase()];
  if (!i) throw new h(`Unknown function ${s}`, e - s.length);
  if (t(), r[e] !== "(") throw new h("Expected (", e);
  e++, t();
  const o = { fn: i };
  if (r[e] !== ")" && (o.column = n("a column or )"), t()), r[e] !== ")") throw new h("Expected )", e);
  if (e++, !o.column && i !== "count") throw new h(`${i} needs a column`, e - 2);
  if (t(), e < r.length) {
    const l = n("as");
    if (l.toLowerCase() !== "as") throw new h("Expected as", e - l.length);
    if (o.as = n("a name"), t(), e < r.length) throw new h("Unexpected text", e);
  }
  return o;
}
function W(r) {
  const e = [];
  let t = 0, n = !1, s = 0;
  for (let i = 0; i < r.length; i++) {
    const o = r[i];
    o === '"' ? n = !n : !n && o === "(" ? t++ : !n && o === ")" ? t-- : !n && t === 0 && o === "," && (e.push(r.slice(s, i)), s = i + 1);
  }
  return e.push(r.slice(s)), e.map((i) => i.trim()).filter(Boolean);
}
function O(r) {
  return r.as ?? (r.column ? `${r.fn}_${r.column}` : r.fn);
}
const A = (r) => {
  if (typeof r == "number") return Number.isFinite(r) ? r : null;
  if (typeof r != "string" || r.trim() === "") return null;
  const e = Number(r);
  return Number.isFinite(e) ? e : null;
};
class F {
  rows = 0;
  nonNull = 0;
  sum = 0;
  numeric = 0;
  min = null;
  max = null;
  minRaw = null;
  maxRaw = null;
  seen = /* @__PURE__ */ new Set();
  add(e) {
    if (this.rows++, e == null) return;
    this.nonNull++, this.seen.add(e);
    const t = A(e);
    t !== null && (this.numeric++, this.sum += t, (this.min === null || t < this.min) && (this.min = t), (this.max === null || t > this.max) && (this.max = t)), (this.minRaw === null || e < this.minRaw) && (this.minRaw = e), (this.maxRaw === null || e > this.maxRaw) && (this.maxRaw = e);
  }
  result(e, t) {
    switch (e) {
      case "count":
        return t ? this.nonNull : this.rows;
      case "distinct":
        return this.seen.size;
      case "sum":
        return this.sum;
      case "avg":
        return this.numeric ? this.sum / this.numeric : null;
      case "min":
        return this.numeric === this.nonNull ? this.min : this.minRaw;
      default:
        return this.numeric === this.nonNull ? this.max : this.maxRaw;
    }
  }
}
function M(r, e) {
  const t = e.groupBy ?? [], n = e.aggregates ?? [], s = /* @__PURE__ */ new Map(), i = (o) => {
    const l = {};
    for (const a of t) l[a] = o?.[a] ?? null;
    return { keys: l, cells: n.map(() => new F()) };
  };
  for (const o of r) {
    const l = JSON.stringify(t.map((c) => o[c] ?? null));
    let a = s.get(l);
    a || (a = i(o), s.set(l, a)), n.forEach((c, u) => {
      a.cells[u]?.add(c.column ? o[c.column] : 1);
    });
  }
  return s.size === 0 && t.length === 0 && s.set("", i(void 0)), [...s.values()].map((o) => {
    const l = { ...o.keys };
    return n.forEach((a, c) => {
      l[O(a)] = o.cells[c].result(a.fn, a.column);
    }), l;
  });
}
const C = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})\.(\d+)(Z|[+-]\d{2}:\d{2})$/;
function L(r) {
  if (typeof r == "number") return Number.isFinite(r) ? r * 1e3 : null;
  if (typeof r != "string") return null;
  const e = C.exec(r);
  if (e) {
    const n = Date.parse(`${e[1]}.${e[2].slice(0, 3).padEnd(3, "0")}${e[3]}`), s = Number(e[2].padEnd(6, "0").slice(3, 6));
    return Number.isNaN(n) ? null : n * 1e3 + s;
  }
  const t = Date.parse(r);
  return Number.isNaN(t) ? null : t * 1e3;
}
const I = /^(int64|float64|decimal\(\d+,\s*\d+\))$/;
class $ {
  constructor(e) {
    this.columns = e;
    for (const t of e) this.#e.set(t.name, t.type);
  }
  columns;
  #e = /* @__PURE__ */ new Map();
  has(e) {
    return this.#e.has(e);
  }
  type(e) {
    return this.#e.get(e);
  }
  /** A comparable key of a value, or null for null or a value that does not fit the type. */
  key(e, t) {
    if (t == null) return null;
    const n = this.#e.get(e);
    if (n === "date" || n === "timestamp") return L(t);
    if (n === "bool") return typeof t == "boolean" ? Number(t) : t === "true" ? 1 : 0;
    if (n === "string") return String(t);
    if (n === void 0 || I.test(n)) {
      if (typeof t == "number") return t;
      if (typeof t == "boolean") return Number(t);
      const s = t.trim() === "" ? Number.NaN : Number(t);
      return Number.isNaN(s) ? t : s;
    }
    return String(t);
  }
  /** Orders two values of a column. A null sorts last. */
  compare(e, t, n) {
    const s = this.key(e, t), i = this.key(e, n);
    return s === null || i === null ? s === i ? 0 : s === null ? 1 : -1 : typeof s == typeof i ? s < i ? -1 : s > i ? 1 : 0 : typeof s == "number" ? -1 : 1;
  }
  /** True when the value of the column meets the condition. */
  meets(e, t, n) {
    return Array.isArray(n) ? n.some((s) => this.meets(e, t, s)) : n !== null && typeof n == "object" ? !(this.key(e, t) === null || n.gte !== void 0 && n.gte !== null && this.compare(e, t, n.gte) < 0 || n.lt !== void 0 && n.lt !== null && this.compare(e, t, n.lt) >= 0) : n === null ? t == null : this.key(e, t) !== null && this.compare(e, t, n) === 0;
  }
  /** True when the row meets every condition. */
  matches(e, t) {
    if (!t) return !0;
    for (const [n, s] of Object.entries(t))
      if (!this.meets(n, e[n], s)) return !1;
    return !0;
  }
}
function P(r, e) {
  const t = new Set(Object.keys(r.where ?? {}));
  if (!!r.aggregates?.length || !!r.groupBy?.length) {
    for (const s of r.groupBy ?? []) t.add(s);
    for (const s of r.aggregates ?? []) s.column && t.add(s.column);
  } else {
    for (const s of r.columns ?? e) t.add(s);
    for (const s of r.orderBy ?? []) t.add(s.replace(/^-/, ""));
  }
  return [...t];
}
function T(r, e) {
  const t = (n) => e.type(n) ?? "string";
  if (r.aggregates?.length || r.groupBy?.length) {
    const n = (r.groupBy ?? []).map((s) => ({ name: s, type: t(s) }));
    for (const s of r.aggregates ?? []) {
      const i = s.fn === "count" || s.fn === "distinct" ? "int64" : s.fn === "min" || s.fn === "max" ? t(s.column ?? "") : "float64";
      n.push({ name: O(s), type: i });
    }
    return n;
  }
  return (r.columns ?? e.columns.map((n) => n.name)).map((n) => ({
    name: n,
    type: t(n)
  }));
}
function U(r, e, t) {
  let n = e.where ? r.filter((l) => t.matches(l, e.where)) : r;
  const s = !!e.aggregates?.length || !!e.groupBy?.length;
  if (s && (n = M(n, e)), e.orderBy?.length) {
    const l = e.orderBy.map((a) => ({
      name: a.replace(/^-/, ""),
      sign: a.startsWith("-") ? -1 : 1
    }));
    n = [...n].sort((a, c) => {
      for (const u of l) {
        const b = +(t.key(u.name, a[u.name]) === null) - +(t.key(u.name, c[u.name]) === null);
        if (b !== 0) return b;
        const N = t.compare(u.name, a[u.name], c[u.name]);
        if (N !== 0) return N * u.sign;
      }
      return 0;
    });
  }
  const i = n.length;
  (e.offset || e.limit !== void 0) && (n = n.slice(e.offset ?? 0, e.limit === void 0 ? void 0 : (e.offset ?? 0) + e.limit));
  const o = e.columns;
  return !s && o && (n = n.map((l) => Object.fromEntries(o.map((a) => [a, l[a] ?? null])))), { rows: n, total: i };
}
const f = (r) => r !== null && typeof r == "object" && !Array.isArray(r);
function m(r, e) {
  const t = { ...r };
  for (const [n, s] of Object.entries(e ?? {})) {
    const i = t[n];
    t[n] = i === void 0 ? s : z(n, i, s);
  }
  return t;
}
const p = new $([]), w = (r) => Array.isArray(r) ? r : [r], k = (r) => r.length === 1 ? r[0] : r;
function z(r, e, t) {
  if (f(e) && f(t)) {
    const n = {}, s = [e.gte, t.gte].filter((o) => o != null), i = [e.lt, t.lt].filter((o) => o != null);
    return s.length && (n.gte = s.reduce((o, l) => p.compare(r, o, l) >= 0 ? o : l)), i.length && (n.lt = i.reduce((o, l) => p.compare(r, o, l) <= 0 ? o : l)), n;
  }
  if (f(e) || f(t)) {
    const [n, s] = f(e) ? [e, t] : [t, e];
    return k(w(s).filter((i) => p.meets(r, i, n)));
  }
  return k(w(e).filter((n) => w(t).some((s) => n === s)));
}
function y(r) {
  return JSON.stringify(
    r,
    (e, t) => t && typeof t == "object" && !Array.isArray(t) ? Object.fromEntries(Object.entries(t).sort(([n], [s]) => n < s ? -1 : 1)) : t
  );
}
function j(r, e) {
  let t = {};
  for (const [n, s] of r)
    n !== e && (t = m(t, { [s.column]: s.value }));
  return t;
}
class B extends EventTarget {
  owned = /* @__PURE__ */ new Map();
  setFilter(e, t) {
    const n = this.owned.get(e);
    (t === null ? !n : n && y(n) === y(t)) || (t === null ? this.owned.delete(e) : this.owned.set(e, t), this.onFilter(), this.dispatchEvent(new Event("change")));
  }
  filters() {
    return [...this.owned.values()];
  }
  onFilter() {
  }
}
class x extends B {
  constructor(e, t, n = e) {
    super(), this.name = e, this.reader = t, this.ds = n;
  }
  name;
  reader;
  ds;
  #e = /* @__PURE__ */ new Map();
  #t = -1;
  index() {
    return this.reader.index(this.ds);
  }
  query(e = {}, t) {
    const n = { ...e, where: m(e.where, j(this.owned, t)) };
    Object.keys(n.where).length === 0 && delete n.where;
    const s = y(n);
    let i = this.#e.get(s);
    return i || (i = this.reader.read(this.ds, n), this.#e.set(s, i), i.catch(() => this.#e.delete(s))), i;
  }
  /** Drops what the store holds. The elements read again. A known version changes nothing. */
  invalidate(e) {
    if (e !== void 0) {
      if (e === this.#t) return;
      this.#t = e;
    }
    this.#e.clear(), this.reader.forget?.(this.ds), this.dispatchEvent(new Event("change"));
  }
}
class Q extends B {
  constructor(e) {
    super(), this.name = e;
  }
  name;
  #e = /* @__PURE__ */ new Map();
  #t = () => this.reset();
  #n = null;
  #s = {};
  #r;
  /** Sets what the store runs. `sql` replaces the query of the parent. It sends `change`. */
  configure(e, t, n) {
    this.#n?.removeEventListener("change", this.#t), this.#n = e, this.#s = t, this.#r = n, e?.addEventListener("change", this.#t), this.reset();
  }
  /** Reads the base result again. It follows a change of the dataset or of the SQL. */
  reset() {
    this.#e.clear(), this.dispatchEvent(new Event("change"));
  }
  onFilter() {
    this.#e.clear();
  }
  // A base query with a group, a limit or an offset has to run first.
  #i() {
    const e = this.#s;
    return !this.#r && !e.aggregates?.length && !e.groupBy?.length && e.limit === void 0 && !e.offset;
  }
  async query(e = {}, t) {
    const n = m(e.where, j(this.owned, t)), s = { ...e, where: Object.keys(n).length ? n : void 0 }, i = this.#n;
    if (this.#i() && i) {
      const u = this.#s;
      return i.query({
        ...u,
        ...s,
        where: m(u.where, s.where),
        columns: s.columns ?? u.columns,
        orderBy: s.orderBy ?? u.orderBy
      });
    }
    const o = await this.#o(), l = new $(o.columns), { rows: a, total: c } = U(o.rows, s, l);
    return { ...o, columns: T(s, l), rows: a, total: c };
  }
  #o() {
    let e = this.#e.get("base");
    return e || (this.#r ? e = this.#r() : this.#n ? e = this.#n.query(this.#s) : e = Promise.reject(new Error("The query has no dataset")), this.#e.set("base", e), e.catch(() => this.#e.delete("base"))), e;
  }
}
class R {
  constructor(e) {
    this.base = e;
  }
  base;
  #e = null;
  #t() {
    return this.#e ??= import("./hyparquet-DrVD8AnA.js").then((e) => new e.HyparquetReader(this.base)), this.#e;
  }
  async index(e) {
    return (await this.#t()).index(e);
  }
  async read(e, t) {
    return (await this.#t()).read(e, t);
  }
  forget(e) {
    this.#t().then((t) => t.forget?.(e));
  }
}
const d = /* @__PURE__ */ new WeakMap();
class g {
  constructor(e, t = new R(new URL("data/", e.baseURI))) {
    this.reader = t, this.#t = e;
  }
  reader;
  #e = /* @__PURE__ */ new Map();
  #t;
  #n = null;
  /** The registry of a document. The first call makes it. */
  static of(e = document) {
    let t = d.get(e);
    return t || (t = new g(e), d.set(e, t)), t.#s(), t;
  }
  /** Replaces the registry of a document, for example with a reader of a test. */
  static install(e, t) {
    const n = d.get(e);
    n && n.#n?.();
    const s = new g(e, t);
    return d.set(e, s), s;
  }
  // A data.changed event of the host drops the store of the dataset.
  #s() {
    this.#n || (this.#n = this.#t.defaultView?.trebi?.onDatasetChanged?.(
      (e) => this.invalidate(e.dataset, e.version)
    ) ?? null);
  }
  /** The store of a dataset. `src` is its path when it is not data/<name>. The first call decides. */
  store(e, t) {
    let n = this.#e.get(e);
    if (!n) {
      const s = t?.replace(/\/+$/, "");
      if (s && s !== `data/${e}`) {
        const i = s.lastIndexOf("/") + 1, o = new URL(s.slice(0, i), this.#t.baseURI);
        n = new x(e, new R(o), s.slice(i));
      } else
        n = new x(e, this.reader);
      this.#e.set(e, n);
    }
    return n;
  }
  invalidate(e, t) {
    this.reader.forget?.(e), this.#e.get(e)?.invalidate(t);
  }
  /** The reads of the data capability. They go to the same reader as the elements. */
  get data() {
    return {
      index: (e) => this.reader.index(e),
      rows: (e, t) => this.reader.read(e, t)
    };
  }
}
const Z = /* @__PURE__ */ Object.freeze(/* @__PURE__ */ Object.defineProperty({
  __proto__: null,
  DataRegistry: g
}, Symbol.toStringTag, { value: "Module" }));
export {
  g as D,
  h as E,
  Q,
  _ as R,
  $ as S,
  O as a,
  M as b,
  P as c,
  U as d,
  T as o,
  D as p,
  Z as r,
  W as s,
  L as t
};
