import { j as c } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as a } from "../chunks/index-C_rwqks3.js";
import { c as x, h as B } from "../chunks/index-DEj0I9he.js";
import { u as S, c as G } from "../chunks/index-BSvZTj9C.js";
import { c as H } from "../chunks/index-sLkLg841.js";
import { P as L, u as K, c as U, F as V, b as Z, D as q } from "../chunks/index-Ch46yAzO.js";
import { R as J, u as Q } from "../chunks/Combination-Czll2czw.js";
import { u as _ } from "../chunks/index-OIpyeJGQ.js";
import { P as W, a as w, c as D, b as X } from "../chunks/index-z9w6UlP3.js";
import { P as F } from "../chunks/index-A6qzY5Pl.js";
import { P as Y } from "../chunks/index-bauLLrWA.js";
import { u as ee } from "../chunks/index-ODB4lp5p.js";
import { cn as oe } from "../lib/utils.js";
var te = Object.defineProperty, v = (i, e) => te(i, "name", { value: e, configurable: !0 }), y = "Popover", [E, we] = H(y, [
  D
]), R = D(), [re, P] = E(y), ne = /* @__PURE__ */ v((i) => {
  const {
    __scopePopover: e,
    children: n,
    open: o,
    defaultOpen: s,
    onOpenChange: r,
    modal: t = !1
  } = i, u = R(e), d = a.useRef(null), [p, f] = a.useState(!1), [m, g] = a.useState(0), [b, A] = a.useState(0), [C, l] = ee({
    prop: o,
    defaultProp: s ?? !1,
    onChange: r,
    caller: y
  });
  return /* @__PURE__ */ c.jsx(W, { ...u, children: /* @__PURE__ */ c.jsx(
    re,
    {
      scope: e,
      contentId: _(),
      titleId: _(),
      descriptionId: _(),
      titlePresent: m > 0,
      descriptionPresent: b > 0,
      setTitleCount: g,
      setDescriptionCount: A,
      triggerRef: d,
      open: C,
      onOpenChange: l,
      onOpenToggle: a.useCallback(() => l((O) => !O), [l]),
      hasCustomAnchor: p,
      onCustomAnchorAdd: a.useCallback(() => f(!0), []),
      onCustomAnchorRemove: a.useCallback(() => f(!1), []),
      modal: t,
      children: n
    }
  ) });
}, "Popover"), se = "PopoverAnchor", ae = /* @__PURE__ */ a.forwardRef(
  /* @__PURE__ */ v(function(e, n) {
    const { __scopePopover: o, ...s } = e, r = P(se, o), t = R(o), { onCustomAnchorAdd: u, onCustomAnchorRemove: d } = r;
    return a.useEffect(() => (u(), () => d()), [u, d]), /* @__PURE__ */ c.jsx(w, { ...t, ...s, ref: n });
  }, "PopoverAnchor")
), ce = "PopoverTrigger", ie = /* @__PURE__ */ a.forwardRef(
  /* @__PURE__ */ v(function(e, n) {
    const { __scopePopover: o, ...s } = e, r = P(ce, o), t = R(o), u = S(n, r.triggerRef), d = /* @__PURE__ */ c.jsx(
      Y.button,
      {
        type: "button",
        "aria-haspopup": "dialog",
        "aria-expanded": r.open,
        "aria-controls": r.open ? r.contentId : void 0,
        "data-state": j(r.open),
        ...s,
        ref: u,
        onClick: x(e.onClick, r.onOpenToggle)
      }
    );
    return r.hasCustomAnchor ? d : /* @__PURE__ */ c.jsx(w, { asChild: !0, ...t, children: d });
  }, "PopoverTrigger")
), I = "PopoverPortal", [pe, ue] = E(I, {
  forceMount: void 0
}), de = /* @__PURE__ */ v((i) => {
  const { __scopePopover: e, forceMount: n, children: o, container: s } = i, r = P(I, e);
  return /* @__PURE__ */ c.jsx(pe, { scope: e, forceMount: n, children: /* @__PURE__ */ c.jsx(F, { present: n || r.open, children: /* @__PURE__ */ c.jsx(L, { asChild: !0, container: s, children: o }) }) });
}, "PopoverPortal"), h = "PopoverContent", N = /* @__PURE__ */ a.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ v(function(e, n) {
    const o = ue(h, e.__scopePopover), { forceMount: s = o.forceMount, ...r } = e, t = P(h, e.__scopePopover);
    return /* @__PURE__ */ c.jsx(F, { present: s || t.open, children: t.modal ? /* @__PURE__ */ c.jsx(fe, { ...r, ref: n }) : /* @__PURE__ */ c.jsx(ve, { ...r, ref: n }) });
  }, "PopoverContent")
), le = G("PopoverContent.RemoveScroll"), fe = /* @__PURE__ */ a.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ v(function(e, n) {
    const o = P(h, e.__scopePopover), s = a.useRef(null), r = S(n, s), t = a.useRef(!1), { nodes: u, registry: d } = K();
    return a.useEffect(() => {
      const p = s.current;
      if (p) {
        const f = p.ownerDocument;
        return B(/* @__PURE__ */ new Set([p]), f.body);
      }
    }, []), /* @__PURE__ */ c.jsx(
      J,
      {
        as: le,
        allowPinchZoom: !0,
        shards: a.useMemo(
          () => [s, ...u.map((p) => ({ current: p }))],
          [s, u]
        ),
        children: /* @__PURE__ */ c.jsx(
          M,
          {
            ...e,
            ref: r,
            branchNodes: u,
            branchRegistry: d,
            trapFocus: o.open,
            disableOutsidePointerEvents: !0,
            onCloseAutoFocus: x(e.onCloseAutoFocus, (p) => {
              p.preventDefault(), t.current || o.triggerRef.current?.focus();
            }),
            onPointerDownOutside: x(
              e.onPointerDownOutside,
              (p) => {
                const f = p.detail.originalEvent, m = f.button === 0 && f.ctrlKey === !0, g = f.button === 2 || m;
                t.current = g;
              },
              { checkForDefaultPrevented: !1 }
            ),
            onFocusOutside: x(
              e.onFocusOutside,
              (p) => p.preventDefault(),
              { checkForDefaultPrevented: !1 }
            )
          }
        )
      }
    );
  }, "PopoverContentModal")
), ve = /* @__PURE__ */ a.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ v(function(e, n) {
    const o = P(h, e.__scopePopover), s = a.useRef(!1), r = a.useRef(!1);
    return /* @__PURE__ */ c.jsx(
      M,
      {
        ...e,
        ref: n,
        trapFocus: !1,
        disableOutsidePointerEvents: !1,
        onCloseAutoFocus: (t) => {
          e.onCloseAutoFocus?.(t), t.defaultPrevented || (s.current || o.triggerRef.current?.focus(), t.preventDefault()), s.current = !1, r.current = !1;
        },
        onInteractOutside: (t) => {
          e.onInteractOutside?.(t), t.defaultPrevented || (s.current = !0, t.detail.originalEvent.type === "pointerdown" && (r.current = !0));
          const u = t.target;
          o.triggerRef.current?.contains(u) && t.preventDefault(), t.detail.originalEvent.type === "focusin" && r.current && t.preventDefault();
        }
      }
    );
  }, "PopoverContentNonModal")
), M = /* @__PURE__ */ a.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ v(function(e, n) {
    const {
      __scopePopover: o,
      trapFocus: s,
      onOpenAutoFocus: r,
      onCloseAutoFocus: t,
      disableOutsidePointerEvents: u,
      onEscapeKeyDown: d,
      onPointerDownOutside: p,
      onFocusOutside: f,
      onInteractOutside: m,
      "aria-describedby": g,
      branchNodes: b,
      branchRegistry: A,
      ...C
    } = e, l = P(h, o), O = R(o), [k, z] = a.useState(null), $ = S(n, z);
    return U(k), Q(), /* @__PURE__ */ c.jsx(V, { registry: A, children: /* @__PURE__ */ c.jsx(
      Z,
      {
        asChild: !0,
        loop: !0,
        trapped: s,
        branches: b,
        onMountAutoFocus: r,
        onUnmountAutoFocus: t,
        children: /* @__PURE__ */ c.jsx(
          q,
          {
            asChild: !0,
            disableOutsidePointerEvents: u,
            onInteractOutside: m,
            onEscapeKeyDown: d,
            onPointerDownOutside: p,
            onFocusOutside: f,
            onDismiss: () => l.onOpenChange(!1),
            deferPointerDownOutside: !0,
            children: /* @__PURE__ */ c.jsx(
              X,
              {
                "data-state": j(l.open),
                role: "dialog",
                id: l.contentId,
                "aria-labelledby": l.titlePresent ? l.titleId : void 0,
                "aria-describedby": l.descriptionPresent ? T(g, l.descriptionId) : g,
                ...O,
                ...C,
                ref: $,
                style: {
                  ...C.style,
                  "--radix-popover-content-transform-origin": "var(--radix-popper-transform-origin)",
                  "--radix-popover-content-available-width": "var(--radix-popper-available-width)",
                  "--radix-popover-content-available-height": "var(--radix-popper-available-height)",
                  "--radix-popover-trigger-width": "var(--radix-popper-anchor-width)",
                  "--radix-popover-trigger-height": "var(--radix-popper-anchor-height)"
                }
              }
            )
          }
        )
      }
    ) });
  }, "PopoverContentImpl")
);
function j(i) {
  return i ? "open" : "closed";
}
v(j, "getState");
function T(...i) {
  const e = /* @__PURE__ */ new Set();
  for (const n of i)
    if (typeof n == "string")
      for (const o of String(n).trim().split(/\s+/))
        o && e.add(o);
  return e.size > 0 ? Array.from(e).join(" ") : void 0;
}
v(T, "concatAriaDescribedby");
const De = ne, Fe = ie, Ee = ae, Pe = a.forwardRef(({ className: i, align: e = "center", sideOffset: n = 4, ...o }, s) => /* @__PURE__ */ c.jsx(de, { children: /* @__PURE__ */ c.jsx(
  N,
  {
    ref: s,
    align: e,
    sideOffset: n,
    className: oe(
      "z-50 w-72 rounded-md border bg-popover p-4 text-popover-foreground shadow-md outline-none data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-95 data-[state=open]:zoom-in-95",
      i
    ),
    ...o
  }
) }));
Pe.displayName = N.displayName;
export {
  De as Popover,
  Ee as PopoverAnchor,
  Pe as PopoverContent,
  Fe as PopoverTrigger
};
