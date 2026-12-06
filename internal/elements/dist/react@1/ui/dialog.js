import { j as t } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { D as l, a as f, b as n, c as r, d, e as c, f as p, g as x } from "../chunks/index-BjyTWEM_.js";
import { r as i } from "../chunks/index-C_rwqks3.js";
import { cn as o } from "../lib/utils.js";
import { X as D } from "../chunks/x-DlLZWCLk.js";
const k = p, T = x, u = f, z = r, g = i.forwardRef(({ className: a, ...e }, s) => /* @__PURE__ */ t.jsx(
  l,
  {
    ref: s,
    className: o(
      "fixed inset-0 z-50 bg-black/80 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0",
      a
    ),
    ...e
  }
));
g.displayName = l.displayName;
const y = i.forwardRef(({ className: a, children: e, ...s }, m) => /* @__PURE__ */ t.jsxs(u, { children: [
  /* @__PURE__ */ t.jsx(g, {}),
  /* @__PURE__ */ t.jsxs(
    n,
    {
      ref: m,
      className: o(
        "fixed left-[50%] top-[50%] z-50 grid w-full max-w-lg translate-x-[-50%] translate-y-[-50%] gap-4 border bg-background p-6 shadow-lg duration-200 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 sm:rounded-lg",
        a
      ),
      ...s,
      children: [
        e,
        /* @__PURE__ */ t.jsxs(r, { className: "absolute right-4 top-4 rounded-sm opacity-70 ring-offset-background transition-opacity hover:opacity-100 focus:outline-none focus:ring-2 focus:ring-ring focus:ring-offset-2 disabled:pointer-events-none data-[state=open]:bg-accent data-[state=open]:text-muted-foreground", children: [
          /* @__PURE__ */ t.jsx(D, { className: "h-4 w-4" }),
          /* @__PURE__ */ t.jsx("span", { className: "sr-only", children: "Close" })
        ] })
      ]
    }
  )
] }));
y.displayName = n.displayName;
const N = ({ className: a, ...e }) => /* @__PURE__ */ t.jsx("div", { className: o("flex flex-col space-y-1.5 text-center sm:text-left", a), ...e });
N.displayName = "DialogHeader";
const j = ({ className: a, ...e }) => /* @__PURE__ */ t.jsx(
  "div",
  {
    className: o("flex flex-col-reverse sm:flex-row sm:justify-end sm:space-x-2", a),
    ...e
  }
);
j.displayName = "DialogFooter";
const b = i.forwardRef(({ className: a, ...e }, s) => /* @__PURE__ */ t.jsx(
  d,
  {
    ref: s,
    className: o("text-lg font-semibold leading-none tracking-tight", a),
    ...e
  }
));
b.displayName = d.displayName;
const h = i.forwardRef(({ className: a, ...e }, s) => /* @__PURE__ */ t.jsx(
  c,
  {
    ref: s,
    className: o("text-sm text-muted-foreground", a),
    ...e
  }
));
h.displayName = c.displayName;
export {
  k as Dialog,
  z as DialogClose,
  y as DialogContent,
  h as DialogDescription,
  j as DialogFooter,
  N as DialogHeader,
  g as DialogOverlay,
  u as DialogPortal,
  b as DialogTitle,
  T as DialogTrigger
};
