import { j as a } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as l } from "../chunks/index-C_rwqks3.js";
import { c as P } from "../chunks/index-sLkLg841.js";
import { u as A } from "../chunks/index-BSvZTj9C.js";
import { f as S, g as O, h as m, a as T, D as b, b as $, d as E, e as h, c as u } from "../chunks/index-BjyTWEM_.js";
import { c as F } from "../chunks/index-DEj0I9he.js";
import { cn as g } from "../lib/utils.js";
import { buttonVariants as x } from "./button.js";
var H = Object.defineProperty, n = (t, e) => H(t, "name", { value: e, configurable: !0 }), M = "AlertDialog", [k, ne] = P(M, [
  m
]), c = m(), z = /* @__PURE__ */ n((t) => {
  const { __scopeAlertDialog: e, ...o } = t, r = c(e);
  return /* @__PURE__ */ a.jsx(S, { ...r, ...o, modal: !0 });
}, "AlertDialog"), I = l.forwardRef(
  /* @__PURE__ */ n(function(e, o) {
    const { __scopeAlertDialog: r, ...i } = e, s = c(r);
    return /* @__PURE__ */ a.jsx(O, { ...s, ...i, ref: o });
  }, "AlertDialogTrigger")
), L = /* @__PURE__ */ n((t) => {
  const { __scopeAlertDialog: e, ...o } = t, r = c(e);
  return /* @__PURE__ */ a.jsx(T, { ...r, ...o });
}, "AlertDialogPortal"), v = l.forwardRef(
  /* @__PURE__ */ n(function(e, o) {
    const { __scopeAlertDialog: r, ...i } = e, s = c(r);
    return /* @__PURE__ */ a.jsx(b, { ...s, ...i, ref: o });
  }, "AlertDialogOverlay")
), V = "AlertDialogContent", [q, B] = k(V), N = l.forwardRef(
  /* @__PURE__ */ n(function(e, o) {
    const { __scopeAlertDialog: r, children: i, ...s } = e, p = c(r), f = l.useRef(null), w = A(o, f), D = l.useRef(null);
    return /* @__PURE__ */ a.jsx(q, { scope: r, cancelRef: D, children: /* @__PURE__ */ a.jsx(
      $,
      {
        role: "alertdialog",
        ...p,
        ...s,
        ref: w,
        onOpenAutoFocus: F(s.onOpenAutoFocus, (d) => {
          d.preventDefault(), D.current?.focus({ preventScroll: !0 });
        }),
        onPointerDownOutside: (d) => d.preventDefault(),
        onInteractOutside: (d) => d.preventDefault(),
        children: i
      }
    ) });
  }, "AlertDialogContent")
), _ = l.forwardRef(
  /* @__PURE__ */ n(function(e, o) {
    const { __scopeAlertDialog: r, ...i } = e, s = c(r);
    return /* @__PURE__ */ a.jsx(E, { ...s, ...i, ref: o });
  }, "AlertDialogTitle")
), j = l.forwardRef(/* @__PURE__ */ n(function(e, o) {
  const { __scopeAlertDialog: r, ...i } = e, s = c(r);
  return /* @__PURE__ */ a.jsx(h, { ...s, ...i, ref: o });
}, "AlertDialogDescription")), y = l.forwardRef(
  /* @__PURE__ */ n(function(e, o) {
    const { __scopeAlertDialog: r, ...i } = e, s = c(r);
    return /* @__PURE__ */ a.jsx(u, { ...s, ...i, ref: o });
  }, "AlertDialogAction")
), G = "AlertDialogCancel", R = l.forwardRef(
  /* @__PURE__ */ n(function(e, o) {
    const { __scopeAlertDialog: r, ...i } = e, { cancelRef: s } = B(G, r), p = c(r), f = A(o, s);
    return /* @__PURE__ */ a.jsx(u, { ...p, ...i, ref: f });
  }, "AlertDialogCancel")
);
const ce = z, ge = I, J = L, C = l.forwardRef(({ className: t, ...e }, o) => /* @__PURE__ */ a.jsx(
  v,
  {
    className: g(
      "fixed inset-0 z-50 bg-black/80 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0",
      t
    ),
    ...e,
    ref: o
  }
));
C.displayName = v.displayName;
const K = l.forwardRef(({ className: t, ...e }, o) => /* @__PURE__ */ a.jsxs(J, { children: [
  /* @__PURE__ */ a.jsx(C, {}),
  /* @__PURE__ */ a.jsx(
    N,
    {
      ref: o,
      className: g(
        "fixed left-[50%] top-[50%] z-50 grid w-full max-w-lg translate-x-[-50%] translate-y-[-50%] gap-4 border bg-background p-6 shadow-lg duration-200 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 sm:rounded-lg",
        t
      ),
      ...e
    }
  )
] }));
K.displayName = N.displayName;
const Q = ({ className: t, ...e }) => /* @__PURE__ */ a.jsx("div", { className: g("flex flex-col space-y-2 text-center sm:text-left", t), ...e });
Q.displayName = "AlertDialogHeader";
const U = ({ className: t, ...e }) => /* @__PURE__ */ a.jsx(
  "div",
  {
    className: g("flex flex-col-reverse sm:flex-row sm:justify-end sm:space-x-2", t),
    ...e
  }
);
U.displayName = "AlertDialogFooter";
const W = l.forwardRef(({ className: t, ...e }, o) => /* @__PURE__ */ a.jsx(
  _,
  {
    ref: o,
    className: g("text-lg font-semibold", t),
    ...e
  }
));
W.displayName = _.displayName;
const X = l.forwardRef(({ className: t, ...e }, o) => /* @__PURE__ */ a.jsx(
  j,
  {
    ref: o,
    className: g("text-sm text-muted-foreground", t),
    ...e
  }
));
X.displayName = j.displayName;
const Y = l.forwardRef(({ className: t, ...e }, o) => /* @__PURE__ */ a.jsx(y, { ref: o, className: g(x(), t), ...e }));
Y.displayName = y.displayName;
const Z = l.forwardRef(({ className: t, ...e }, o) => /* @__PURE__ */ a.jsx(
  R,
  {
    ref: o,
    className: g(x({ variant: "outline" }), "mt-2 sm:mt-0", t),
    ...e
  }
));
Z.displayName = R.displayName;
export {
  ce as AlertDialog,
  Y as AlertDialogAction,
  Z as AlertDialogCancel,
  K as AlertDialogContent,
  X as AlertDialogDescription,
  U as AlertDialogFooter,
  Q as AlertDialogHeader,
  C as AlertDialogOverlay,
  J as AlertDialogPortal,
  W as AlertDialogTitle,
  ge as AlertDialogTrigger
};
