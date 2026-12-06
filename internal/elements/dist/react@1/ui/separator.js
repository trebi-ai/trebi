import { j as l } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as p } from "../chunks/index-C_rwqks3.js";
import { P as O } from "../chunks/index-bauLLrWA.js";
import { cn as x } from "../lib/utils.js";
var N = Object.defineProperty, c = (r, o) => N(r, "name", { value: o, configurable: !0 }), n = {
  Horizontal: "horizontal",
  Vertical: "vertical"
}, s = n.Horizontal, P = Object.values(n), m = /* @__PURE__ */ p.forwardRef(
  /* @__PURE__ */ c(function(o, t) {
    const { decorative: i, orientation: a = s, ...d } = o, e = f(a) ? a : s, u = e === n.Vertical ? e : void 0, v = i ? { role: "none" } : { "aria-orientation": u, role: "separator" };
    return /* @__PURE__ */ l.jsx(
      O.div,
      {
        "data-orientation": e,
        ...v,
        ...d,
        ref: t
      }
    );
  }, "Separator")
);
function f(r) {
  return P.includes(r);
}
c(f, "isValidOrientation");
const h = p.forwardRef(({ className: r, orientation: o = "horizontal", decorative: t = !0, ...i }, a) => /* @__PURE__ */ l.jsx(
  m,
  {
    ref: a,
    decorative: t,
    orientation: o,
    className: x(
      "shrink-0 bg-border",
      o === "horizontal" ? "h-[1px] w-full" : "h-full w-[1px]",
      r
    ),
    ...i
  }
));
h.displayName = m.displayName;
export {
  h as Separator
};
