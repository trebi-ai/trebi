import { j as u } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as c } from "../chunks/index-C_rwqks3.js";
import { c as $ } from "../chunks/index-sLkLg841.js";
import { P as g } from "../chunks/index-bauLLrWA.js";
import { cn as E } from "../lib/utils.js";
var j = Object.defineProperty, o = (r, e) => j(r, "name", { value: e, configurable: !0 }), x = "Progress", p = 100, [y, T] = $(x), [M, w] = y(x), P = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ o(function(e, i) {
    const {
      __scopeProgress: l,
      value: t = null,
      max: a,
      getValueLabel: h = b,
      ...V
    } = e;
    (a || a === 0) && !m(a) && console.error(N(`${a}`, "Progress"));
    const s = m(a) ? a : p;
    t !== null && !f(t, s) && console.error(I(`${t}`, "Progress"));
    const n = f(t, s) ? t : null, _ = d(n) ? h(n, s) : void 0;
    return /* @__PURE__ */ u.jsx(M, { scope: l, value: n, max: s, children: /* @__PURE__ */ u.jsx(
      g.div,
      {
        "aria-valuemax": s,
        "aria-valuemin": 0,
        "aria-valuenow": d(n) ? n : void 0,
        "aria-valuetext": _,
        role: "progressbar",
        "data-state": v(n, s),
        "data-value": n ?? void 0,
        "data-max": s,
        ...V,
        ref: i
      }
    ) });
  }, "Progress")
), R = "ProgressIndicator", S = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ o(function(e, i) {
    const { __scopeProgress: l, ...t } = e, a = w(R, l);
    return /* @__PURE__ */ u.jsx(
      g.div,
      {
        "data-state": v(a.value, a.max),
        "data-value": a.value ?? void 0,
        "data-max": a.max,
        ...t,
        ref: i
      }
    );
  }, "ProgressIndicator")
);
function b(r, e) {
  return `${Math.round(r / e * 100)}%`;
}
o(b, "defaultGetValueLabel");
function v(r, e) {
  return r == null ? "indeterminate" : r === e ? "complete" : "loading";
}
o(v, "getProgressState");
function d(r) {
  return typeof r == "number";
}
o(d, "isNumber");
function m(r) {
  return d(r) && !isNaN(r) && r > 0;
}
o(m, "isValidMaxNumber");
function f(r, e) {
  return d(r) && !isNaN(r) && r <= e && r >= 0;
}
o(f, "isValidValueNumber");
function N(r, e) {
  return `Invalid prop \`max\` of value \`${r}\` supplied to \`${e}\`. Only numbers greater than 0 are valid max values. Defaulting to \`${p}\`.`;
}
o(N, "getInvalidMaxError");
function I(r, e) {
  return `Invalid prop \`value\` of value \`${r}\` supplied to \`${e}\`. The \`value\` prop must be:
  - a positive number
  - less than the value passed to \`max\` (or ${p} if no \`max\` prop is set)
  - \`null\` or \`undefined\` if the progress is indeterminate.

Defaulting to \`null\`.`;
}
o(I, "getInvalidValueError");
const A = c.forwardRef(({ className: r, value: e, ...i }, l) => /* @__PURE__ */ u.jsx(
  P,
  {
    ref: l,
    className: E("relative h-2 w-full overflow-hidden rounded-full bg-primary/20", r),
    ...i,
    children: /* @__PURE__ */ u.jsx(
      S,
      {
        className: "h-full w-full flex-1 bg-primary transition-all",
        style: { transform: `translateX(-${100 - (e || 0)}%)` }
      }
    )
  }
));
A.displayName = P.displayName;
export {
  A as Progress
};
