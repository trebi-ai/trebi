import { j as a } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { S as c } from "../chunks/index-BSvZTj9C.js";
import { r as m } from "../chunks/index-C_rwqks3.js";
import { cn as t } from "../lib/utils.js";
import { E as n } from "../chunks/ellipsis--eoL3uLt.js";
import { C as l } from "../chunks/chevron-right-BiLTO7NR.js";
const d = m.forwardRef(
  ({ ...r }, e) => /* @__PURE__ */ a.jsx("nav", { ref: e, "aria-label": "breadcrumb", ...r })
);
d.displayName = "Breadcrumb";
const p = m.forwardRef(
  ({ className: r, ...e }, s) => /* @__PURE__ */ a.jsx(
    "ol",
    {
      ref: s,
      className: t(
        "flex flex-wrap items-center gap-1.5 break-words text-sm text-muted-foreground sm:gap-2.5",
        r
      ),
      ...e
    }
  )
);
p.displayName = "BreadcrumbList";
const f = m.forwardRef(
  ({ className: r, ...e }, s) => /* @__PURE__ */ a.jsx("li", { ref: s, className: t("inline-flex items-center gap-1.5", r), ...e })
);
f.displayName = "BreadcrumbItem";
const u = m.forwardRef(({ asChild: r, className: e, ...s }, o) => {
  const i = r ? c : "a";
  return /* @__PURE__ */ a.jsx(
    i,
    {
      ref: o,
      className: t("transition-colors hover:text-foreground", e),
      ...s
    }
  );
});
u.displayName = "BreadcrumbLink";
const x = m.forwardRef(
  ({ className: r, ...e }, s) => /* @__PURE__ */ a.jsx(
    "span",
    {
      ref: s,
      "aria-current": "page",
      className: t("font-normal text-foreground", r),
      ...e
    }
  )
);
x.displayName = "BreadcrumbPage";
const b = ({ children: r, className: e, ...s }) => /* @__PURE__ */ a.jsx(
  "li",
  {
    role: "presentation",
    "aria-hidden": "true",
    className: t("[&>svg]:h-3.5 [&>svg]:w-3.5", e),
    ...s,
    children: r ?? /* @__PURE__ */ a.jsx(l, {})
  }
);
b.displayName = "BreadcrumbSeparator";
const N = ({ className: r, ...e }) => /* @__PURE__ */ a.jsxs(
  "span",
  {
    role: "presentation",
    "aria-hidden": "true",
    className: t("flex h-9 w-9 items-center justify-center", r),
    ...e,
    children: [
      /* @__PURE__ */ a.jsx(n, { className: "h-4 w-4" }),
      /* @__PURE__ */ a.jsx("span", { className: "sr-only", children: "More" })
    ]
  }
);
N.displayName = "BreadcrumbEllipsis";
export {
  d as Breadcrumb,
  N as BreadcrumbEllipsis,
  f as BreadcrumbItem,
  u as BreadcrumbLink,
  p as BreadcrumbList,
  x as BreadcrumbPage,
  b as BreadcrumbSeparator
};
