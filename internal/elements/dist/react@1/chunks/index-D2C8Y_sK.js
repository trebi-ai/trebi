import { r as l } from "./index-C_rwqks3.js";
import { c as Z } from "./index-sLkLg841.js";
import { u as q, c as W } from "./index-BSvZTj9C.js";
import { j as O } from "./jsx-runtime-CaKQgS7K.js";
import { u as oe } from "./index-Oktrhk6z.js";
var re = Object.defineProperty, f = (r, e) => re(r, "name", { value: e, configurable: !0 });
// @__NO_SIDE_EFFECTS__
function se(r) {
  const e = r + "CollectionProvider", [t, o] = Z(e), [n, s] = t(
    e,
    { collectionRef: { current: null }, itemMap: /* @__PURE__ */ new Map() }
  ), i = /* @__PURE__ */ f((R) => {
    const { scope: m, children: v } = R, C = l.useRef(null), y = l.useRef(/* @__PURE__ */ new Map()).current;
    return /* @__PURE__ */ O.jsx(n, { scope: m, itemMap: y, collectionRef: C, children: v });
  }, "CollectionProvider");
  i.displayName = e;
  const h = r + "CollectionSlot", D = W(h), M = l.forwardRef(
    (R, m) => {
      const { scope: v, children: C } = R, y = s(h, v), I = q(m, y.collectionRef);
      return /* @__PURE__ */ O.jsx(D, { ref: I, children: C });
    }
  );
  M.displayName = h;
  const p = r + "CollectionItemSlot", S = "data-radix-collection-item", $ = W(p), k = l.forwardRef(
    (R, m) => {
      const { scope: v, children: C, ...y } = R, I = l.useRef(null), H = q(m, I), u = s(p, v);
      return l.useEffect(() => (u.itemMap.set(I, { ref: I, ...y }), () => {
        u.itemMap.delete(I);
      })), /* @__PURE__ */ O.jsx($, { [S]: "", ref: H, children: C });
    }
  );
  k.displayName = p;
  function T(R) {
    const m = s(r + "CollectionConsumer", R);
    return l.useCallback(() => {
      const C = m.collectionRef.current;
      if (!C) return [];
      const y = Array.from(C.querySelectorAll(`[${S}]`));
      return Array.from(m.itemMap.values()).sort(
        (u, a) => y.indexOf(u.ref.current) - y.indexOf(a.ref.current)
      );
    }, [m.collectionRef, m.itemMap]);
  }
  return f(T, "useCollection"), [
    { Provider: i, Slot: M, ItemSlot: k },
    T,
    o
  ];
}
f(se, "createCollection");
var Y = /* @__PURE__ */ new WeakMap(), B = class A extends Map {
  static {
    f(this, "OrderedDict");
  }
  #e;
  constructor(e) {
    super(e), this.#e = [...super.keys()], Y.set(this, !0);
  }
  set(e, t) {
    return Y.get(this) && !this.has(e) && this.#e.push(e), super.set(e, t), this;
  }
  /**
   * Sets a key-value pair so that it ends up at the given index.
   * - Existing keys are moved
   * - Negative indices count from the end of the resulting dictionary, so
   *   inserting at -1 makes the item the last one, -2 the second to last, etc.
   * - Out-of-range indices are clamped
   */
  insert(e, t, o) {
    const n = this.has(t), s = n ? this.size : this.size + 1, i = X(e), h = i >= 0 ? Math.min(i, s - 1) : Math.max(s + i, 0);
    if (n ? this.#e.indexOf(t) === h : h === this.size)
      return this.set(t, o), this;
    const D = this.#e.filter((p) => p !== t);
    D.splice(h, 0, t);
    const M = D.map((p) => [
      p,
      p === t ? o : this.get(p)
    ]);
    this.clear();
    for (const [p, S] of M)
      this.set(p, S);
    return this;
  }
  with(e, t, o) {
    const n = new A(this);
    return n.insert(e, t, o), n;
  }
  before(e) {
    const t = this.#e.indexOf(e) - 1;
    if (!(t < 0))
      return this.entryAt(t);
  }
  /**
   * Sets a new key-value pair at the position before the given key.
   */
  setBefore(e, t, o) {
    const n = this.#e.indexOf(e);
    if (n === -1)
      return this;
    const s = this.#e.indexOf(t), i = s !== -1 && s < n ? n - 1 : n;
    return this.insert(i, t, o);
  }
  after(e) {
    let t = this.#e.indexOf(e);
    if (t = t === -1 || t === this.size - 1 ? -1 : t + 1, t !== -1)
      return this.entryAt(t);
  }
  /**
   * Sets a new key-value pair at the position after the given key.
   */
  setAfter(e, t, o) {
    const n = this.#e.indexOf(e);
    if (n === -1)
      return this;
    const s = this.#e.indexOf(t), i = s !== -1 && s <= n ? n : n + 1;
    return this.insert(i, t, o);
  }
  first() {
    return this.entryAt(0);
  }
  last() {
    return this.entryAt(-1);
  }
  clear() {
    return this.#e = [], super.clear();
  }
  delete(e) {
    const t = super.delete(e);
    return t && this.#e.splice(this.#e.indexOf(e), 1), t;
  }
  deleteAt(e) {
    const t = this.keyAt(e);
    return t !== void 0 ? this.delete(t) : !1;
  }
  at(e) {
    const t = G(this.#e, e);
    if (t !== void 0)
      return this.get(t);
  }
  entryAt(e) {
    const t = G(this.#e, e);
    if (t !== void 0)
      return [t, this.get(t)];
  }
  indexOf(e) {
    return this.#e.indexOf(e);
  }
  keyAt(e) {
    return G(this.#e, e);
  }
  from(e, t) {
    const o = this.indexOf(e);
    if (o === -1)
      return;
    let n = o + t;
    return n < 0 && (n = 0), n >= this.size && (n = this.size - 1), this.at(n);
  }
  keyFrom(e, t) {
    const o = this.indexOf(e);
    if (o === -1)
      return;
    let n = o + t;
    return n < 0 && (n = 0), n >= this.size && (n = this.size - 1), this.keyAt(n);
  }
  find(e, t) {
    let o = 0;
    for (const n of this) {
      if (Reflect.apply(e, t, [n, o, this]))
        return n;
      o++;
    }
  }
  findIndex(e, t) {
    let o = 0;
    for (const n of this) {
      if (Reflect.apply(e, t, [n, o, this]))
        return o;
      o++;
    }
    return -1;
  }
  filter(e, t) {
    const o = [];
    let n = 0;
    for (const s of this)
      Reflect.apply(e, t, [s, n, this]) && o.push(s), n++;
    return new A(o);
  }
  map(e, t) {
    const o = [];
    let n = 0;
    for (const s of this)
      o.push([s[0], Reflect.apply(e, t, [s, n, this])]), n++;
    return new A(o);
  }
  reduce(...e) {
    const [t, o] = e, n = e.length > 1;
    if (!n && this.size === 0)
      throw new TypeError("Reduce of empty OrderedDict with no initial value");
    let s = 0, i = o;
    for (const h of this)
      s === 0 && !n ? i = h : i = Reflect.apply(t, this, [i, h, s, this]), s++;
    return i;
  }
  reduceRight(...e) {
    const [t, o] = e, n = e.length > 1;
    if (!n && this.size === 0)
      throw new TypeError("Reduce of empty OrderedDict with no initial value");
    let s = o;
    for (let i = this.size - 1; i >= 0; i--) {
      const h = this.entryAt(i);
      i === this.size - 1 && !n ? s = h : s = Reflect.apply(t, this, [s, h, i, this]);
    }
    return s;
  }
  /**
   * Sorts the dictionary in place. This method mutates the dictionary and
   * returns a reference to the same object
   *
   * @param compareFn Function used to determine the order of the elements. It
   * is expected to return a negative value if the first argument is less than
   * the second argument, zero if they're equal, and a positive value otherwise.
   */
  sort(e) {
    if (typeof e != "function")
      throw new TypeError("OrderedDict.sort requires a compare function");
    const t = [...this.entries()].sort(e);
    this.clear();
    for (const [o, n] of t)
      this.set(o, n);
    return this;
  }
  /**
   * Returns a copy of the dictionary with its elements sorted.
   *
   * @param compareFn Function used to determine the order of the elements. It
   * is expected to return a negative value if the first argument is less than
   * the second argument, zero if they're equal, and a positive value otherwise.
   */
  toSorted(e) {
    if (typeof e != "function")
      throw new TypeError("OrderedDict.toSorted requires a compare function");
    const t = [...this.entries()].sort(e);
    return new A(t);
  }
  toReversed() {
    const e = new A();
    for (let t = this.size - 1; t >= 0; t--) {
      const o = this.keyAt(t), n = this.get(o);
      e.set(o, n);
    }
    return e;
  }
  toSpliced(...e) {
    const t = [...this.entries()];
    return t.splice(...e), new A(t);
  }
  slice(e, t) {
    const o = new A();
    for (const n of this.#e.slice(e, t))
      o.set(n, this.get(n));
    return o;
  }
  every(e, t) {
    let o = 0;
    for (const n of this) {
      if (!Reflect.apply(e, t, [n, o, this]))
        return !1;
      o++;
    }
    return !0;
  }
  some(e, t) {
    let o = 0;
    for (const n of this) {
      if (Reflect.apply(e, t, [n, o, this]))
        return !0;
      o++;
    }
    return !1;
  }
};
function G(r, e) {
  if ("at" in Array.prototype)
    return Array.prototype.at.call(r, e);
  const t = F(r, e);
  return t === -1 ? void 0 : r[t];
}
f(G, "at");
function F(r, e) {
  const t = r.length, o = X(e), n = o >= 0 ? o : t + o;
  return n < 0 || n >= t ? -1 : n;
}
f(F, "toSafeIndex");
function X(r) {
  return r !== r || r === 0 ? 0 : Math.trunc(r);
}
f(X, "toSafeInteger");
// @__NO_SIDE_EFFECTS__
function ie(r) {
  const e = r + "CollectionProvider", [t, o] = Z(e), [n, s] = t(e);
  n.displayName = r + "CollectionStableContextProvider";
  const [i, h] = t(e);
  i.displayName = r + "CollectionStatefulContextProvider";
  const D = /* @__PURE__ */ f(({ state: u, ...a }) => u ? /* @__PURE__ */ O.jsx(p, { ...a, state: u }) : /* @__PURE__ */ O.jsx(M, { ...a }), "CollectionProvider");
  D.displayName = e;
  const M = /* @__PURE__ */ f((u) => {
    const a = C();
    return /* @__PURE__ */ O.jsx(p, { ...u, state: a });
  }, "CollectionInit");
  M.displayName = r + "CollectionInit";
  const p = /* @__PURE__ */ f((u) => {
    const { scope: a, children: b, state: z } = u, E = l.useRef(null), [x, J] = l.useState(
      null
    ), L = q(E, J), [_, g] = z, N = l.useRef(
      new B()
    ), Q = l.useCallback(() => {
      const P = N.current;
      return te(P) || P.sort(U), P;
    }, []);
    return l.useEffect(() => {
      if (!x)
        return;
      const P = ne(() => {
        g((w) => {
          const c = w.toSorted(U);
          return c.some(([j], V) => w.keyAt(V) !== j) ? c : w;
        });
      });
      return P.observe(x, {
        childList: !0,
        subtree: !0
      }), () => {
        P.disconnect();
      };
    }, [x, g]), /* @__PURE__ */ O.jsx(
      n,
      {
        scope: a,
        collectionElementRef: L,
        collectionElementRefObject: E,
        getCollection: Q,
        setCollection: g,
        registryRef: N,
        children: /* @__PURE__ */ O.jsx(
          i,
          {
            scope: a,
            collectionElement: x,
            collection: _,
            children: b
          }
        )
      }
    );
  }, "CollectionProviderImpl");
  p.displayName = r + "CollectionProviderImpl";
  const S = r + "CollectionSlot", $ = W(S), k = l.forwardRef(
    (u, a) => {
      const { scope: b, children: z } = u, E = s(S, b), x = q(a, E.collectionElementRef);
      return /* @__PURE__ */ O.jsx($, { ref: x, children: z });
    }
  );
  k.displayName = S;
  const T = r + "CollectionItemSlot", R = "data-radix-collection-item", m = W(T), v = l.forwardRef(
    (u, a) => {
      const { scope: b, children: z, ...E } = u, x = l.useRef(null), J = s(T, b), { setCollection: L, registryRef: _ } = J, g = l.useRef(E);
      K(g.current, E) || (g.current = E);
      const N = g.current, Q = l.useCallback(
        (c) => {
          const d = _.current;
          c ? d.set(c, {
            ...g.current,
            element: c
          }) : x.current && d.delete(x.current);
        },
        [_]
      ), P = q(a, Q, x);
      oe(() => {
        const c = x.current, d = _.current;
        c && d.has(c) && d.set(c, { ...N, element: c });
      }, [N, _]);
      const w = l.useRef(null);
      return l.useEffect(() => {
        const c = x.current, d = w.current;
        (d?.element ?? null) === c && (!c || d?.itemData === N) || (w.current = c ? { element: c, itemData: N } : null, L((j) => {
          const V = new B(j);
          return d && d.element !== c && V.delete(d.element), c && V.set(c, { ...N, element: c }), V.sort(U);
        }));
      }), l.useEffect(() => () => {
        const c = w.current;
        w.current = null, c && L((d) => {
          if (!d.has(c.element))
            return d;
          const j = new B(d);
          return j.delete(c.element), j;
        });
      }, [L]), /* @__PURE__ */ O.jsx(m, { [R]: "", ref: P, children: z });
    }
  );
  v.displayName = T;
  function C() {
    return l.useState(new B());
  }
  f(C, "useInitCollection");
  function y(u) {
    const { collection: a } = h(r + "CollectionConsumer", u);
    return a;
  }
  f(y, "useCollection");
  function I(u) {
    const { getCollection: a } = s(r + "CollectionConsumer", u);
    return a;
  }
  return f(I, "useGetCollection"), [
    { Provider: D, Slot: k, ItemSlot: v },
    {
      createCollectionScope: o,
      useCollection: y,
      useGetCollection: I,
      useInitCollection: C
    }
  ];
}
f(ie, "createCollection");
function K(r, e) {
  if (r === e) return !0;
  if (typeof r != "object" || typeof e != "object" || r == null || e == null) return !1;
  const t = Object.keys(r), o = Object.keys(e);
  if (t.length !== o.length) return !1;
  for (const n of t)
    if (!Object.prototype.hasOwnProperty.call(e, n) || r[n] !== e[n]) return !1;
  return !0;
}
f(K, "shallowEqual");
function ee(r, e) {
  return !!(e.compareDocumentPosition(r) & Node.DOCUMENT_POSITION_PRECEDING);
}
f(ee, "isElementPreceding");
function te(r) {
  let e;
  for (const t of r.keys()) {
    if (e) {
      const o = e.compareDocumentPosition(t);
      if (!(o & Node.DOCUMENT_POSITION_DISCONNECTED) && o & Node.DOCUMENT_POSITION_PRECEDING)
        return !1;
    }
    e = t;
  }
  return !0;
}
f(te, "isInDocumentOrder");
function U(r, e) {
  return !r[1].element || !e[1].element ? 0 : ee(r[1].element, e[1].element) ? -1 : 1;
}
f(U, "sortByDocumentPosition");
function ne(r) {
  return new MutationObserver((t) => {
    for (const o of t)
      if (o.type === "childList") {
        r();
        return;
      }
  });
}
f(ne, "getChildListObserver");
export {
  se as a,
  ie as c
};
