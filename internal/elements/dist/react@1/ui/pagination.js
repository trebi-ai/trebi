import { j as i } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as o } from "../chunks/index-C_rwqks3.js";
import { cn as e } from "../lib/utils.js";
import { buttonVariants as l } from "./button.js";
import { E as m } from "../chunks/ellipsis--eoL3uLt.js";
import { C as p } from "../chunks/chevron-right-BiLTO7NR.js";
import { C as c } from "../chunks/chevron-left-BH5WOPzT.js";
const x = ({ className: s, ...a }) => /* @__PURE__ */ i.jsx(
  "nav",
  {
    "aria-label": "pagination",
    className: e("mx-auto flex w-full justify-center", s),
    ...a
  }
);
x.displayName = "Pagination";
const g = o.forwardRef(
  ({ className: s, ...a }, n) => /* @__PURE__ */ i.jsx("ul", { ref: n, className: e("flex flex-row items-center gap-1", s), ...a })
);
g.displayName = "PaginationContent";
const f = o.forwardRef(
  ({ className: s, ...a }, n) => /* @__PURE__ */ i.jsx("li", { ref: n, className: e("", s), ...a })
);
f.displayName = "PaginationItem";
const t = ({ className: s, isActive: a, size: n = "icon", ...r }) => /* @__PURE__ */ i.jsx(
  "a",
  {
    "aria-current": a ? "page" : void 0,
    className: e(l({ variant: a ? "outline" : "ghost", size: n }), s),
    ...r
  }
);
t.displayName = "PaginationLink";
const N = ({
  className: s,
  ...a
}) => /* @__PURE__ */ i.jsxs(
  t,
  {
    "aria-label": "Go to previous page",
    size: "default",
    className: e("gap-1 pl-2.5", s),
    ...a,
    children: [
      /* @__PURE__ */ i.jsx(c, { className: "h-4 w-4" }),
      /* @__PURE__ */ i.jsx("span", { children: "Previous" })
    ]
  }
);
N.displayName = "PaginationPrevious";
const d = ({ className: s, ...a }) => /* @__PURE__ */ i.jsxs(
  t,
  {
    "aria-label": "Go to next page",
    size: "default",
    className: e("gap-1 pr-2.5", s),
    ...a,
    children: [
      /* @__PURE__ */ i.jsx("span", { children: "Next" }),
      /* @__PURE__ */ i.jsx(p, { className: "h-4 w-4" })
    ]
  }
);
d.displayName = "PaginationNext";
const j = ({ className: s, ...a }) => /* @__PURE__ */ i.jsxs(
  "span",
  {
    "aria-hidden": !0,
    className: e("flex h-9 w-9 items-center justify-center", s),
    ...a,
    children: [
      /* @__PURE__ */ i.jsx(m, { className: "h-4 w-4" }),
      /* @__PURE__ */ i.jsx("span", { className: "sr-only", children: "More pages" })
    ]
  }
);
j.displayName = "PaginationEllipsis";
export {
  x as Pagination,
  g as PaginationContent,
  j as PaginationEllipsis,
  f as PaginationItem,
  t as PaginationLink,
  d as PaginationNext,
  N as PaginationPrevious
};
