import { j as i } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as o } from "../chunks/index-C_rwqks3.js";
import { c as p } from "../chunks/index-DEj0I9he.js";
import { c as F } from "../chunks/index-sLkLg841.js";
import { u as k } from "../chunks/index-ODB4lp5p.js";
import { u as A } from "../chunks/index-BSvZTj9C.js";
import { P as I, a as M, c as _, b as U } from "../chunks/index-z9w6UlP3.js";
import { P as B, c as z, D as W } from "../chunks/index-Ch46yAzO.js";
import { P as N } from "../chunks/index-A6qzY5Pl.js";
import { P as $ } from "../chunks/index-bauLLrWA.js";
import { cn as G } from "../lib/utils.js";
var K = Object.defineProperty, f = (a, e) => K(a, "name", { value: e, configurable: !0 }), R, E = "HoverCard", [D, fe] = F(E, [
  _
]), w = _(), [V, S] = D(E), q = /* @__PURE__ */ f((a) => {
  const {
    __scopeHoverCard: e,
    children: t,
    open: n,
    defaultOpen: d,
    onOpenChange: s,
    openDelay: l = 700,
    closeDelay: C = 300
  } = a, h = w(e), c = o.useRef(0), P = o.useRef(0), v = o.useRef(!1), b = o.useRef(!1), [H, u] = k({
    prop: n,
    defaultProp: d ?? !1,
    onChange: s,
    caller: E
  }), m = o.useCallback(() => {
    clearTimeout(P.current), c.current = window.setTimeout(() => u(!0), l);
  }, [l, u]), g = o.useCallback(() => {
    clearTimeout(c.current), !v.current && !b.current && (P.current = window.setTimeout(() => u(!1), C));
  }, [C, u]), r = o.useCallback(() => u(!1), [u]);
  return o.useEffect(() => () => {
    clearTimeout(c.current), clearTimeout(P.current);
  }, []), /* @__PURE__ */ i.jsx(
    V,
    {
      scope: e,
      open: H,
      onOpenChange: u,
      onOpen: m,
      onClose: g,
      onDismiss: r,
      hasSelectionRef: v,
      isPointerDownOnContentRef: b,
      children: /* @__PURE__ */ i.jsx(I, { ...h, children: t })
    }
  );
}, "HoverCard"), J = "HoverCardTrigger", Q = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, t) {
    const { __scopeHoverCard: n, ...d } = e, s = S(J, n), l = w(n);
    return /* @__PURE__ */ i.jsx(M, { asChild: !0, ...l, children: /* @__PURE__ */ i.jsx(
      $.a,
      {
        "data-state": s.open ? "open" : "closed",
        ...d,
        ref: t,
        onPointerEnter: p(e.onPointerEnter, x(s.onOpen)),
        onPointerLeave: p(e.onPointerLeave, x(s.onClose)),
        onFocus: p(e.onFocus, s.onOpen),
        onBlur: p(e.onBlur, s.onClose),
        onTouchStart: p(e.onTouchStart, (C) => C.preventDefault())
      }
    ) });
  }, "HoverCardTrigger")
), y = "HoverCardPortal", [X, Y] = D(y, {
  forceMount: void 0
}), Z = /* @__PURE__ */ f((a) => {
  const { __scopeHoverCard: e, forceMount: t, children: n, container: d } = a, s = S(y, e);
  return /* @__PURE__ */ i.jsx(X, { scope: e, forceMount: t, children: /* @__PURE__ */ i.jsx(N, { present: t || s.open, children: /* @__PURE__ */ i.jsx(B, { asChild: !0, container: d, children: n }) }) });
}, "HoverCardPortal"), T = "HoverCardContent", j = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, t) {
    const n = Y(T, e.__scopeHoverCard), { forceMount: d = n.forceMount, ...s } = e, l = S(T, e.__scopeHoverCard);
    return /* @__PURE__ */ i.jsx(N, { present: d || l.open, children: /* @__PURE__ */ i.jsx(
      ee,
      {
        "data-state": l.open ? "open" : "closed",
        ...s,
        onPointerEnter: p(e.onPointerEnter, x(l.onOpen)),
        onPointerLeave: p(e.onPointerLeave, x(l.onClose)),
        ref: t
      }
    ) });
  }, "HoverCardContent")
), ee = /* @__PURE__ */ o.forwardRef(/* @__PURE__ */ f(function(e, t) {
  const {
    __scopeHoverCard: n,
    onEscapeKeyDown: d,
    onPointerDownOutside: s,
    onFocusOutside: l,
    onInteractOutside: C,
    ...h
  } = e, c = S(T, n), P = w(n), v = o.useRef(null), [b, H] = o.useState(null), u = A(t, v, H);
  z(b);
  const [m, g] = o.useState(!1);
  return o.useEffect(() => {
    if (m) {
      const r = document.body;
      return R = r.style.userSelect || r.style.webkitUserSelect, r.style.userSelect = "none", r.style.webkitUserSelect = "none", () => {
        r.style.userSelect = R, r.style.webkitUserSelect = R;
      };
    }
  }, [m]), o.useEffect(() => {
    if (v.current) {
      const r = /* @__PURE__ */ f(() => {
        g(!1), c.isPointerDownOnContentRef.current = !1, setTimeout(() => {
          document.getSelection()?.toString() !== "" && (c.hasSelectionRef.current = !0);
        });
      }, "handlePointerUp");
      return document.addEventListener("pointerup", r), () => {
        document.removeEventListener("pointerup", r), c.hasSelectionRef.current = !1, c.isPointerDownOnContentRef.current = !1;
      };
    }
  }, [c.isPointerDownOnContentRef, c.hasSelectionRef]), o.useEffect(() => {
    v.current && L(v.current).forEach((O) => O.setAttribute("tabindex", "-1"));
  }), /* @__PURE__ */ i.jsx(
    W,
    {
      asChild: !0,
      disableOutsidePointerEvents: !1,
      onInteractOutside: C,
      onEscapeKeyDown: d,
      onPointerDownOutside: s,
      onFocusOutside: p(l, (r) => {
        r.preventDefault();
      }),
      onDismiss: c.onDismiss,
      children: /* @__PURE__ */ i.jsx(
        U,
        {
          ...P,
          ...h,
          onPointerDown: p(h.onPointerDown, (r) => {
            r.currentTarget.contains(r.target) && g(!0), c.hasSelectionRef.current = !1, c.isPointerDownOnContentRef.current = !0;
          }),
          ref: u,
          style: {
            ...h.style,
            userSelect: m ? "text" : void 0,
            // Safari requires prefix
            WebkitUserSelect: m ? "text" : void 0,
            "--radix-hover-card-content-transform-origin": "var(--radix-popper-transform-origin)",
            "--radix-hover-card-content-available-width": "var(--radix-popper-available-width)",
            "--radix-hover-card-content-available-height": "var(--radix-popper-available-height)",
            "--radix-hover-card-trigger-width": "var(--radix-popper-anchor-width)",
            "--radix-hover-card-trigger-height": "var(--radix-popper-anchor-height)"
          }
        }
      )
    }
  );
}, "HoverCardContentImpl"));
function x(a) {
  return (e) => e.pointerType === "touch" ? void 0 : a();
}
f(x, "excludeTouch");
function L(a) {
  const e = [], t = document.createTreeWalker(a, NodeFilter.SHOW_ELEMENT, {
    acceptNode: /* @__PURE__ */ f((n) => n.tabIndex >= 0 ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP, "acceptNode")
  });
  for (; t.nextNode(); ) e.push(t.currentNode);
  return e;
}
f(L, "getTabbableNodes");
const ve = q, Ce = Q, oe = o.forwardRef(({ className: a, align: e = "center", sideOffset: t = 4, ...n }, d) => /* @__PURE__ */ i.jsx(Z, { children: /* @__PURE__ */ i.jsx(
  j,
  {
    ref: d,
    align: e,
    sideOffset: t,
    className: G(
      "z-50 w-64 rounded-md border bg-popover p-4 text-popover-foreground shadow-md outline-none data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-95 data-[state=open]:zoom-in-95",
      a
    ),
    ...n
  }
) }));
oe.displayName = j.displayName;
export {
  ve as HoverCard,
  oe as HoverCardContent,
  Ce as HoverCardTrigger
};
