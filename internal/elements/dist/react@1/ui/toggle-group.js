import { j as a } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as s } from "../chunks/index-C_rwqks3.js";
import { c as N } from "../chunks/index-sLkLg841.js";
import { P as x } from "../chunks/index-bauLLrWA.js";
import { c as C, R as w, a as E } from "../chunks/index-Dxhvt9S0.js";
import { T as A, t as D } from "../chunks/toggle-kkq8Pe0O.js";
import { u as P } from "../chunks/index-ODB4lp5p.js";
import { u as k } from "../chunks/index-xY0J6lNf.js";
import { cn as j } from "../lib/utils.js";
var $ = Object.defineProperty, i = (g, e) => $(g, "name", { value: e, configurable: !0 }), f = "ToggleGroup", d = {
  Single: "single",
  Multiple: "multiple"
}, [_, oe] = N(f, [
  C
]), h = C(), S = /* @__PURE__ */ s.forwardRef(/* @__PURE__ */ i(function(e, o) {
  const { type: l, ...r } = e;
  if (l === d.Single) {
    const t = r;
    return /* @__PURE__ */ a.jsx(z, { role: "radiogroup", ...t, ref: o });
  }
  if (l === d.Multiple) {
    const t = r;
    return /* @__PURE__ */ a.jsx(O, { role: "toolbar", ...t, ref: o });
  }
  throw new Error(`Missing prop \`type\` expected on \`${f}\``);
}, "ToggleGroup")), [y, R] = _(f), z = /* @__PURE__ */ s.forwardRef(/* @__PURE__ */ i(function(e, o) {
  const {
    value: l,
    defaultValue: r,
    onValueChange: t = /* @__PURE__ */ i(() => {
    }, "onValueChange"),
    ...u
  } = e, [p, n] = P({
    prop: l,
    defaultProp: r ?? "",
    onChange: t,
    caller: f
  });
  return /* @__PURE__ */ a.jsx(
    y,
    {
      scope: e.__scopeToggleGroup,
      type: d.Single,
      value: s.useMemo(() => p ? [p] : [], [p]),
      onItemActivate: n,
      onItemDeactivate: s.useCallback(() => n(""), [n]),
      children: /* @__PURE__ */ a.jsx(b, { ...u, ref: o })
    }
  );
}, "ToggleGroupImplSingle")), O = /* @__PURE__ */ s.forwardRef(/* @__PURE__ */ i(function(e, o) {
  const {
    value: l,
    defaultValue: r,
    onValueChange: t = /* @__PURE__ */ i(() => {
    }, "onValueChange"),
    ...u
  } = e, [p, n] = P({
    prop: l,
    defaultProp: r ?? [],
    onChange: t,
    caller: f
  }), c = s.useCallback(
    (m) => n((v = []) => [...v, m]),
    [n]
  ), G = s.useCallback(
    (m) => n((v = []) => v.filter((F) => F !== m)),
    [n]
  );
  return /* @__PURE__ */ a.jsx(
    y,
    {
      scope: e.__scopeToggleGroup,
      type: d.Multiple,
      value: p,
      onItemActivate: c,
      onItemDeactivate: G,
      children: /* @__PURE__ */ a.jsx(b, { ...u, ref: o })
    }
  );
}, "ToggleGroupImplMultiple")), [B, L] = _(f), b = /* @__PURE__ */ s.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ i(function(e, o) {
    const {
      __scopeToggleGroup: l,
      disabled: r = !1,
      rovingFocus: t = !0,
      orientation: u,
      dir: p,
      loop: n = !0,
      ...c
    } = e, G = h(l), m = k(p), v = { dir: m, ...c };
    return /* @__PURE__ */ a.jsx(B, { scope: l, rovingFocus: t, disabled: r, children: t ? /* @__PURE__ */ a.jsx(
      w,
      {
        asChild: !0,
        ...G,
        orientation: u,
        dir: m,
        loop: n,
        children: /* @__PURE__ */ a.jsx(x.div, { ...v, ref: o })
      }
    ) : /* @__PURE__ */ a.jsx(x.div, { ...v, ref: o }) });
  }, "ToggleGroupImpl")
), T = "ToggleGroupItem", M = /* @__PURE__ */ s.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ i(function(e, o) {
    const l = R(T, e.__scopeToggleGroup), r = L(T, e.__scopeToggleGroup), t = h(e.__scopeToggleGroup), u = l.value.includes(e.value), p = r.disabled || e.disabled, n = { ...e, pressed: u, disabled: p }, c = s.useRef(null);
    return r.rovingFocus ? /* @__PURE__ */ a.jsx(
      E,
      {
        asChild: !0,
        ...t,
        focusable: !p,
        active: u,
        ref: c,
        children: /* @__PURE__ */ a.jsx(I, { ...n, ref: o })
      }
    ) : /* @__PURE__ */ a.jsx(I, { ...n, ref: o });
  }, "ToggleGroupItem")
), I = /* @__PURE__ */ s.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ i(function(e, o) {
    const { __scopeToggleGroup: l, value: r, ...t } = e, u = R(T, l), p = { role: "radio", "aria-checked": e.pressed, "aria-pressed": void 0 }, n = u.type === d.Single ? p : void 0;
    return /* @__PURE__ */ a.jsx(
      A,
      {
        ...n,
        ...t,
        ref: o,
        onPressedChange: (c) => {
          c ? u.onItemActivate(r) : u.onItemDeactivate(r);
        }
      }
    );
  }, "ToggleGroupItemImpl")
);
const V = s.createContext({
  size: "default",
  variant: "default"
}), U = s.forwardRef(({ className: g, variant: e, size: o, children: l, ...r }, t) => /* @__PURE__ */ a.jsx(
  S,
  {
    ref: t,
    className: j("flex items-center justify-center gap-1", g),
    ...r,
    children: /* @__PURE__ */ a.jsx(V.Provider, { value: { variant: e, size: o }, children: l })
  }
));
U.displayName = S.displayName;
const q = s.forwardRef(({ className: g, children: e, variant: o, size: l, ...r }, t) => {
  const u = s.useContext(V);
  return /* @__PURE__ */ a.jsx(
    M,
    {
      ref: t,
      className: j(
        D({ variant: u.variant || o, size: u.size || l }),
        g
      ),
      ...r,
      children: e
    }
  );
});
q.displayName = M.displayName;
export {
  U as ToggleGroup,
  q as ToggleGroupItem
};
