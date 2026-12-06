import { j as s } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as o } from "../chunks/index-C_rwqks3.js";
import { u as M } from "../chunks/index-BSvZTj9C.js";
import { c as G } from "../chunks/index-sLkLg841.js";
import { c as w } from "../chunks/index-DEj0I9he.js";
import { u as K } from "../chunks/index-ODB4lp5p.js";
import { u as X } from "../chunks/index-Ba_LEihu.js";
import { P as $ } from "../chunks/index-A6qzY5Pl.js";
import { P as S } from "../chunks/index-bauLLrWA.js";
import { cn as q } from "../lib/utils.js";
import { C as J } from "../chunks/check-qk0g5Ryk.js";
var Q = Object.defineProperty, k = (r, c) => Q(r, "name", { value: c, configurable: !0 }), N = "Checkbox", [V, Ce] = G(N), [W, B] = V(N);
function A(r) {
  const {
    __scopeCheckbox: c,
    checked: u,
    children: a,
    defaultChecked: l,
    disabled: p,
    form: e,
    name: t,
    onCheckedChange: C,
    required: i,
    value: g = "on",
    // @ts-expect-error
    internal_do_not_use_render: m
  } = r, [h, v] = K({
    prop: u,
    defaultProp: l ?? !1,
    onChange: C,
    caller: N
  }), [x, _] = o.useState(null), [E, I] = o.useState(null), [n, f] = o.useState(null), P = x ? !!e || !!x.closest("form") : (
    // We set this to true by default so that events bubble to forms without JS (SSR)
    !0
  ), R = {
    checked: h,
    disabled: p,
    setChecked: v,
    control: x,
    setControl: _,
    name: t,
    form: e,
    value: g,
    userClick: n,
    onUserClick: f,
    required: i,
    defaultChecked: d(l) ? !1 : l,
    isFormControl: P,
    bubbleInput: E,
    setBubbleInput: I
  };
  return /* @__PURE__ */ s.jsx(
    W,
    {
      scope: c,
      ...R,
      children: O(m) ? m(R) : a
    }
  );
}
k(A, "CheckboxProvider");
var Y = "CheckboxTrigger", Z = /* @__PURE__ */ o.forwardRef(
  /* @__PURE__ */ k(function({ __scopeCheckbox: c, onKeyDown: u, onClick: a, ...l }, p) {
    const {
      control: e,
      value: t,
      disabled: C,
      checked: i,
      required: g,
      setControl: m,
      setChecked: h,
      onUserClick: v,
      isFormControl: x,
      bubbleInput: _
    } = B(Y, c), E = M(p, m), I = o.useRef(i);
    return o.useEffect(() => {
      const n = e?.form;
      if (n) {
        const f = /* @__PURE__ */ k(() => h(I.current), "reset");
        return n.addEventListener("reset", f), () => n.removeEventListener("reset", f);
      }
    }, [e, h]), /* @__PURE__ */ s.jsx(
      S.button,
      {
        type: "button",
        role: "checkbox",
        "aria-checked": d(i) ? "mixed" : i,
        "aria-required": g,
        "data-state": U(i),
        "data-disabled": C ? "" : void 0,
        disabled: C,
        value: t,
        ...l,
        ref: E,
        onKeyDown: w(u, (n) => {
          n.key === "Enter" && n.preventDefault();
        }),
        onClick: w(a, (n) => {
          const f = n.isPropagationStopped();
          v({
            requestedChecked: d(i) ? !0 : !i,
            hasConsumerStoppedPropagation: f
          }), h((P) => d(P) ? !0 : !P), _ && x && (f || n.stopPropagation());
        })
      }
    );
  }, "CheckboxTrigger")
), F = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ k(function(c, u) {
    const {
      __scopeCheckbox: a,
      name: l,
      checked: p,
      defaultChecked: e,
      required: t,
      disabled: C,
      value: i,
      onCheckedChange: g,
      form: m,
      ...h
    } = c;
    return /* @__PURE__ */ s.jsx(
      A,
      {
        __scopeCheckbox: a,
        checked: p,
        defaultChecked: e,
        disabled: C,
        required: t,
        onCheckedChange: g,
        name: l,
        form: m,
        value: i,
        internal_do_not_use_render: ({ isFormControl: v }) => /* @__PURE__ */ s.jsxs(s.Fragment, { children: [
          /* @__PURE__ */ s.jsx(
            Z,
            {
              ...h,
              ref: u,
              __scopeCheckbox: a
            }
          ),
          v && /* @__PURE__ */ s.jsx(
            oe,
            {
              __scopeCheckbox: a
            }
          )
        ] })
      }
    );
  }, "Checkbox")
), ee = "CheckboxIndicator", te = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ k(function(c, u) {
    const { __scopeCheckbox: a, forceMount: l, ...p } = c, e = B(ee, a);
    return /* @__PURE__ */ s.jsx(
      $,
      {
        present: l || d(e.checked) || e.checked === !0,
        children: /* @__PURE__ */ s.jsx(
          S.span,
          {
            "data-state": U(e.checked),
            "data-disabled": e.disabled ? "" : void 0,
            ...p,
            ref: u,
            style: { pointerEvents: "none", ...c.style }
          }
        )
      }
    );
  }, "CheckboxIndicator")
), re = "CheckboxBubbleInput", oe = /* @__PURE__ */ o.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ k(function({ __scopeCheckbox: c, onClick: u, ...a }, l) {
    const {
      control: p,
      userClick: e,
      checked: t,
      defaultChecked: C,
      required: i,
      disabled: g,
      name: m,
      value: h,
      form: v,
      bubbleInput: x,
      setBubbleInput: _
    } = B(re, c), E = M(l, _), I = X(p), n = o.useRef(!1), f = o.useRef(t), P = o.useRef(e), R = o.useRef(null);
    o.useEffect(() => {
      const b = x;
      if (!b) return;
      const L = window.HTMLInputElement.prototype, y = Object.getOwnPropertyDescriptor(
        L,
        "checked"
      ).set;
      if (!y) return;
      const j = f.current !== t;
      f.current = t;
      const H = e !== null && e !== P.current;
      if (P.current = e, H)
        R.current = j ? null : e, j && (b.indeterminate = d(t), y.call(b, d(t) ? !1 : t)), b.dispatchEvent(
          new Event("click", { bubbles: !e.hasConsumerStoppedPropagation })
        );
      else if (j) {
        const T = R.current;
        R.current = null;
        const z = T?.requestedChecked === t;
        n.current = !0, b.indeterminate = d(t), y.call(b, d(t) ? !1 : t), b.dispatchEvent(
          new Event("click", {
            bubbles: !(z && T.hasConsumerStoppedPropagation)
          })
        ), n.current = !1;
      }
    }, [x, t, e]);
    const D = o.useRef(d(t) ? !1 : t);
    return /* @__PURE__ */ s.jsx(
      S.input,
      {
        type: "checkbox",
        "aria-hidden": !0,
        defaultChecked: C ?? D.current,
        required: i,
        disabled: g,
        name: m,
        value: h,
        form: v,
        ...a,
        tabIndex: -1,
        ref: E,
        onClick: w(u, (b) => {
          n.current && b.stopPropagation();
        }),
        style: {
          ...a.style,
          ...I,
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
  }, "CheckboxBubbleInput")
);
function O(r) {
  return typeof r == "function";
}
k(O, "isFunction");
function d(r) {
  return r === "indeterminate";
}
k(d, "isIndeterminate");
function U(r) {
  return d(r) ? "indeterminate" : r ? "checked" : "unchecked";
}
k(U, "getState");
const ne = o.forwardRef(({ className: r, ...c }, u) => /* @__PURE__ */ s.jsx(
  F,
  {
    ref: u,
    className: q(
      "peer h-4 w-4 shrink-0 rounded-sm border border-primary shadow focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:bg-primary data-[state=checked]:text-primary-foreground",
      r
    ),
    ...c,
    children: /* @__PURE__ */ s.jsx(te, { className: q("flex items-center justify-center text-current"), children: /* @__PURE__ */ s.jsx(J, { className: "h-4 w-4" }) })
  }
));
ne.displayName = F.displayName;
export {
  ne as Checkbox
};
