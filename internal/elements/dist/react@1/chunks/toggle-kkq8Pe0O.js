import { j as n } from "./jsx-runtime-CaKQgS7K.js";
import { r as i } from "./index-C_rwqks3.js";
import { c } from "./index-DEj0I9he.js";
import { u as g } from "./index-ODB4lp5p.js";
import { P as u } from "./index-bauLLrWA.js";
import { c as p } from "./index-D29mdTf5.js";
import { cn as v } from "../lib/utils.js";
var b = Object.defineProperty, x = (t, e) => b(t, "name", { value: e, configurable: !0 }), h = "Toggle", d = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ x(function(e, r) {
    const { pressed: a, defaultPressed: o, onPressedChange: l, ...f } = e, [s, m] = g({
      prop: a,
      onChange: l,
      defaultProp: o ?? !1,
      caller: h
    });
    return /* @__PURE__ */ n.jsx(
      u.button,
      {
        type: "button",
        "aria-pressed": s,
        "data-state": s ? "on" : "off",
        "data-disabled": e.disabled ? "" : void 0,
        ...f,
        ref: r,
        onClick: c(e.onClick, () => {
          e.disabled || m(!s);
        })
      }
    );
  }, "Toggle")
);
const P = p(
  "inline-flex items-center justify-center gap-2 rounded-md text-sm font-medium transition-colors hover:bg-muted hover:text-muted-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50 data-[state=on]:bg-accent data-[state=on]:text-accent-foreground [&_svg]:pointer-events-none [&_svg]:size-4 [&_svg]:shrink-0",
  {
    variants: {
      variant: {
        default: "bg-transparent",
        outline: "border border-input bg-transparent shadow-sm hover:bg-accent hover:text-accent-foreground"
      },
      size: {
        default: "h-9 px-2 min-w-9",
        sm: "h-8 px-1.5 min-w-8",
        lg: "h-10 px-2.5 min-w-10"
      }
    },
    defaultVariants: { variant: "default", size: "default" }
  }
), _ = i.forwardRef(({ className: t, variant: e, size: r, ...a }, o) => /* @__PURE__ */ n.jsx(
  d,
  {
    ref: o,
    className: v(P({ variant: e, size: r, className: t })),
    ...a
  }
));
_.displayName = d.displayName;
export {
  d as T,
  _ as a,
  P as t
};
