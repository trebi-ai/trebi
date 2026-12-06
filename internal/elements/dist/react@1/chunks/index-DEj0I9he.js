var V = Object.defineProperty, s = (e, r) => V(e, "name", { value: r, configurable: !0 }), k = !!(typeof window < "u" && window.document && window.document.createElement);
function _(e, r, { checkForDefaultPrevented: t = !0 } = {}) {
  return /* @__PURE__ */ s(function(o) {
    if (e?.(o), t === !1 || !o || !o.defaultPrevented)
      return r?.(o);
  }, "handleEvent");
}
s(_, "composeEventHandlers");
function C(e) {
  if (!k)
    throw new Error("Cannot access window outside of the DOM");
  return e?.ownerDocument?.defaultView ?? window;
}
s(C, "getOwnerWindow");
function m(e) {
  if (!k)
    throw new Error("Cannot access document outside of the DOM");
  return e?.ownerDocument ?? document;
}
s(m, "getOwnerDocument");
function A(e, r = !1) {
  const { activeElement: t } = m(e);
  if (!t?.nodeName)
    return null;
  if (D(t) && t.contentDocument)
    return A(t.contentDocument.body, r);
  if (r) {
    const i = t.getAttribute("aria-activedescendant");
    if (i) {
      const o = m(t).getElementById(i);
      if (o)
        return o;
    }
  }
  return t;
}
s(A, "getActiveElement");
function D(e) {
  return e.tagName === "IFRAME";
}
s(D, "isFrame");
var d = /* @__PURE__ */ new WeakMap(), l = /* @__PURE__ */ new WeakMap(), p = 0, w = /* @__PURE__ */ new Map(), F = /* @__PURE__ */ new Set([
  //
  "link",
  "meta",
  "noscript",
  "script",
  "style",
  "template"
]);
function h(e) {
  return e && (e.host || h(e.parentNode));
}
s(h, "unwrapHost");
function S(e, r) {
  const t = /* @__PURE__ */ new Set();
  for (const i of r)
    if (e.contains(i))
      t.add(i);
    else {
      const o = h(i);
      o && e.contains(o) && t.add(o);
    }
  return t;
}
s(S, "correctTargets");
function g(e, r, t, i) {
  const o = S(r, e), P = r.querySelectorAll("[aria-live]");
  for (const n of P)
    o.add(n);
  let c = w.get(t);
  c || (c = /* @__PURE__ */ new WeakMap(), w.set(t, c));
  const E = /* @__PURE__ */ new Set(), f = /* @__PURE__ */ new Set(), I = new Set(o);
  return o.forEach(O), v(r), f.clear(), p++, () => {
    for (const n of E) {
      const a = d.get(n) - 1, u = c.get(n) - 1;
      d.set(n, a), c.set(n, u), a || (l.has(n) || n.removeAttribute(i), l.delete(n)), u || n.removeAttribute(t);
    }
    p--, p || (d = /* @__PURE__ */ new WeakMap(), l = /* @__PURE__ */ new WeakMap(), w.clear());
  };
  function O(n) {
    !n || f.has(n) || (f.add(n), O(n.parentNode));
  }
  function v(n) {
    if (!(!n || I.has(n))) {
      for (const a of n.children)
        if (!F.has(a.localName))
          if (f.has(a))
            v(a);
          else
            try {
              const u = a.getAttribute(i), M = i === "inert" ? u !== null : u !== null && u !== "false", y = (d.get(a) || 0) + 1, T = (c?.get(a) || 0) + 1;
              d.set(a, y), c?.set(a, T), E.add(a), y === 1 && M && l.set(a, !0), T === 1 && a.setAttribute(t, "true"), M || a.setAttribute(i, "true");
            } catch {
            }
    }
  }
}
s(g, "applyAttributeToOthers");
function b(e, r, t = "data-aria-hidden") {
  return g(e, r, t, "aria-hidden");
}
s(b, "hideOthers");
function H(e, r, t = "data-inert-ed") {
  return g(e, r, t, "inert");
}
s(H, "inertOthers");
function W() {
  return typeof HTMLElement < "u" && HTMLElement.prototype.hasOwnProperty("inert");
}
s(W, "supportsInert");
function L(e, r, t = "data-suppressed") {
  return (W() ? H : b)(e, r, t);
}
s(L, "suppressOthers");
export {
  _ as c,
  b as h
};
