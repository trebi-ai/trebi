import { r as o } from "./index-C_rwqks3.js";
import { c as O } from "./index-DEj0I9he.js";
import { c as T } from "./index-sLkLg841.js";
import { u as w } from "./index-ODB4lp5p.js";
import { u as A } from "./index-Oktrhk6z.js";
import { u as S } from "./index-BSvZTj9C.js";
import { P as x } from "./index-bauLLrWA.js";
import { P as D } from "./index-A6qzY5Pl.js";
import { u as M } from "./index-OIpyeJGQ.js";
import { j as p } from "./jsx-runtime-CaKQgS7K.js";
var L = Object.defineProperty, u = (a, t) => L(a, "name", { value: t, configurable: !0 }), h = "Collapsible", [k, X] = T(h), [F, R] = k(h), Y = /* @__PURE__ */ o.forwardRef(
  /* @__PURE__ */ u(function(t, s) {
    const {
      __scopeCollapsible: i,
      open: r,
      defaultOpen: e,
      disabled: c,
      onOpenChange: l,
      ...b
    } = t, [f, d] = w({
      prop: r,
      defaultProp: e ?? !1,
      onChange: l,
      caller: h
    });
    return /* @__PURE__ */ p.jsx(
      F,
      {
        scope: i,
        disabled: c,
        contentId: M(),
        open: f,
        onOpenToggle: o.useCallback(() => d((g) => !g), [d]),
        children: /* @__PURE__ */ p.jsx(
          x.div,
          {
            "data-state": C(f),
            "data-disabled": c ? "" : void 0,
            ...b,
            ref: s
          }
        )
      }
    );
  }, "Collapsible")
), B = "CollapsibleTrigger", Z = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ u(function(t, s) {
    const { __scopeCollapsible: i, ...r } = t, e = R(B, i);
    return /* @__PURE__ */ p.jsx(
      x.button,
      {
        type: "button",
        "aria-controls": e.open ? e.contentId : void 0,
        "aria-expanded": e.open || !1,
        "data-state": C(e.open),
        "data-disabled": e.disabled ? "" : void 0,
        disabled: e.disabled,
        ...r,
        ref: s,
        onClick: O(t.onClick, e.onOpenToggle)
      }
    );
  }, "CollapsibleTrigger")
), j = "CollapsibleContent", ee = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ u(function(t, s) {
    const { forceMount: i, ...r } = t, e = R(j, t.__scopeCollapsible);
    return /* @__PURE__ */ p.jsx(D, { present: i || e.open, children: ({ present: c }) => /* @__PURE__ */ p.jsx(G, { ...r, ref: s, present: c }) });
  }, "CollapsibleContent")
), G = /* @__PURE__ */ o.forwardRef(/* @__PURE__ */ u(function(t, s) {
  const { __scopeCollapsible: i, present: r, children: e, ...c } = t, l = R(j, i), [b, f] = o.useState(r), d = o.useRef(null), g = S(s, d), P = o.useRef(0), _ = P.current, y = o.useRef(0), E = y.current, v = l.open || b, I = o.useRef(v), m = o.useRef(void 0);
  return o.useEffect(() => {
    const n = requestAnimationFrame(() => I.current = !1);
    return () => cancelAnimationFrame(n);
  }, []), A(() => {
    const n = d.current;
    if (n) {
      m.current = m.current || {
        transitionDuration: n.style.transitionDuration,
        animationName: n.style.animationName
      }, n.style.transitionDuration = "0s", n.style.animationName = "none";
      const N = n.getBoundingClientRect();
      P.current = N.height, y.current = N.width, I.current || (n.style.transitionDuration = m.current.transitionDuration, n.style.animationName = m.current.animationName), f(r);
    }
  }, [l.open, r]), /* @__PURE__ */ p.jsx(
    x.div,
    {
      "data-state": C(l.open),
      "data-disabled": l.disabled ? "" : void 0,
      id: l.contentId,
      hidden: !v,
      ...c,
      ref: g,
      style: {
        "--radix-collapsible-content-height": _ ? `${_}px` : void 0,
        "--radix-collapsible-content-width": E ? `${E}px` : void 0,
        ...t.style
      },
      children: v && e
    }
  );
}, "CollapsibleContentImpl"));
function C(a) {
  return a ? "open" : "closed";
}
u(C, "getState");
export {
  Y as C,
  ee as a,
  Z as b,
  X as c
};
