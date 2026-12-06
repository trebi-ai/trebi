import { j as m } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as s } from "../chunks/index-C_rwqks3.js";
import { c as w } from "../chunks/index-DEj0I9he.js";
import { u as k, a as W } from "../chunks/index-BSvZTj9C.js";
import { c as Z } from "../chunks/index-sLkLg841.js";
import { P as ee, c as te, D as oe } from "../chunks/index-Ch46yAzO.js";
import { u as re } from "../chunks/index-OIpyeJGQ.js";
import { P as ne, a as se, c as F, b as ie } from "../chunks/index-z9w6UlP3.js";
import { P as G } from "../chunks/index-A6qzY5Pl.js";
import { P as ae } from "../chunks/index-bauLLrWA.js";
import { u as ce } from "../chunks/index-ODB4lp5p.js";
import { u as le } from "../chunks/index-Oktrhk6z.js";
import { a as ue } from "../chunks/index-BxR3rBXy.js";
import { cn as pe } from "../lib/utils.js";
var de = Object.defineProperty, f = (r, e) => de(r, "name", { value: e, configurable: !0 }), [I, Ge] = Z("Tooltip", [
  F
]), S = F(), fe = "TooltipProvider", ve = 700, O = "tooltip.open", [me, A] = I(fe), he = /* @__PURE__ */ f((r) => {
  const {
    __scopeTooltip: e,
    delayDuration: t = ve,
    skipDelayDuration: o = 300,
    disableHoverableContent: i = !1,
    children: a
  } = r, n = s.useRef(!0), v = s.useRef(!1), l = s.useRef(0);
  return s.useEffect(() => {
    const u = l.current;
    return () => window.clearTimeout(u);
  }, []), /* @__PURE__ */ m.jsx(
    me,
    {
      scope: e,
      isOpenDelayedRef: n,
      delayDuration: t,
      onOpen: s.useCallback(() => {
        o <= 0 || (window.clearTimeout(l.current), n.current = !1);
      }, [o]),
      onClose: s.useCallback(() => {
        o <= 0 || (window.clearTimeout(l.current), l.current = window.setTimeout(
          () => n.current = !0,
          o
        ));
      }, [o]),
      isPointerInTransitRef: v,
      onPointerInTransitChange: s.useCallback((u) => {
        v.current = u;
      }, []),
      disableHoverableContent: i,
      children: a
    }
  );
}, "TooltipProvider"), j = "Tooltip", [Te, _] = I(j), ge = /* @__PURE__ */ f((r) => {
  const {
    __scopeTooltip: e,
    children: t,
    open: o,
    defaultOpen: i,
    onOpenChange: a,
    disableHoverableContent: n,
    delayDuration: v
  } = r, l = A(j, r.__scopeTooltip), u = S(e), [d, h] = s.useState(null), [p, x] = s.useState(void 0), b = re(), c = s.useRef(0), T = n ?? l.disableHoverableContent, g = v ?? l.delayDuration, y = s.useRef(!1), [P, C] = ce({
    prop: o,
    defaultProp: i ?? !1,
    onChange: /* @__PURE__ */ f((H) => {
      H ? (l.onOpen(), document.dispatchEvent(new CustomEvent(O))) : l.onClose(), a?.(H);
    }, "onChange"),
    caller: j
  }), D = s.useMemo(() => P ? y.current ? "delayed-open" : "instant-open" : "closed", [P]), E = s.useCallback(() => {
    window.clearTimeout(c.current), c.current = 0, y.current = !1, C(!0);
  }, [C]), L = s.useCallback(() => {
    window.clearTimeout(c.current), c.current = 0, C(!1);
  }, [C]), M = s.useCallback(() => {
    window.clearTimeout(c.current), c.current = window.setTimeout(() => {
      y.current = !0, C(!0), c.current = 0;
    }, g);
  }, [g, C]);
  s.useEffect(() => () => {
    c.current && (window.clearTimeout(c.current), c.current = 0);
  }, []);
  const Q = p ?? b;
  return /* @__PURE__ */ m.jsx(ne, { ...u, children: /* @__PURE__ */ m.jsx(
    Te,
    {
      scope: e,
      contentId: Q,
      setContentId: x,
      open: P,
      stateAttribute: D,
      trigger: d,
      onTriggerChange: h,
      onTriggerEnter: s.useCallback(() => {
        l.isOpenDelayedRef.current ? M() : E();
      }, [l.isOpenDelayedRef, M, E]),
      onTriggerLeave: s.useCallback(() => {
        T ? L() : (window.clearTimeout(c.current), c.current = 0);
      }, [L, T]),
      onOpen: E,
      onClose: L,
      disableHoverableContent: T,
      children: t
    }
  ) });
}, "Tooltip"), N = "TooltipTrigger", xe = /* @__PURE__ */ s.forwardRef(
  /* @__PURE__ */ f(function(e, t) {
    const { __scopeTooltip: o, "aria-describedby": i, ...a } = e, n = _(N, o), v = A(N, o), l = S(o), u = s.useRef(null), d = k(t, u, n.onTriggerChange), h = s.useRef(!1), p = s.useRef(!1), x = s.useCallback(() => h.current = !1, []);
    return s.useEffect(() => () => document.removeEventListener("pointerup", x), [x]), /* @__PURE__ */ m.jsx(se, { asChild: !0, ...l, children: /* @__PURE__ */ m.jsx(
      ae.button,
      {
        "aria-describedby": n.open ? J(i, n.contentId) : i,
        "data-state": n.stateAttribute,
        ...a,
        ref: d,
        onPointerMove: w(e.onPointerMove, (b) => {
          b.pointerType !== "touch" && !p.current && !v.isPointerInTransitRef.current && (n.onTriggerEnter(), p.current = !0);
        }),
        onPointerLeave: w(e.onPointerLeave, () => {
          n.onTriggerLeave(), p.current = !1;
        }),
        onPointerDown: w(e.onPointerDown, () => {
          n.open && n.onClose(), h.current = !0, document.addEventListener("pointerup", x, { once: !0 });
        }),
        onFocus: w(e.onFocus, () => {
          h.current || n.onOpen();
        }),
        onBlur: w(e.onBlur, n.onClose),
        onClick: w(e.onClick, n.onClose)
      }
    ) });
  }, "TooltipTrigger")
), B = "TooltipPortal", [ye, Ce] = I(B, {
  forceMount: void 0
}), be = /* @__PURE__ */ f((r) => {
  const { __scopeTooltip: e, forceMount: t, children: o, container: i } = r, a = _(B, e);
  return /* @__PURE__ */ m.jsx(ye, { scope: e, forceMount: t, children: /* @__PURE__ */ m.jsx(G, { present: t || a.open, children: /* @__PURE__ */ m.jsx(ee, { asChild: !0, container: i, children: o }) }) });
}, "TooltipPortal"), R = "TooltipContent", z = /* @__PURE__ */ s.forwardRef(
  /* @__PURE__ */ f(function(e, t) {
    const o = Ce(R, e.__scopeTooltip), { forceMount: i = o.forceMount, side: a = "top", ...n } = e, v = _(R, e.__scopeTooltip);
    return /* @__PURE__ */ m.jsx(G, { present: i || v.open, children: v.disableHoverableContent ? /* @__PURE__ */ m.jsx($, { side: a, ...n, ref: t }) : /* @__PURE__ */ m.jsx(Pe, { side: a, ...n, ref: t }) });
  }, "TooltipContent")
), Pe = /* @__PURE__ */ s.forwardRef(/* @__PURE__ */ f(function(e, t) {
  const o = _(R, e.__scopeTooltip), i = A(R, e.__scopeTooltip), a = s.useRef(null), n = k(t, a), [v, l] = s.useState(null), { trigger: u, onClose: d } = o, h = a.current, { onPointerInTransitChange: p } = i, x = s.useCallback(() => {
    l(null), p(!1);
  }, [p]), b = s.useCallback(
    (c, T) => {
      const g = c.currentTarget, y = { x: c.clientX, y: c.clientY }, P = U(y, g.getBoundingClientRect()), C = Y(y, P), D = q(T.getBoundingClientRect()), E = X([...C, ...D]);
      l(E), p(!0);
    },
    [p]
  );
  return s.useEffect(() => () => x(), [x]), s.useEffect(() => {
    if (u && h) {
      const c = /* @__PURE__ */ f((g) => b(g, h), "handleTriggerLeave"), T = /* @__PURE__ */ f((g) => b(g, u), "handleContentLeave");
      return u.addEventListener("pointerleave", c), h.addEventListener("pointerleave", T), () => {
        u.removeEventListener("pointerleave", c), h.removeEventListener("pointerleave", T);
      };
    }
  }, [u, h, b, x]), s.useEffect(() => {
    if (v) {
      const c = /* @__PURE__ */ f((T) => {
        const g = T.target, y = { x: T.clientX, y: T.clientY }, P = u?.contains(g) || h?.contains(g), C = !V(y, v);
        P ? x() : C && (x(), d());
      }, "handleTrackPointerGrace");
      return document.addEventListener("pointermove", c), () => document.removeEventListener("pointermove", c);
    }
  }, [u, h, v, d, x]), /* @__PURE__ */ m.jsx($, { ...e, ref: n });
}, "TooltipContentHoverable")), we = W("TooltipContent"), $ = /* @__PURE__ */ s.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, t) {
    const {
      __scopeTooltip: o,
      children: i,
      "aria-label": a,
      id: n,
      onEscapeKeyDown: v,
      onPointerDownOutside: l,
      ...u
    } = e, d = _(R, o), h = S(o), { onClose: p } = d, [x, b] = s.useState(null), c = k(t, b);
    te(x), s.useEffect(() => (document.addEventListener(O, p), () => document.removeEventListener(O, p)), [p]), s.useEffect(() => {
      if (d.trigger) {
        const g = /* @__PURE__ */ f((y) => {
          y.target instanceof Node && y.target.contains(d.trigger) && p();
        }, "handleScroll");
        return window.addEventListener("scroll", g, { capture: !0 }), () => window.removeEventListener("scroll", g, { capture: !0 });
      }
    }, [d.trigger, p]);
    const { setContentId: T } = d;
    return le(() => (T(n), () => {
      T(void 0);
    }), [n, T]), /* @__PURE__ */ m.jsx(
      oe,
      {
        asChild: !0,
        disableOutsidePointerEvents: !1,
        onEscapeKeyDown: v,
        onPointerDownOutside: l,
        onFocusOutside: (g) => g.preventDefault(),
        onDismiss: p,
        children: /* @__PURE__ */ m.jsxs(
          ie,
          {
            "data-state": d.stateAttribute,
            role: a ? void 0 : "tooltip",
            id: a ? void 0 : d.contentId,
            ...h,
            ...u,
            ref: c,
            style: {
              ...u.style,
              "--radix-tooltip-content-transform-origin": "var(--radix-popper-transform-origin)",
              "--radix-tooltip-content-available-width": "var(--radix-popper-available-width)",
              "--radix-tooltip-content-available-height": "var(--radix-popper-available-height)",
              "--radix-tooltip-trigger-width": "var(--radix-popper-anchor-width)",
              "--radix-tooltip-trigger-height": "var(--radix-popper-anchor-height)"
            },
            children: [
              /* @__PURE__ */ m.jsx(we, { children: i }),
              a ? /* @__PURE__ */ m.jsx(ue, { id: d.contentId, role: "tooltip", children: a }) : null
            ]
          }
        )
      }
    );
  }, "TooltipContentImpl")
);
function U(r, e) {
  const t = Math.abs(e.top - r.y), o = Math.abs(e.bottom - r.y), i = Math.abs(e.right - r.x), a = Math.abs(e.left - r.x);
  switch (Math.min(t, o, i, a)) {
    case a:
      return "left";
    case i:
      return "right";
    case t:
      return "top";
    case o:
      return "bottom";
    default:
      throw new Error("unreachable");
  }
}
f(U, "getExitSideFromRect");
function Y(r, e, t = 5) {
  const o = [];
  switch (e) {
    case "top":
      o.push(
        { x: r.x - t, y: r.y + t },
        { x: r.x + t, y: r.y + t }
      );
      break;
    case "bottom":
      o.push(
        { x: r.x - t, y: r.y - t },
        { x: r.x + t, y: r.y - t }
      );
      break;
    case "left":
      o.push(
        { x: r.x + t, y: r.y - t },
        { x: r.x + t, y: r.y + t }
      );
      break;
    case "right":
      o.push(
        { x: r.x - t, y: r.y - t },
        { x: r.x - t, y: r.y + t }
      );
      break;
  }
  return o;
}
f(Y, "getPaddedExitPoints");
function q(r) {
  const { top: e, right: t, bottom: o, left: i } = r;
  return [
    { x: i, y: e },
    { x: t, y: e },
    { x: t, y: o },
    { x: i, y: o }
  ];
}
f(q, "getPointsFromRect");
function V(r, e) {
  const { x: t, y: o } = r;
  let i = !1;
  for (let a = 0, n = e.length - 1; a < e.length; n = a++) {
    const v = e[a], l = e[n], u = v.x, d = v.y, h = l.x, p = l.y;
    d > o != p > o && t < (h - u) * (o - d) / (p - d) + u && (i = !i);
  }
  return i;
}
f(V, "isPointInPolygon");
function X(r) {
  const e = r.slice();
  return e.sort((t, o) => t.x < o.x ? -1 : t.x > o.x ? 1 : t.y < o.y ? -1 : t.y > o.y ? 1 : 0), K(e);
}
f(X, "getHull");
function K(r) {
  if (r.length <= 1) return r.slice();
  const e = [];
  for (let o = 0; o < r.length; o++) {
    const i = r[o];
    for (; e.length >= 2; ) {
      const a = e[e.length - 1], n = e[e.length - 2];
      if ((a.x - n.x) * (i.y - n.y) >= (a.y - n.y) * (i.x - n.x)) e.pop();
      else break;
    }
    e.push(i);
  }
  e.pop();
  const t = [];
  for (let o = r.length - 1; o >= 0; o--) {
    const i = r[o];
    for (; t.length >= 2; ) {
      const a = t[t.length - 1], n = t[t.length - 2];
      if ((a.x - n.x) * (i.y - n.y) >= (a.y - n.y) * (i.x - n.x)) t.pop();
      else break;
    }
    t.push(i);
  }
  return t.pop(), e.length === 1 && t.length === 1 && e[0].x === t[0].x && e[0].y === t[0].y ? e : e.concat(t);
}
f(K, "getHullPresorted");
function J(...r) {
  const e = /* @__PURE__ */ new Set();
  for (const t of r)
    if (typeof t == "string")
      for (const o of String(t).trim().split(/\s+/))
        o && e.add(o);
  return e.size > 0 ? Array.from(e).join(" ") : void 0;
}
f(J, "concatAriaDescribedby");
const Be = he, ze = ge, $e = xe, Ee = s.forwardRef(({ className: r, sideOffset: e = 4, ...t }, o) => /* @__PURE__ */ m.jsx(be, { children: /* @__PURE__ */ m.jsx(
  z,
  {
    ref: o,
    sideOffset: e,
    className: pe(
      "z-50 overflow-hidden rounded-md bg-primary px-3 py-1.5 text-xs text-primary-foreground animate-in fade-in-0 zoom-in-95 data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=closed]:zoom-out-95",
      r
    ),
    ...t
  }
) }));
Ee.displayName = z.displayName;
export {
  ze as Tooltip,
  Ee as TooltipContent,
  Be as TooltipProvider,
  $e as TooltipTrigger
};
