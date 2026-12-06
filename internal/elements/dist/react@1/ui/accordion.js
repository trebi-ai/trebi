import { j as n } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as l } from "../chunks/index-C_rwqks3.js";
import { c as J } from "../chunks/index-sLkLg841.js";
import { c as Q } from "../chunks/index-D2C8Y_sK.js";
import { u as W } from "../chunks/index-BSvZTj9C.js";
import { c as X } from "../chunks/index-DEj0I9he.js";
import { u as H } from "../chunks/index-ODB4lp5p.js";
import { P as z } from "../chunks/index-bauLLrWA.js";
import { c as L, C as Z, b as oo, a as eo } from "../chunks/index-D0QanYtO.js";
import { u as ro } from "../chunks/index-OIpyeJGQ.js";
import { u as no } from "../chunks/index-xY0J6lNf.js";
import { cn as E } from "../lib/utils.js";
import { C as to } from "../chunks/chevron-down-utLL0CFJ.js";
var co = Object.defineProperty, p = (i, o) => co(i, "name", { value: o, configurable: !0 }), io = {
  Multiple: "multiple"
}, C = {
  Vertical: "vertical",
  Horizontal: "horizontal"
}, ao = {
  LTR: "ltr"
}, m = "Accordion", lo = ["Home", "End", "ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight"], [T, { useGetCollection: so, createCollectionScope: po }] = Q(m), [I, zo] = J(m, [
  po,
  L
]), V = L(), mo = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ p(function(o, t) {
    const { type: e, ...c } = o, a = c, r = c;
    return /* @__PURE__ */ n.jsx(T.Provider, { scope: o.__scopeAccordion, children: e === io.Multiple ? /* @__PURE__ */ n.jsx(xo, { ...r, ref: t }) : /* @__PURE__ */ n.jsx(Ao, { ...a, ref: t }) });
  }, "Accordion")
), [K, fo] = I(m), [$, uo] = I(
  m,
  { collapsible: !1 }
), Ao = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ p(function(o, t) {
    const {
      value: e,
      defaultValue: c,
      onValueChange: a = /* @__PURE__ */ p(() => {
      }, "onValueChange"),
      collapsible: r = !1,
      ...d
    } = o, [s, f] = H({
      prop: e,
      defaultProp: c ?? "",
      onChange: a,
      caller: m
    });
    return /* @__PURE__ */ n.jsx(
      K,
      {
        scope: o.__scopeAccordion,
        value: l.useMemo(() => s ? [s] : [], [s]),
        onItemOpen: f,
        onItemClose: l.useCallback(() => r && f(""), [r, f]),
        children: /* @__PURE__ */ n.jsx($, { scope: o.__scopeAccordion, collapsible: r, children: /* @__PURE__ */ n.jsx(G, { ...d, ref: t }) })
      }
    );
  }, "AccordionImplSingle")
), xo = /* @__PURE__ */ l.forwardRef(/* @__PURE__ */ p(function(o, t) {
  const {
    value: e,
    defaultValue: c,
    onValueChange: a = /* @__PURE__ */ p(() => {
    }, "onValueChange"),
    ...r
  } = o, [d, s] = H({
    prop: e,
    defaultProp: c ?? [],
    onChange: a,
    caller: m
  }), f = l.useCallback(
    (v) => s((A = []) => [...A, v]),
    [s]
  ), x = l.useCallback(
    (v) => s((A = []) => A.filter((w) => w !== v)),
    [s]
  );
  return /* @__PURE__ */ n.jsx(
    K,
    {
      scope: o.__scopeAccordion,
      value: d,
      onItemOpen: f,
      onItemClose: x,
      children: /* @__PURE__ */ n.jsx($, { scope: o.__scopeAccordion, collapsible: !0, children: /* @__PURE__ */ n.jsx(G, { ...r, ref: t }) })
    }
  );
}, "AccordionImplMultiple")), [vo, h] = I(m), G = /* @__PURE__ */ l.forwardRef(
  /* @__PURE__ */ p(function(o, t) {
    const {
      __scopeAccordion: e,
      disabled: c,
      dir: a,
      orientation: r = C.Vertical,
      ...d
    } = o, s = l.useRef(null), f = W(s, t), x = so(e), A = no(a) === ao.LTR, w = X(o.onKeyDown, (g) => {
      if (!lo.includes(g.key))
        return;
      const q = x(), B = g.target, _ = q.filter(([, y]) => !y.element.disabled), b = _.findIndex(([, y]) => y.element === B), k = _.size;
      if (b === -1)
        return;
      g.preventDefault();
      let u = b;
      const j = 0, P = k - 1, R = /* @__PURE__ */ p(() => {
        u = b + 1, u > P && (u = j);
      }, "moveNext"), N = /* @__PURE__ */ p(() => {
        u = b - 1, u < j && (u = P);
      }, "movePrev");
      switch (g.key) {
        case "Home":
          u = j;
          break;
        case "End":
          u = P;
          break;
        case "ArrowRight":
          r === C.Horizontal && (A ? R() : N());
          break;
        case "ArrowDown":
          r === C.Vertical && R();
          break;
        case "ArrowLeft":
          r === C.Horizontal && (A ? N() : R());
          break;
        case "ArrowUp":
          r === C.Vertical && N();
          break;
      }
      const F = u % k;
      _.at(F)?.element.focus();
    });
    return /* @__PURE__ */ n.jsx(
      vo,
      {
        scope: e,
        disabled: c,
        direction: a,
        orientation: r,
        children: /* @__PURE__ */ n.jsx(T.Slot, { scope: e, children: /* @__PURE__ */ n.jsx(
          z.div,
          {
            ...d,
            "data-orientation": r,
            ref: f,
            onKeyDown: c ? void 0 : w
          }
        ) })
      }
    );
  }, "AccordionImpl")
), S = "AccordionItem", [Co, D] = I(S), go = /* @__PURE__ */ l.forwardRef(
  /* @__PURE__ */ p(function(o, t) {
    const { __scopeAccordion: e, value: c, ...a } = o, r = h(S, e), d = fo(S, e), s = V(e), f = ro(), x = c && d.value.includes(c) || !1, v = r.disabled || o.disabled;
    return /* @__PURE__ */ n.jsx(
      Co,
      {
        scope: e,
        open: x,
        disabled: v,
        triggerId: f,
        children: /* @__PURE__ */ n.jsx(
          Z,
          {
            "data-orientation": r.orientation,
            "data-state": M(x),
            ...s,
            ...a,
            ref: t,
            disabled: v,
            open: x,
            onOpenChange: (A) => {
              A ? d.onItemOpen(c) : d.onItemClose(c);
            }
          }
        )
      }
    );
  }, "AccordionItem")
), bo = "AccordionHeader", Io = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ p(function(o, t) {
    const { __scopeAccordion: e, ...c } = o, a = h(m, e), r = D(bo, e);
    return /* @__PURE__ */ n.jsx(
      z.h3,
      {
        "data-orientation": a.orientation,
        "data-state": M(r.open),
        "data-disabled": r.disabled ? "" : void 0,
        ...c,
        ref: t
      }
    );
  }, "AccordionHeader")
), O = "AccordionTrigger", U = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ p(function(o, t) {
    const { __scopeAccordion: e, ...c } = o, a = h(m, e), r = D(O, e), d = uo(O, e), s = V(e);
    return /* @__PURE__ */ n.jsx(T.ItemSlot, { scope: e, children: /* @__PURE__ */ n.jsx(
      oo,
      {
        "aria-disabled": r.open && !d.collapsible || void 0,
        "data-orientation": a.orientation,
        id: r.triggerId,
        ...s,
        ...c,
        ref: t
      }
    ) });
  }, "AccordionTrigger")
), ho = "AccordionContent", Y = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ p(function(o, t) {
    const { __scopeAccordion: e, ...c } = o, a = h(m, e), r = D(ho, e), d = V(e);
    return /* @__PURE__ */ n.jsx(
      eo,
      {
        role: "region",
        "aria-labelledby": r.triggerId,
        "data-orientation": a.orientation,
        ...d,
        ...c,
        ref: t,
        style: {
          "--radix-accordion-content-height": "var(--radix-collapsible-content-height)",
          "--radix-accordion-content-width": "var(--radix-collapsible-content-width)",
          ...o.style
        }
      }
    );
  }, "AccordionContent")
);
function M(i) {
  return i ? "open" : "closed";
}
p(M, "getState");
const Lo = mo, wo = l.forwardRef(({ className: i, ...o }, t) => /* @__PURE__ */ n.jsx(go, { ref: t, className: E("border-b", i), ...o }));
wo.displayName = "AccordionItem";
const _o = l.forwardRef(({ className: i, children: o, ...t }, e) => /* @__PURE__ */ n.jsx(Io, { className: "flex", children: /* @__PURE__ */ n.jsxs(
  U,
  {
    ref: e,
    className: E(
      "flex flex-1 items-center justify-between py-4 text-left text-sm font-medium transition-all hover:underline [&[data-state=open]>svg]:rotate-180",
      i
    ),
    ...t,
    children: [
      o,
      /* @__PURE__ */ n.jsx(to, { className: "h-4 w-4 shrink-0 text-muted-foreground transition-transform duration-200" })
    ]
  }
) }));
_o.displayName = U.displayName;
const jo = l.forwardRef(({ className: i, children: o, ...t }, e) => /* @__PURE__ */ n.jsx(
  Y,
  {
    ref: e,
    className: "overflow-hidden text-sm data-[state=closed]:animate-accordion-up data-[state=open]:animate-accordion-down",
    ...t,
    children: /* @__PURE__ */ n.jsx("div", { className: E("pb-4 pt-0", i), children: o })
  }
));
jo.displayName = Y.displayName;
export {
  Lo as Accordion,
  jo as AccordionContent,
  wo as AccordionItem,
  _o as AccordionTrigger
};
