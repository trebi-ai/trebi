import { j as c } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as l } from "../chunks/index-C_rwqks3.js";
import { c as T } from "../chunks/index-DEj0I9he.js";
import { c as P } from "../chunks/index-sLkLg841.js";
import { c as R, R as M, a as E } from "../chunks/index-Dxhvt9S0.js";
import { P as F } from "../chunks/index-A6qzY5Pl.js";
import { P as p } from "../chunks/index-bauLLrWA.js";
import { u as S } from "../chunks/index-xY0J6lNf.js";
import { u as k } from "../chunks/index-ODB4lp5p.js";
import { u as G } from "../chunks/index-OIpyeJGQ.js";
import { cn as x } from "../lib/utils.js";
var $ = Object.defineProperty, m = (t, e) => $(t, "name", { value: e, configurable: !0 }), _ = {
  Automatic: "automatic",
  Manual: "manual"
}, C = "Tabs", [D, ne] = P(C, [
  R
]), j = R(), [V, h] = D(C), L = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ m(function(e, r) {
    const {
      __scopeTabs: u,
      value: o,
      onValueChange: i,
      defaultValue: d,
      orientation: n = "horizontal",
      dir: f,
      activationMode: g = _.Automatic,
      ...v
    } = e, s = S(f), [a, b] = k({
      prop: o,
      onChange: i,
      defaultProp: d ?? "",
      caller: C
    });
    return /* @__PURE__ */ c.jsx(
      V,
      {
        scope: u,
        baseId: G(),
        value: a,
        onValueChange: b,
        orientation: n,
        dir: s,
        activationMode: g,
        children: /* @__PURE__ */ c.jsx(
          p.div,
          {
            dir: s,
            "data-orientation": n,
            ...v,
            ref: r
          }
        )
      }
    );
  }, "Tabs")
), K = "TabsList", A = /* @__PURE__ */ l.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ m(function(e, r) {
    const { __scopeTabs: u, loop: o = !0, ...i } = e, d = h(K, u), n = j(u);
    return /* @__PURE__ */ c.jsx(
      M,
      {
        asChild: !0,
        ...n,
        orientation: d.orientation,
        dir: d.dir,
        loop: o,
        children: /* @__PURE__ */ c.jsx(
          p.div,
          {
            role: "tablist",
            "aria-orientation": d.orientation,
            ...i,
            ref: r
          }
        )
      }
    );
  }, "TabsList")
), B = "TabsTrigger", N = /* @__PURE__ */ l.forwardRef(
  /* @__PURE__ */ m(function(e, r) {
    const { __scopeTabs: u, value: o, disabled: i = !1, ...d } = e, n = h(B, u), f = j(u), g = y(n.baseId, o), v = I(n.baseId, o), s = o === n.value;
    return /* @__PURE__ */ c.jsx(
      E,
      {
        asChild: !0,
        ...f,
        focusable: !i,
        active: s,
        children: /* @__PURE__ */ c.jsx(
          p.button,
          {
            type: "button",
            role: "tab",
            "aria-selected": s,
            "aria-controls": v,
            "data-state": s ? "active" : "inactive",
            "data-disabled": i ? "" : void 0,
            disabled: i,
            id: g,
            ...d,
            ref: r,
            onMouseDown: T(e.onMouseDown, (a) => {
              !i && a.button === 0 && a.ctrlKey === !1 ? (a.currentTarget.focus(), n.onValueChange(o)) : a.preventDefault();
            }),
            onKeyDown: T(e.onKeyDown, (a) => {
              i || a.target !== a.currentTarget || [" ", "Enter"].includes(a.key) && n.onValueChange(o);
            }),
            onFocus: T(e.onFocus, () => {
              const a = n.activationMode !== _.Manual;
              !s && !i && a && n.onValueChange(o);
            })
          }
        )
      }
    );
  }, "TabsTrigger")
), O = "TabsContent", w = /* @__PURE__ */ l.forwardRef(
  /* @__PURE__ */ m(function(e, r) {
    const { __scopeTabs: u, value: o, forceMount: i, children: d, ...n } = e, f = h(O, u), g = y(f.baseId, o), v = I(f.baseId, o), s = o === f.value, a = l.useRef(s);
    return l.useEffect(() => {
      const b = requestAnimationFrame(() => a.current = !1);
      return () => cancelAnimationFrame(b);
    }, []), /* @__PURE__ */ c.jsx(F, { present: i || s, children: ({ present: b }) => /* @__PURE__ */ c.jsx(
      p.div,
      {
        "data-state": s ? "active" : "inactive",
        "data-orientation": f.orientation,
        role: "tabpanel",
        "aria-labelledby": g,
        hidden: !b,
        id: v,
        tabIndex: 0,
        ...n,
        ref: r,
        style: {
          ...e.style,
          animationDuration: a.current ? "0s" : void 0
        },
        children: b && d
      }
    ) });
  }, "TabsContent")
);
function y(t, e) {
  return `${t}-trigger-${e}`;
}
m(y, "makeTriggerId");
function I(t, e) {
  return `${t}-content-${e}`;
}
m(I, "makeContentId");
const re = L, q = l.forwardRef(({ className: t, ...e }, r) => /* @__PURE__ */ c.jsx(
  A,
  {
    ref: r,
    className: x(
      "inline-flex h-9 items-center justify-center rounded-lg bg-muted p-1 text-muted-foreground",
      t
    ),
    ...e
  }
));
q.displayName = A.displayName;
const z = l.forwardRef(({ className: t, ...e }, r) => /* @__PURE__ */ c.jsx(
  N,
  {
    ref: r,
    className: x(
      "inline-flex items-center justify-center whitespace-nowrap rounded-md px-3 py-1 text-sm font-medium ring-offset-background transition-all focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 disabled:pointer-events-none disabled:opacity-50 data-[state=active]:bg-background data-[state=active]:text-foreground data-[state=active]:shadow",
      t
    ),
    ...e
  }
));
z.displayName = N.displayName;
const H = l.forwardRef(({ className: t, ...e }, r) => /* @__PURE__ */ c.jsx(
  w,
  {
    ref: r,
    className: x(
      "mt-2 ring-offset-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2",
      t
    ),
    ...e
  }
));
H.displayName = w.displayName;
export {
  re as Tabs,
  H as TabsContent,
  q as TabsList,
  z as TabsTrigger
};
