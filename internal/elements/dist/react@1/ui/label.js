import { j as o } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as s } from "../chunks/index-C_rwqks3.js";
import { P as n } from "../chunks/index-bauLLrWA.js";
import { c as l } from "../chunks/index-D29mdTf5.js";
import { cn as m } from "../lib/utils.js";
var f = Object.defineProperty, d = (a, e) => f(a, "name", { value: e, configurable: !0 }), i = /* @__PURE__ */ s.forwardRef(
  /* @__PURE__ */ d(function(e, t) {
    return /* @__PURE__ */ o.jsx(
      n.label,
      {
        ...e,
        ref: t,
        onMouseDown: (r) => {
          r.target.closest("button, input, select, textarea") || (e.onMouseDown?.(r), !r.defaultPrevented && r.detail > 1 && r.preventDefault());
        }
      }
    );
  }, "Label")
);
const c = l(
  "text-sm font-medium leading-none peer-disabled:cursor-not-allowed peer-disabled:opacity-70"
), p = s.forwardRef(({ className: a, ...e }, t) => /* @__PURE__ */ o.jsx(i, { ref: t, className: m(c(), a), ...e }));
p.displayName = i.displayName;
export {
  p as Label
};
