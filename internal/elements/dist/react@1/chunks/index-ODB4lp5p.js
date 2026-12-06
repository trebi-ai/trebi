import { r as o, a as m } from "./index-C_rwqks3.js";
import { u as y } from "./index-Oktrhk6z.js";
var T = Object.defineProperty, w = (e, t) => T(e, "name", { value: t, configurable: !0 }), b = m[" useEffectEvent ".trim().toString()], _ = m[" useInsertionEffect ".trim().toString()];
function P(e) {
  if (typeof b == "function")
    return b(e);
  const t = o.useRef(() => {
    throw new Error("Cannot call an event handler while rendering.");
  });
  return typeof _ == "function" ? _(() => {
    t.current = e;
  }) : y(() => {
    t.current = e;
  }), o.useMemo(() => ((...r) => t.current?.(...r)), []);
}
w(P, "useEffectEvent");
var A = Object.defineProperty, l = (e, t) => A(e, "name", { value: t, configurable: !0 }), U = m[" useInsertionEffect ".trim().toString()] || y;
function F({
  prop: e,
  defaultProp: t,
  onChange: r = /* @__PURE__ */ l(() => {
  }, "onChange"),
  caller: a
}) {
  const [n, u, d] = I({
    defaultProp: t,
    onChange: r
  }), v = e !== void 0, c = v ? e : n, E = o.useCallback(
    (f) => {
      if (v) {
        const s = j(f) ? f(e) : f;
        s !== e && d.current?.(s);
      } else
        u(f);
    },
    [v, e, u, d]
  );
  return [c, E];
}
l(F, "useControllableState");
function I({
  defaultProp: e,
  onChange: t
}) {
  const [r, a] = o.useState(e), n = o.useRef(r), u = o.useRef(t);
  return U(() => {
    u.current = t;
  }, [t]), o.useEffect(() => {
    n.current !== r && (u.current?.(r), n.current = r);
  }, [r, n]), [r, a, u];
}
l(I, "useUncontrolledState");
function j(e) {
  return typeof e == "function";
}
l(j, "isFunction");
var h = /* @__PURE__ */ Symbol("RADIX:SYNC_STATE");
function M(e, t, r, a) {
  const { prop: n, defaultProp: u, onChange: d, caller: v } = t, c = n !== void 0, E = P(d), f = [{ ...r, state: u }];
  a && f.push(a);
  const [s, g] = o.useReducer(
    (S, p) => {
      if (p.type === h)
        return { ...S, state: p.state };
      const R = e(S, p);
      return c && !Object.is(R.state, S.state) && E(R.state), R;
    },
    ...f
  ), i = s.state, C = o.useRef(i);
  o.useEffect(() => {
    C.current !== i && (C.current = i, c || E(i));
  }, [i, C, c]);
  const O = o.useMemo(() => n !== void 0 ? { ...s, state: n } : s, [s, n]);
  return o.useEffect(() => {
    c && !Object.is(n, s.state) && g({ type: h, state: n });
  }, [n, s.state, c]), [O, g];
}
l(M, "useControllableStateReducer");
export {
  F as u
};
