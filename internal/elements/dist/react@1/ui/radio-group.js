import { j as i } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as n } from "../chunks/index-C_rwqks3.js";
import { c as E } from "../chunks/index-DEj0I9he.js";
import { u as P } from "../chunks/index-BSvZTj9C.js";
import { c as B } from "../chunks/index-sLkLg841.js";
import { P as w } from "../chunks/index-bauLLrWA.js";
import { c as M, R as J, a as Q } from "../chunks/index-Dxhvt9S0.js";
import { u as Z } from "../chunks/index-ODB4lp5p.js";
import { u as ee } from "../chunks/index-xY0J6lNf.js";
import { u as oe } from "../chunks/index-Ba_LEihu.js";
import { P as re } from "../chunks/index-A6qzY5Pl.js";
import { cn as L } from "../lib/utils.js";
import { C as te } from "../chunks/circle-D6ahKT66.js";
var ne = Object.defineProperty, u = (s, o) => ne(s, "name", { value: o, configurable: !0 }), O = "Radio", [ae, K] = B(O), [ie, y] = ae(O);
function q(s) {
  const {
    __scopeRadio: o,
    checked: r = !1,
    children: a,
    disabled: c,
    form: t,
    name: e,
    onCheck: p,
    required: R,
    value: m = "on",
    // @ts-expect-error
    internal_do_not_use_render: v
  } = s, [f, l] = n.useState(null), [b, d] = n.useState(null), [I, _] = n.useState(null), C = f ? !!t || !!f.closest("form") : (
    // We set this to true by default so that events bubble to forms without JS (SSR)
    !0
  ), g = {
    checked: r,
    disabled: c,
    required: R,
    name: e,
    form: t,
    value: m,
    control: f,
    setControl: l,
    userClick: I,
    onUserClick: _,
    isFormControl: C,
    bubbleInput: b,
    setBubbleInput: d,
    onCheck: /* @__PURE__ */ u(() => p?.(), "onCheck")
  };
  return /* @__PURE__ */ i.jsx(ie, { scope: o, ...g, children: V(v) ? v(g) : a });
}
u(q, "RadioProvider");
var se = "RadioTrigger", ce = /* @__PURE__ */ n.forwardRef(
  /* @__PURE__ */ u(function({ __scopeRadio: o, onClick: r, ...a }, c) {
    const {
      checked: t,
      disabled: e,
      value: p,
      setControl: R,
      onCheck: m,
      onUserClick: v,
      isFormControl: f,
      bubbleInput: l
    } = y(se, o), b = P(c, R);
    return /* @__PURE__ */ i.jsx(
      w.button,
      {
        type: "button",
        role: "radio",
        "aria-checked": t,
        "data-state": F(t),
        "data-disabled": e ? "" : void 0,
        disabled: e,
        value: p,
        ...a,
        ref: b,
        onClick: E(r, (d) => {
          const I = d.isPropagationStopped();
          t || (v({ hasConsumerStoppedPropagation: I }), m()), l && f && (I || d.stopPropagation());
        })
      }
    );
  }, "RadioTrigger")
), de = "RadioIndicator", ue = /* @__PURE__ */ n.forwardRef(
  /* @__PURE__ */ u(function(o, r) {
    const { __scopeRadio: a, forceMount: c, ...t } = o, e = y(de, a);
    return /* @__PURE__ */ i.jsx(re, { present: c || e.checked, children: /* @__PURE__ */ i.jsx(
      w.span,
      {
        "data-state": F(e.checked),
        "data-disabled": e.disabled ? "" : void 0,
        ...t,
        ref: r
      }
    ) });
  }, "RadioIndicator")
), le = "RadioBubbleInput", pe = /* @__PURE__ */ n.forwardRef(
  /* @__PURE__ */ u(function({ __scopeRadio: o, onClick: r, ...a }, c) {
    const {
      control: t,
      checked: e,
      required: p,
      disabled: R,
      name: m,
      value: v,
      form: f,
      bubbleInput: l,
      setBubbleInput: b,
      userClick: d
    } = y(le, o), I = P(c, b), _ = oe(t), C = n.useRef(!1), g = n.useRef(e), G = n.useRef(d), k = n.useRef(null);
    n.useEffect(() => {
      const h = l;
      if (!h) return;
      const x = window.HTMLInputElement.prototype, A = Object.getOwnPropertyDescriptor(
        x,
        "checked"
      ).set;
      if (!A) return;
      const T = g.current !== e;
      g.current = e;
      const X = d !== null && d !== G.current;
      if (G.current = d, X)
        k.current = T ? null : d, T && A.call(h, e), h.dispatchEvent(
          new Event("click", { bubbles: !d.hasConsumerStoppedPropagation })
        );
      else if (T) {
        const U = k.current;
        k.current = null;
        const Y = e && U !== null;
        C.current = !0, A.call(h, e), h.dispatchEvent(
          new Event("click", {
            bubbles: !(Y && U.hasConsumerStoppedPropagation)
          })
        ), C.current = !1;
      }
    }, [l, e, d]);
    const j = n.useRef(e);
    return /* @__PURE__ */ i.jsx(
      w.input,
      {
        type: "radio",
        "aria-hidden": !0,
        defaultChecked: j.current,
        required: p,
        disabled: R,
        name: m,
        value: v,
        form: f,
        ...a,
        tabIndex: -1,
        ref: I,
        onClick: E(r, (h) => {
          C.current && h.stopPropagation();
        }),
        style: {
          ...a.style,
          ..._,
          position: "absolute",
          pointerEvents: "none",
          opacity: 0,
          margin: 0,
          // We transform because the input is absolutely positioned but we have
          // rendered it **after** the button. This pulls it back to sit on top
          // of the button.
          transform: "translateX(-100%)"
        }
      }
    );
  }, "RadioBubbleInput")
);
function V(s) {
  return typeof s == "function";
}
u(V, "isFunction");
function F(s) {
  return s ? "checked" : "unchecked";
}
u(F, "getState");
var fe = ["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"], D = "RadioGroup", [Re, Ue] = B(D, [
  M,
  K
]), H = M(), S = K(), [me, ve] = Re(D), z = /* @__PURE__ */ n.forwardRef(
  /* @__PURE__ */ u(function(o, r) {
    const {
      __scopeRadioGroup: a,
      name: c,
      form: t,
      defaultValue: e,
      value: p,
      required: R = !1,
      disabled: m = !1,
      orientation: v,
      dir: f,
      loop: l = !0,
      onValueChange: b,
      ...d
    } = o, I = H(a), _ = ee(f), [C, g] = Z({
      prop: p,
      defaultProp: e ?? null,
      onChange: b,
      caller: D
    }), [G, k] = n.useState(null), j = P(r, k), h = n.useRef(C);
    return n.useEffect(() => {
      const x = t ? G?.ownerDocument.getElementById(t) : G?.closest("form");
      if (x instanceof HTMLFormElement) {
        const N = /* @__PURE__ */ u(() => g(h.current), "reset");
        return x.addEventListener("reset", N), () => x.removeEventListener("reset", N);
      }
    }, [G, t, g]), /* @__PURE__ */ i.jsx(
      me,
      {
        scope: a,
        name: c,
        form: t,
        required: R,
        disabled: m,
        value: C,
        onValueChange: g,
        children: /* @__PURE__ */ i.jsx(
          J,
          {
            asChild: !0,
            ...I,
            orientation: v,
            dir: _,
            loop: l,
            children: /* @__PURE__ */ i.jsx(
              w.div,
              {
                role: "radiogroup",
                "aria-required": R,
                "aria-orientation": v,
                "aria-disabled": m || void 0,
                "data-disabled": m ? "" : void 0,
                dir: _,
                ...d,
                ref: j
              }
            )
          }
        )
      }
    );
  }, "RadioGroup")
), be = "RadioGroupItemProvider", ge = "RadioGroupItemTrigger";
function $(s) {
  const {
    __scopeRadioGroup: o,
    value: r,
    disabled: a,
    children: c,
    // @ts-expect-error
    internal_do_not_use_render: t
  } = s, e = ve(be, o), p = S(o), R = e.disabled || a;
  return /* @__PURE__ */ i.jsx(
    q,
    {
      ...p,
      checked: e.value === r,
      disabled: R,
      required: e.required,
      name: e.name,
      form: e.form,
      value: r,
      onCheck: () => e.onValueChange(r),
      internal_do_not_use_render: t,
      children: c
    }
  );
}
u($, "RadioGroupItemProvider");
var he = /* @__PURE__ */ n.forwardRef(/* @__PURE__ */ u(function(o, r) {
  const { __scopeRadioGroup: a, ...c } = o, t = H(a), e = S(a), { checked: p, disabled: R } = y(ge, e.__scopeRadio), m = n.useRef(null), v = P(r, m), f = n.useRef(!1);
  return n.useEffect(() => {
    const l = /* @__PURE__ */ u((d) => {
      fe.includes(d.key) && (f.current = !0);
    }, "handleKeyDown"), b = /* @__PURE__ */ u(() => f.current = !1, "handleKeyUp");
    return document.addEventListener("keydown", l), document.addEventListener("keyup", b), () => {
      document.removeEventListener("keydown", l), document.removeEventListener("keyup", b);
    };
  }, []), /* @__PURE__ */ i.jsx(
    Q,
    {
      asChild: !0,
      ...t,
      focusable: !R,
      active: p,
      children: /* @__PURE__ */ i.jsx(
        ce,
        {
          ...e,
          ...c,
          ref: v,
          onKeyDown: E(c.onKeyDown, (l) => {
            l.key === "Enter" && l.preventDefault();
          }),
          onFocus: E(c.onFocus, () => {
            f.current && m.current?.click();
          })
        }
      )
    }
  );
}, "RadioGroupItemTrigger")), W = /* @__PURE__ */ n.forwardRef(
  /* @__PURE__ */ u(function(o, r) {
    const { __scopeRadioGroup: a, value: c, disabled: t, ...e } = o;
    return /* @__PURE__ */ i.jsx(
      $,
      {
        __scopeRadioGroup: a,
        value: c,
        disabled: t,
        internal_do_not_use_render: ({ isFormControl: p }) => /* @__PURE__ */ i.jsxs(i.Fragment, { children: [
          /* @__PURE__ */ i.jsx(
            he,
            {
              ...e,
              ref: r,
              __scopeRadioGroup: a
            }
          ),
          p && /* @__PURE__ */ i.jsx(
            Ie,
            {
              __scopeRadioGroup: a
            }
          )
        ] })
      }
    );
  }, "RadioGroupItem")
), Ie = /* @__PURE__ */ n.forwardRef(/* @__PURE__ */ u(function(o, r) {
  const { __scopeRadioGroup: a, ...c } = o, t = S(a);
  return /* @__PURE__ */ i.jsx(pe, { ...t, ...c, ref: r });
}, "RadioGroupItemBubbleInput")), Ce = /* @__PURE__ */ n.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ u(function(o, r) {
    const { __scopeRadioGroup: a, ...c } = o, t = S(a);
    return /* @__PURE__ */ i.jsx(ue, { ...t, ...c, ref: r });
  }, "RadioGroupIndicator")
);
const _e = n.forwardRef(({ className: s, ...o }, r) => /* @__PURE__ */ i.jsx(z, { className: L("grid gap-2", s), ...o, ref: r }));
_e.displayName = z.displayName;
const Ge = n.forwardRef(({ className: s, ...o }, r) => /* @__PURE__ */ i.jsx(
  W,
  {
    ref: r,
    className: L(
      "aspect-square h-4 w-4 rounded-full border border-primary text-primary shadow focus:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50",
      s
    ),
    ...o,
    children: /* @__PURE__ */ i.jsx(Ce, { className: "flex items-center justify-center", children: /* @__PURE__ */ i.jsx(te, { className: "h-3.5 w-3.5 fill-primary" }) })
  }
));
Ge.displayName = W.displayName;
export {
  _e as RadioGroup,
  Ge as RadioGroupItem
};
