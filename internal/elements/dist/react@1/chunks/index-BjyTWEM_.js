import { r as i } from "./index-C_rwqks3.js";
import { c as v, h as K } from "./index-DEj0I9he.js";
import { u as y, c as U } from "./index-BSvZTj9C.js";
import { c as Y } from "./index-sLkLg841.js";
import { u as b } from "./index-OIpyeJGQ.js";
import { u as Z } from "./index-ODB4lp5p.js";
import { u as q, P as J, a as Q, F as W, b as X, D as $ } from "./index-Ch46yAzO.js";
import { P as O } from "./index-A6qzY5Pl.js";
import { P as R } from "./index-bauLLrWA.js";
import { R as ee, u as oe } from "./Combination-Czll2czw.js";
import { u as P } from "./index-Oktrhk6z.js";
import { j as l } from "./jsx-runtime-CaKQgS7K.js";
var te = Object.defineProperty, f = (a, e) => te(a, "name", { value: e, configurable: !0 }), I = "Dialog", [E, be] = Y(I), [ne, D] = E(I), _e = /* @__PURE__ */ f((a) => {
  const {
    __scopeDialog: e,
    children: r,
    open: n,
    defaultOpen: s,
    onOpenChange: t,
    modal: o = !0
  } = a, c = i.useRef(null), g = i.useRef(null), { nodes: d, registry: p } = q(), [u, m] = Z({
    prop: n,
    defaultProp: s ?? !1,
    onChange: t,
    caller: I
  }), S = b(), j = b(), [N, k] = i.useState(S), [L, z] = i.useState(j), [w, G] = i.useState(() => /* @__PURE__ */ new Set()), [V, B] = i.useState(0);
  return /* @__PURE__ */ l.jsx(
    ne,
    {
      scope: e,
      triggerRef: c,
      contentRef: g,
      contentId: L || j,
      setContentId: z,
      titleId: N || S,
      setTitleId: k,
      descriptionIds: w,
      setDescriptionIds: G,
      titlePresent: V > 0,
      descriptionPresent: w.size > 0,
      setTitleCount: B,
      open: u,
      onOpenChange: m,
      onOpenToggle: i.useCallback(() => m((H) => !H), [m]),
      modal: o,
      branchNodes: d,
      branchRegistry: p,
      children: r
    }
  );
}, "Dialog"), re = "DialogTrigger", ye = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ f(function(e, r) {
    const { __scopeDialog: n, ...s } = e, t = D(re, n), o = y(r, t.triggerRef);
    return /* @__PURE__ */ l.jsx(
      R.button,
      {
        type: "button",
        "aria-haspopup": "dialog",
        "aria-expanded": t.open,
        "aria-controls": t.open ? t.contentId : void 0,
        "data-state": x(t.open),
        ...s,
        ref: o,
        onClick: v(e.onClick, t.onOpenToggle)
      }
    );
  }, "DialogTrigger")
), T = "DialogPortal", [se, A] = E(T, {
  forceMount: void 0
}), Oe = /* @__PURE__ */ f((a) => {
  const { __scopeDialog: e, forceMount: r, children: n, container: s } = a, t = D(T, e);
  return /* @__PURE__ */ l.jsx(se, { scope: e, forceMount: r, children: i.Children.map(n, (o) => /* @__PURE__ */ l.jsx(O, { present: r || t.open, children: /* @__PURE__ */ l.jsx(J, { asChild: !0, container: s, children: o }) })) });
}, "DialogPortal"), _ = "DialogOverlay", Ie = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ f(function(e, r) {
    const n = A(_, e.__scopeDialog), { forceMount: s = n.forceMount, ...t } = e, o = D(_, e.__scopeDialog);
    return o.modal ? /* @__PURE__ */ l.jsx(O, { present: s || o.open, children: /* @__PURE__ */ l.jsx(ie, { ...t, ref: r }) }) : null;
  }, "DialogOverlay")
), ae = U("DialogOverlay.RemoveScroll"), ie = /* @__PURE__ */ i.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, r) {
    const { __scopeDialog: n, ...s } = e, t = D(_, n), o = Q(), c = y(r, o);
    return (
      // Make sure `Content` is scrollable even when it doesn't live inside
      // `RemoveScroll` (eg. when `Overlay` and `Content` are siblings). Nested
      // layers are registered as branches and added as shards so they remain
      // scrollable too. See https://github.com/radix-ui/primitives/issues/3423
      /* @__PURE__ */ l.jsx(
        ee,
        {
          as: ae,
          allowPinchZoom: !0,
          shards: i.useMemo(
            () => [t.contentRef, ...t.branchNodes.map((g) => ({ current: g }))],
            [t.contentRef, t.branchNodes]
          ),
          children: /* @__PURE__ */ l.jsx(
            R.div,
            {
              "data-state": x(t.open),
              ...s,
              ref: c,
              style: { pointerEvents: "auto", ...s.style }
            }
          )
        }
      )
    );
  }, "DialogOverlayImpl")
), C = "DialogContent", Se = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ f(function(e, r) {
    const n = A(C, e.__scopeDialog), { forceMount: s = n.forceMount, ...t } = e, o = D(C, e.__scopeDialog);
    return /* @__PURE__ */ l.jsx(O, { present: s || o.open, children: o.modal ? /* @__PURE__ */ l.jsx(ce, { ...t, ref: r }) : /* @__PURE__ */ l.jsx(le, { ...t, ref: r }) });
  }, "DialogContent")
), ce = /* @__PURE__ */ i.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, r) {
    const n = D(C, e.__scopeDialog), s = i.useRef(null), t = y(r, n.contentRef, s);
    return i.useEffect(() => {
      const o = s.current;
      if (o) {
        const c = o.ownerDocument;
        return K(/* @__PURE__ */ new Set([o]), c.body);
      }
    }, []), /* @__PURE__ */ l.jsx(
      M,
      {
        ...e,
        ref: t,
        trapFocus: n.open,
        disableOutsidePointerEvents: n.open,
        onCloseAutoFocus: v(e.onCloseAutoFocus, (o) => {
          o.preventDefault(), n.triggerRef.current?.focus();
        }),
        onPointerDownOutside: v(e.onPointerDownOutside, (o) => {
          const c = o.detail.originalEvent, g = c.button === 0 && c.ctrlKey === !0;
          (c.button === 2 || g) && o.preventDefault();
        }),
        onFocusOutside: v(
          e.onFocusOutside,
          (o) => o.preventDefault()
        )
      }
    );
  }, "DialogContentModal")
), le = /* @__PURE__ */ i.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, r) {
    const n = D(C, e.__scopeDialog), s = i.useRef(!1), t = i.useRef(!1);
    return /* @__PURE__ */ l.jsx(
      M,
      {
        ...e,
        ref: r,
        trapFocus: !1,
        disableOutsidePointerEvents: !1,
        onCloseAutoFocus: (o) => {
          e.onCloseAutoFocus?.(o), o.defaultPrevented || (s.current || n.triggerRef.current?.focus(), o.preventDefault()), s.current = !1, t.current = !1;
        },
        onInteractOutside: (o) => {
          e.onInteractOutside?.(o), o.defaultPrevented || (s.current = !0, o.detail.originalEvent.type === "pointerdown" && (t.current = !0));
          const c = o.target;
          n.triggerRef.current?.contains(c) && o.preventDefault(), o.detail.originalEvent.type === "focusin" && t.current && o.preventDefault();
        }
      }
    );
  }, "DialogContentNonModal")
), M = /* @__PURE__ */ i.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, r) {
    const {
      __scopeDialog: n,
      trapFocus: s,
      onOpenAutoFocus: t,
      onCloseAutoFocus: o,
      "aria-describedby": c,
      children: g,
      id: d,
      ...p
    } = e, u = D(C, n);
    oe();
    const { setContentId: m } = u;
    return P(() => (m(h(d) || void 0), () => m(void 0)), [d, m]), /* @__PURE__ */ l.jsx(W, { registry: u.branchRegistry, children: /* @__PURE__ */ l.jsx(
      X,
      {
        asChild: !0,
        loop: !0,
        trapped: s,
        branches: u.branchNodes,
        onMountAutoFocus: t,
        onUnmountAutoFocus: o,
        children: /* @__PURE__ */ l.jsx(
          $,
          {
            role: "dialog",
            id: u.contentId,
            "aria-labelledby": u.titlePresent ? u.titleId : void 0,
            "aria-describedby": u.descriptionPresent ? F(c, ...u.descriptionIds) : c,
            "data-state": x(u.open),
            ...p,
            ref: r,
            deferPointerDownOutside: !0,
            onDismiss: () => u.onOpenChange(!1),
            children: g
          }
        )
      }
    ) });
  }, "DialogContentImpl")
), je = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ f(function(e, r) {
    const { __scopeDialog: n, id: s, ...t } = e, o = D("DialogTitle", n), { setTitleCount: c, setTitleId: g } = o;
    return P(() => (c((d) => d + 1), () => c((d) => d - 1)), [c]), P(() => (g(h(s) || void 0), () => g(void 0)), [s, g]), /* @__PURE__ */ l.jsx(R.h2, { id: o.titleId, ...t, ref: r });
  }, "DialogTitle")
), we = /* @__PURE__ */ i.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ f(function(e, r) {
    const { __scopeDialog: n, id: s, ...t } = e, o = D("DialogDescription", n), { setDescriptionIds: c } = o, g = b(), d = h(s) || g;
    return P(() => (c((p) => {
      if (p.has(d))
        return p;
      const u = new Set(p);
      return u.add(d), u;
    }), () => {
      c((p) => {
        const u = new Set(p);
        return u.delete(d), u.size === p.size ? p : u;
      });
    }), [c, d]), /* @__PURE__ */ l.jsx(R.p, { id: d, ...t, ref: r });
  }, "DialogDescription")
), ue = "DialogClose", Ee = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ f(function(e, r) {
    const { __scopeDialog: n, ...s } = e, t = D(ue, n);
    return /* @__PURE__ */ l.jsx(
      R.button,
      {
        type: "button",
        ...s,
        ref: r,
        onClick: v(e.onClick, () => t.onOpenChange(!1))
      }
    );
  }, "DialogClose")
);
function F(...a) {
  const e = /* @__PURE__ */ new Set();
  for (const r of a)
    if (typeof r == "string")
      for (const n of r.trim().split(/\s+/))
        n && e.add(n);
  return e.size > 0 ? Array.from(e).join(" ") : void 0;
}
f(F, "concatAriaDescribedby");
function x(a) {
  return a ? "open" : "closed";
}
f(x, "getState");
function h(a) {
  return typeof a == "number" ? String(a) : a;
}
f(h, "toValidId");
export {
  Ie as D,
  Oe as a,
  Se as b,
  Ee as c,
  je as d,
  we as e,
  _e as f,
  ye as g,
  be as h
};
