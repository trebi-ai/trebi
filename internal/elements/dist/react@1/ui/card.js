import { j as d } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as s } from "../chunks/index-C_rwqks3.js";
import { cn as o } from "../lib/utils.js";
const t = s.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ d.jsx(
  "div",
  {
    ref: e,
    className: o("rounded-xl border bg-card text-card-foreground shadow", a),
    ...r
  }
));
t.displayName = "Card";
const i = s.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ d.jsx("div", { ref: e, className: o("flex flex-col space-y-1.5 p-6", a), ...r }));
i.displayName = "CardHeader";
const m = s.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ d.jsx(
  "div",
  {
    ref: e,
    className: o("font-semibold leading-none tracking-tight", a),
    ...r
  }
));
m.displayName = "CardTitle";
const n = s.forwardRef(
  ({ className: a, ...r }, e) => /* @__PURE__ */ d.jsx("div", { ref: e, className: o("text-sm text-muted-foreground", a), ...r })
);
n.displayName = "CardDescription";
const c = s.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ d.jsx("div", { ref: e, className: o("p-6 pt-0", a), ...r }));
c.displayName = "CardContent";
const f = s.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ d.jsx("div", { ref: e, className: o("flex items-center p-6 pt-0", a), ...r }));
f.displayName = "CardFooter";
export {
  t as Card,
  c as CardContent,
  n as CardDescription,
  f as CardFooter,
  i as CardHeader,
  m as CardTitle
};
