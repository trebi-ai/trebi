import { j as u } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as t } from "../chunks/index-C_rwqks3.js";
import { c as U } from "../chunks/index-DEj0I9he.js";
import { u as N } from "../chunks/index-BSvZTj9C.js";
import { c as z } from "../chunks/index-sLkLg841.js";
import { u as D } from "../chunks/index-ODB4lp5p.js";
import { u as G } from "../chunks/index-Ba_LEihu.js";
import { P as I } from "../chunks/index-bauLLrWA.js";
import { cn as W } from "../lib/utils.js";
var X = Object.defineProperty, k = (n, o) => X(n, "name", { value: o, configurable: !0 }), j = "Switch", [$, fe] = z(j), [J, y] = $(j);
function q(n) {
  const {
    __scopeSwitch: o,
    checked: a,
    children: c,
    defaultChecked: d,
    disabled: s,
    form: e,
    name: r,
    onCheckedChange: h,
    required: l,
    value: w = "on",
    // @ts-expect-error
    internal_do_not_use_render: m
  } = n, [p, C] = D({
    prop: a,
    defaultProp: d ?? !1,
    onChange: h,
    caller: j
  }), [b, x] = t.useState(null), [R, _] = t.useState(null), [i, f] = t.useState(null), g = b ? !!e || !!b.closest("form") : (
    // We set this to true by default so that events bubble to forms without JS (SSR)
    !0
  ), v = {
    checked: p,
    setChecked: C,
    disabled: s,
    control: b,
    setControl: x,
    name: r,
    form: e,
    value: w,
    userClick: i,
    onUserClick: f,
    required: l,
    defaultChecked: d,
    isFormControl: g,
    bubbleInput: R,
    setBubbleInput: _
  };
  return /* @__PURE__ */ u.jsx(J, { scope: o, ...v, children: M(m) ? m(v) : c });
}
k(q, "SwitchProvider");
var K = "SwitchTrigger", Q = /* @__PURE__ */ t.forwardRef(
  /* @__PURE__ */ k(function({ __scopeSwitch: o, onClick: a, ...c }, d) {
    const {
      control: s,
      form: e,
      value: r,
      disabled: h,
      checked: l,
      required: w,
      setControl: m,
      setChecked: p,
      onUserClick: C,
      isFormControl: b,
      bubbleInput: x
    } = y(K, o), R = N(d, m), _ = t.useRef(l);
    return t.useEffect(() => {
      const i = e ? s?.ownerDocument.getElementById(e) : s?.form;
      if (i instanceof HTMLFormElement) {
        const f = /* @__PURE__ */ k(() => p(_.current), "reset");
        return i.addEventListener("reset", f), () => i.removeEventListener("reset", f);
      }
    }, [s, e, p]), /* @__PURE__ */ u.jsx(
      I.button,
      {
        type: "button",
        role: "switch",
        "aria-checked": l,
        "aria-required": w,
        "data-state": T(l),
        "data-disabled": h ? "" : void 0,
        disabled: h,
        value: r,
        ...c,
        ref: R,
        onClick: U(a, (i) => {
          const f = i.isPropagationStopped();
          C({ requestedChecked: !l, hasConsumerStoppedPropagation: f }), p((g) => !g), x && b && (f || i.stopPropagation());
        })
      }
    );
  }, "SwitchTrigger")
), F = /* @__PURE__ */ t.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ k(function(o, a) {
    const {
      __scopeSwitch: c,
      name: d,
      checked: s,
      defaultChecked: e,
      required: r,
      disabled: h,
      value: l,
      onCheckedChange: w,
      form: m,
      ...p
    } = o;
    return /* @__PURE__ */ u.jsx(
      q,
      {
        __scopeSwitch: c,
        checked: s,
        defaultChecked: e,
        disabled: h,
        required: r,
        onCheckedChange: w,
        name: d,
        form: m,
        value: l,
        internal_do_not_use_render: ({ isFormControl: C }) => /* @__PURE__ */ u.jsxs(u.Fragment, { children: [
          /* @__PURE__ */ u.jsx(
            Q,
            {
              ...p,
              ref: a,
              __scopeSwitch: c
            }
          ),
          C && /* @__PURE__ */ u.jsx(
            ee,
            {
              __scopeSwitch: c
            }
          )
        ] })
      }
    );
  }, "Switch")
), V = "SwitchThumb", Y = /* @__PURE__ */ t.forwardRef(
  /* @__PURE__ */ k(function(o, a) {
    const { __scopeSwitch: c, ...d } = o, s = y(V, c);
    return /* @__PURE__ */ u.jsx(
      I.span,
      {
        "data-state": T(s.checked),
        "data-disabled": s.disabled ? "" : void 0,
        ...d,
        ref: a
      }
    );
  }, "SwitchThumb")
), Z = "SwitchBubbleInput", ee = /* @__PURE__ */ t.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ k(function({ __scopeSwitch: o, onClick: a, ...c }, d) {
    const {
      control: s,
      userClick: e,
      checked: r,
      defaultChecked: h,
      required: l,
      disabled: w,
      name: m,
      value: p,
      form: C,
      bubbleInput: b,
      setBubbleInput: x
    } = y(Z, o), R = N(d, x), _ = G(s), i = t.useRef(!1), f = t.useRef(r), g = t.useRef(e), v = t.useRef(null);
    t.useEffect(() => {
      const S = b;
      if (!S) return;
      const L = window.HTMLInputElement.prototype, P = Object.getOwnPropertyDescriptor(
        L,
        "checked"
      ).set;
      if (!P)
        return;
      const E = f.current !== r;
      f.current = r;
      const A = e !== null && e !== g.current;
      if (g.current = e, A)
        v.current = E ? null : e, E && P.call(S, r), S.dispatchEvent(
          new Event("click", { bubbles: !e.hasConsumerStoppedPropagation })
        );
      else if (E) {
        const B = v.current;
        v.current = null;
        const O = B?.requestedChecked === r;
        i.current = !0, P.call(S, r), S.dispatchEvent(
          new Event("click", {
            bubbles: !(O && B.hasConsumerStoppedPropagation)
          })
        ), i.current = !1;
      }
    }, [b, r, e]);
    const H = t.useRef(r);
    return /* @__PURE__ */ u.jsx(
      I.input,
      {
        type: "checkbox",
        "aria-hidden": !0,
        defaultChecked: h ?? H.current,
        required: l,
        disabled: w,
        name: m,
        value: p,
        form: C,
        ...c,
        tabIndex: -1,
        ref: R,
        onClick: U(a, (S) => {
          i.current && S.stopPropagation();
        }),
        style: {
          ...c.style,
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
  }, "SwitchBubbleInput")
);
function M(n) {
  return typeof n == "function";
}
k(M, "isFunction");
function T(n) {
  return n ? "checked" : "unchecked";
}
k(T, "getState");
const te = t.forwardRef(({ className: n, ...o }, a) => /* @__PURE__ */ u.jsx(
  F,
  {
    className: W(
      "peer inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full border-2 border-transparent shadow-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background disabled:cursor-not-allowed disabled:opacity-50 data-[state=checked]:bg-primary data-[state=unchecked]:bg-input",
      n
    ),
    ...o,
    ref: a,
    children: /* @__PURE__ */ u.jsx(Y, { className: "pointer-events-none block h-4 w-4 rounded-full bg-background shadow-lg ring-0 transition-transform data-[state=checked]:translate-x-4 data-[state=unchecked]:translate-x-0" })
  }
));
te.displayName = F.displayName;
export {
  te as Switch
};
