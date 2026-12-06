import { j as a } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { c as l } from "../chunks/index-D29mdTf5.js";
import { r as s } from "../chunks/index-C_rwqks3.js";
import { cn as o } from "../lib/utils.js";
const d = l(
  "relative w-full rounded-lg border px-4 py-3 text-sm [&>svg+div]:translate-y-[-3px] [&>svg]:absolute [&>svg]:left-4 [&>svg]:top-4 [&>svg]:text-foreground [&>svg~*]:pl-7",
  {
    variants: {
      variant: {
        default: "bg-background text-foreground",
        destructive: "border-destructive/50 text-destructive dark:border-destructive [&>svg]:text-destructive"
      }
    },
    defaultVariants: { variant: "default" }
  }
), n = s.forwardRef(({ className: t, variant: e, ...r }, i) => /* @__PURE__ */ a.jsx("div", { ref: i, role: "alert", className: o(d({ variant: e }), t), ...r }));
n.displayName = "Alert";
const c = s.forwardRef(
  ({ className: t, ...e }, r) => /* @__PURE__ */ a.jsx(
    "h5",
    {
      ref: r,
      className: o("mb-1 font-medium leading-none tracking-tight", t),
      ...e
    }
  )
);
c.displayName = "AlertTitle";
const m = s.forwardRef(({ className: t, ...e }, r) => /* @__PURE__ */ a.jsx("div", { ref: r, className: o("text-sm [&_p]:leading-relaxed", t), ...e }));
m.displayName = "AlertDescription";
export {
  n as Alert,
  m as AlertDescription,
  c as AlertTitle
};
