import { a as Z, r as n } from "./index-C_rwqks3.js";
import { c as F } from "./index-DEj0I9he.js";
import { a as ee } from "./index-D2C8Y_sK.js";
import { u as te } from "./index-BSvZTj9C.js";
import { c as oe } from "./index-sLkLg841.js";
import { u as re } from "./index-OIpyeJGQ.js";
import { P as M } from "./index-bauLLrWA.js";
import { u as ne } from "./index-CwGsX3lT.js";
import { u as se } from "./index-ODB4lp5p.js";
import { u as ue } from "./index-xY0J6lNf.js";
import { u as ce } from "./index-Oktrhk6z.js";
import { j as p } from "./jsx-runtime-CaKQgS7K.js";
var ae = Object.defineProperty, O = (t, e) => ae(t, "name", { value: e, configurable: !0 }), G = !1;
function N() {
  const [t, e] = n.useState(G);
  return n.useEffect(() => {
    G || (G = !0, e(!0));
  }, []), t;
}
O(N, "useIsHydrated");
var k = Z[" useSyncExternalStore ".trim().toString()];
function U() {
  return () => {
  };
}
O(U, "subscribe");
function B() {
  return k(
    U,
    () => !0,
    () => !1
  );
}
O(B, "useIsHydratedModern");
var ie = typeof k == "function" ? B : N, fe = Object.defineProperty, v = (t, e) => fe(t, "name", { value: e, configurable: !0 }), P = "rovingFocusGroup.onEntryFocus", le = { bubbles: !1, cancelable: !0 }, w = "RovingFocusGroup", [D, V, de] = ee(w), [me, De] = oe(
  w,
  [de]
), L = {
  Vertical: "vertical",
  Horizontal: "horizontal"
}, pe = {
  RTL: "rtl"
}, [ve, Ie] = me(w), Oe = /* @__PURE__ */ n.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ v(function(e, u) {
    return /* @__PURE__ */ p.jsx(D.Provider, { scope: e.__scopeRovingFocusGroup, children: /* @__PURE__ */ p.jsx(D.Slot, { scope: e.__scopeRovingFocusGroup, children: /* @__PURE__ */ p.jsx(be, { ...e, ref: u }) }) });
  }, "RovingFocusGroup")
), be = /* @__PURE__ */ n.forwardRef(/* @__PURE__ */ v(function(e, u) {
  const {
    __scopeRovingFocusGroup: r,
    orientation: i,
    loop: _ = !1,
    dir: C,
    currentTabStopId: R,
    defaultCurrentTabStopId: x,
    onCurrentTabStopIdChange: h,
    onEntryFocus: I,
    preventScrollOnEntryFocus: c = !1,
    ...E
  } = e, y = n.useRef(null), b = te(u, y), g = ue(C), [S, d] = se({
    prop: R,
    defaultProp: x ?? null,
    onChange: h,
    caller: w
  }), [o, l] = n.useState(!1), T = ne(I), f = V(r), a = n.useRef(!1), [q, j] = n.useState(0);
  return n.useEffect(() => {
    const s = y.current;
    if (s)
      return s.addEventListener(P, T), () => s.removeEventListener(P, T);
  }, [T]), /* @__PURE__ */ p.jsx(
    ve,
    {
      scope: r,
      orientation: i,
      dir: g,
      loop: _,
      currentTabStopId: S,
      onItemFocus: n.useCallback(
        (s) => d(s),
        [d]
      ),
      onItemShiftTab: n.useCallback(() => l(!0), []),
      onFocusableItemAdd: n.useCallback(
        () => j((s) => s + 1),
        []
      ),
      onFocusableItemRemove: n.useCallback(
        () => j((s) => s - 1),
        []
      ),
      children: /* @__PURE__ */ p.jsx(
        M.div,
        {
          tabIndex: o || q === 0 ? -1 : 0,
          "data-orientation": i,
          ...E,
          ref: b,
          style: { outline: "none", ...e.style },
          onMouseDown: F(e.onMouseDown, () => {
            a.current = !0;
          }),
          onFocus: F(e.onFocus, (s) => {
            const J = !a.current;
            if (s.target === s.currentTarget && J && !o) {
              const K = new CustomEvent(P, le);
              if (s.currentTarget.dispatchEvent(K), !K.defaultPrevented) {
                const A = f().filter((m) => m.focusable), Q = A.find((m) => m.active), W = A.find((m) => m.id === S), X = [Q, W, ...A].filter(
                  Boolean
                ).map((m) => m.ref.current);
                H(X, c);
              }
            }
            a.current = !1;
          }),
          onBlur: F(e.onBlur, () => l(!1))
        }
      )
    }
  );
}, "RovingFocusGroupImpl")), ge = "RovingFocusGroupItem", He = /* @__PURE__ */ n.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ v(function(e, u) {
    const {
      __scopeRovingFocusGroup: r,
      focusable: i = !0,
      active: _ = !1,
      tabStopId: C,
      children: R,
      ...x
    } = e, h = re(), I = C || h, c = Ie(ge, r), E = c.currentTabStopId === I, y = V(r), { onFocusableItemAdd: b, onFocusableItemRemove: g, currentTabStopId: S } = c, d = ie();
    return ce(() => {
      if (!(!d || !i))
        return b(), () => g();
    }, [d, i, b, g]), n.useEffect(() => {
      if (!(d || !i))
        return b(), () => g();
    }, [d, i, b, g]), /* @__PURE__ */ p.jsx(
      D.ItemSlot,
      {
        scope: r,
        id: I,
        focusable: i,
        active: _,
        children: /* @__PURE__ */ p.jsx(
          M.span,
          {
            tabIndex: E ? 0 : -1,
            "data-orientation": c.orientation,
            ...x,
            ref: u,
            onMouseDown: F(e.onMouseDown, (o) => {
              i ? c.onItemFocus(I) : o.preventDefault();
            }),
            onFocus: F(e.onFocus, () => c.onItemFocus(I)),
            onKeyDown: F(e.onKeyDown, (o) => {
              if (o.key === "Tab" && o.shiftKey) {
                c.onItemShiftTab();
                return;
              }
              if (o.target !== o.currentTarget) return;
              const l = Y(o, c.orientation, c.dir);
              if (l !== void 0) {
                if (o.metaKey || o.ctrlKey || o.altKey || o.shiftKey) return;
                o.preventDefault();
                let f = y().filter((a) => a.focusable).map((a) => a.ref.current);
                if (l === "last") f.reverse();
                else if (l === "prev" || l === "next") {
                  l === "prev" && f.reverse();
                  const a = f.indexOf(o.currentTarget);
                  f = c.loop ? $(f, a + 1) : f.slice(a + 1);
                }
                setTimeout(() => H(f));
              }
            }),
            children: typeof R == "function" ? R({ isCurrentTabStop: E, hasTabStop: S != null }) : R
          }
        )
      }
    );
  }, "RovingFocusGroupItem")
), Fe = {
  ArrowLeft: "prev",
  ArrowUp: "prev",
  ArrowRight: "next",
  ArrowDown: "next",
  PageUp: "first",
  Home: "first",
  PageDown: "last",
  End: "last"
};
function z(t, e) {
  return e !== pe.RTL ? t : t === "ArrowLeft" ? "ArrowRight" : t === "ArrowRight" ? "ArrowLeft" : t;
}
v(z, "getDirectionAwareKey");
function Y(t, e, u) {
  const r = z(t.key, u);
  if (!(e === L.Vertical && ["ArrowLeft", "ArrowRight"].includes(r)) && !(e === L.Horizontal && ["ArrowUp", "ArrowDown"].includes(r)))
    return Fe[r];
}
v(Y, "getFocusIntent");
function H(t, e = !1) {
  const u = document.activeElement;
  for (const r of t)
    if (r === u || (r.focus({ preventScroll: e }), document.activeElement !== u)) return;
}
v(H, "focusFirst");
function $(t, e) {
  return t.map((u, r) => t[(e + r) % t.length]);
}
v($, "wrapArray");
export {
  Oe as R,
  He as a,
  De as c
};
