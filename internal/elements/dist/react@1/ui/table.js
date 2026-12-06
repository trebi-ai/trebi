import { j as o } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r } from "../chunks/index-C_rwqks3.js";
import { cn as l } from "../lib/utils.js";
const s = r.forwardRef(
  ({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx("div", { className: "relative w-full overflow-auto", children: /* @__PURE__ */ o.jsx("table", { ref: t, className: l("w-full caption-bottom text-sm", e), ...a }) })
);
s.displayName = "Table";
const d = r.forwardRef(({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx("thead", { ref: t, className: l("[&_tr]:border-b", e), ...a }));
d.displayName = "TableHeader";
const m = r.forwardRef(({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx("tbody", { ref: t, className: l("[&_tr:last-child]:border-0", e), ...a }));
m.displayName = "TableBody";
const b = r.forwardRef(({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx(
  "tfoot",
  {
    ref: t,
    className: l("border-t bg-muted/50 font-medium [&>tr]:last:border-b-0", e),
    ...a
  }
));
b.displayName = "TableFooter";
const c = r.forwardRef(
  ({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx(
    "tr",
    {
      ref: t,
      className: l(
        "border-b transition-colors hover:bg-muted/50 data-[state=selected]:bg-muted",
        e
      ),
      ...a
    }
  )
);
c.displayName = "TableRow";
const f = r.forwardRef(({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx(
  "th",
  {
    ref: t,
    className: l(
      "h-10 px-2 text-left align-middle font-medium text-muted-foreground [&:has([role=checkbox])]:pr-0 [&>[role=checkbox]]:translate-y-[2px]",
      e
    ),
    ...a
  }
));
f.displayName = "TableHead";
const i = r.forwardRef(({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx(
  "td",
  {
    ref: t,
    className: l(
      "p-2 align-middle [&:has([role=checkbox])]:pr-0 [&>[role=checkbox]]:translate-y-[2px]",
      e
    ),
    ...a
  }
));
i.displayName = "TableCell";
const n = r.forwardRef(({ className: e, ...a }, t) => /* @__PURE__ */ o.jsx("caption", { ref: t, className: l("mt-4 text-sm text-muted-foreground", e), ...a }));
n.displayName = "TableCaption";
export {
  s as Table,
  m as TableBody,
  n as TableCaption,
  i as TableCell,
  b as TableFooter,
  f as TableHead,
  d as TableHeader,
  c as TableRow
};
