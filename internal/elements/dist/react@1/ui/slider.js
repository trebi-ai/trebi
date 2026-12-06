import { j as m } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as u } from "../chunks/index-C_rwqks3.js";
import { c as W } from "../chunks/index-BdrERefj.js";
import { c as M } from "../chunks/index-DEj0I9he.js";
import { u as B } from "../chunks/index-BSvZTj9C.js";
import { c as De } from "../chunks/index-sLkLg841.js";
import { u as Me } from "../chunks/index-ODB4lp5p.js";
import { u as Ie } from "../chunks/index-xY0J6lNf.js";
import { u as je } from "../chunks/index-Ba_LEihu.js";
import { P as F } from "../chunks/index-bauLLrWA.js";
import { a as Be } from "../chunks/index-D2C8Y_sK.js";
import { cn as Ae } from "../lib/utils.js";
var Ke = Object.defineProperty, l = (r, e) => Ke(r, "name", { value: e, configurable: !0 }), le = {
  Horizontal: "horizontal"
}, Ne = {
  LTR: "ltr"
}, de = ["PageUp", "PageDown"], fe = ["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"], me = {
  "from-left": ["Home", "PageDown", "ArrowDown", "ArrowLeft"],
  "from-right": ["Home", "PageDown", "ArrowDown", "ArrowRight"],
  "from-bottom": ["Home", "PageDown", "ArrowDown", "ArrowLeft"],
  "from-top": ["Home", "PageDown", "ArrowUp", "ArrowLeft"]
}, U = "Slider", [J, He, ke] = Be(U), [Q, dt] = De(U, [
  ke
]), [ze, A] = Q(U), Se = /* @__PURE__ */ u.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ l(function(e, n) {
    const {
      name: o,
      min: s = 0,
      max: t = 100,
      step: a = 1,
      orientation: c = le.Horizontal,
      disabled: f = !1,
      minStepsBetweenThumbs: d = 0,
      preserveThumbOrder: g = !1,
      defaultValue: v = [s],
      value: i,
      onValueChange: S = /* @__PURE__ */ l(() => {
      }, "onValueChange"),
      onValueCommit: b = /* @__PURE__ */ l(() => {
      }, "onValueCommit"),
      inverted: x = !1,
      form: h,
      ...w
    } = e, y = u.useRef(/* @__PURE__ */ new Set()), E = u.useRef(0), p = u.useRef(!1), [C, D] = u.useState(null), I = c === le.Horizontal ? Fe : Ue, [K, Y] = u.useState(null), Te = B(n, Y), [V = [], $] = Me({
      prop: i,
      defaultProp: v,
      onChange: /* @__PURE__ */ l((R) => {
        [...y.current][E.current]?.focus({
          preventScroll: !0,
          focusVisible: p.current
        }), p.current = !1, S(R);
      }, "onChange")
    }), te = u.useRef(V), _e = u.useRef(V);
    u.useEffect(() => {
      const R = h ? K?.ownerDocument.getElementById(h) : K?.closest("form");
      if (R instanceof HTMLFormElement) {
        const P = /* @__PURE__ */ l(() => $(_e.current), "reset");
        return R.addEventListener("reset", P), () => R.removeEventListener("reset", P);
      }
    }, [K, h, $]);
    function ne(R) {
      const P = we(V, R);
      j(R, P);
    }
    l(ne, "handleSlideStart");
    function re(R) {
      j(R, E.current);
    }
    l(re, "handleSlideMove");
    function oe() {
      String(V) !== String(te.current) && b(V);
    }
    l(oe, "handleSlideEnd");
    function j(R, P, { commit: ie } = { commit: !1 }) {
      const se = ee(a), G = z(Math.round((R - s) / a) * a + s, se), N = W(G, [s, t]), H = d * a;
      function k(T) {
        const _ = g ? W(N, [
          T[P - 1] === void 0 ? s : T[P - 1] + H,
          T[P + 1] === void 0 ? t : T[P + 1] - H
        ]) : N, L = xe(T, _, P);
        return Ee(L, H) ? {
          nextValues: L,
          changedIndex: g ? P : L.indexOf(_),
          hasChanged: String(L) !== String(T)
        } : null;
      }
      l(k, "getNextValues");
      const ae = k(V);
      ae?.hasChanged && D(ae.nextValues), $((T = []) => {
        const _ = k(T);
        return _ ? (E.current = _.changedIndex, _.hasChanged && ie && b(_.nextValues), _.hasChanged ? _.nextValues : T) : T;
      });
    }
    return l(j, "updateValues"), /* @__PURE__ */ m.jsx(
      ze,
      {
        scope: e.__scopeSlider,
        name: o,
        disabled: f,
        min: s,
        max: t,
        valueIndexToChangeRef: E,
        thumbs: y.current,
        values: V,
        orientation: c,
        form: h,
        userRequestedValues: C,
        children: /* @__PURE__ */ m.jsx(J.Provider, { scope: e.__scopeSlider, children: /* @__PURE__ */ m.jsx(J.Slot, { scope: e.__scopeSlider, children: /* @__PURE__ */ m.jsx(
          I,
          {
            "aria-disabled": f || void 0,
            "data-disabled": f ? "" : void 0,
            ...w,
            ref: Te,
            onPointerDown: M(w.onPointerDown, () => {
              f || (te.current = V, p.current = !1);
            }),
            min: s,
            max: t,
            inverted: x,
            onSlideStart: f ? void 0 : ne,
            onSlideMove: f ? void 0 : re,
            onSlideEnd: f ? void 0 : oe,
            onHomeKeyDown: () => {
              f || (p.current = !0, j(s, 0, { commit: !0 }));
            },
            onEndKeyDown: () => {
              f || (p.current = !0, j(t, V.length - 1, { commit: !0 }));
            },
            onStepKeyDown: ({ event: R, direction: P }) => {
              if (!f) {
                p.current = !0;
                const G = de.includes(R.key) || R.shiftKey && fe.includes(R.key) ? 10 : 1, N = E.current, H = V[N], k = Ce(H, {
                  min: s,
                  step: a,
                  direction: P,
                  multiplier: G
                });
                j(k, N, { commit: !0 });
              }
            }
          }
        ) }) })
      }
    );
  }, "Slider")
), [he, pe] = Q(U, {
  startEdge: "left",
  endEdge: "right",
  size: "width",
  direction: 1
}), Fe = /* @__PURE__ */ u.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ l(function(e, n) {
    const {
      min: o,
      max: s,
      dir: t,
      inverted: a,
      onSlideStart: c,
      onSlideMove: f,
      onSlideEnd: d,
      onStepKeyDown: g,
      ...v
    } = e, [i, S] = u.useState(null), b = B(n, S), x = u.useRef(void 0), h = Ie(t), w = h === Ne.LTR, y = w && !a || !w && a;
    function E(p) {
      const C = x.current || i.getBoundingClientRect(), D = [0, C.width], I = O(D, y ? [o, s] : [s, o]);
      return x.current = C, I(p - C.left);
    }
    return l(E, "getValueFromPointer"), /* @__PURE__ */ m.jsx(
      he,
      {
        scope: e.__scopeSlider,
        startEdge: y ? "left" : "right",
        endEdge: y ? "right" : "left",
        direction: y ? 1 : -1,
        size: "width",
        children: /* @__PURE__ */ m.jsx(
          ge,
          {
            dir: h,
            "data-orientation": "horizontal",
            ...v,
            ref: b,
            style: {
              ...v.style,
              "--radix-slider-thumb-transform": "translateX(-50%)"
            },
            onSlideStart: (p) => {
              const C = E(p.clientX);
              c?.(C);
            },
            onSlideMove: (p) => {
              const C = E(p.clientX);
              f?.(C);
            },
            onSlideEnd: () => {
              x.current = void 0, d?.();
            },
            onStepKeyDown: (p) => {
              const D = me[y ? "from-left" : "from-right"].includes(p.key);
              g?.({ event: p, direction: D ? -1 : 1 });
            }
          }
        )
      }
    );
  }, "SliderHorizontal")
), Ue = /* @__PURE__ */ u.forwardRef(
  /* @__PURE__ */ l(function(e, n) {
    const {
      min: o,
      max: s,
      inverted: t,
      onSlideStart: a,
      onSlideMove: c,
      onSlideEnd: f,
      onStepKeyDown: d,
      ...g
    } = e, v = u.useRef(null), i = B(n, v), S = u.useRef(void 0), b = !t;
    function x(h) {
      const w = S.current || v.current.getBoundingClientRect(), y = [0, w.height], p = O(y, b ? [s, o] : [o, s]);
      return S.current = w, p(h - w.top);
    }
    return l(x, "getValueFromPointer"), /* @__PURE__ */ m.jsx(
      he,
      {
        scope: e.__scopeSlider,
        startEdge: b ? "bottom" : "top",
        endEdge: b ? "top" : "bottom",
        size: "height",
        direction: b ? 1 : -1,
        children: /* @__PURE__ */ m.jsx(
          ge,
          {
            "data-orientation": "vertical",
            ...g,
            ref: i,
            style: {
              ...g.style,
              "--radix-slider-thumb-transform": "translateY(50%)"
            },
            onSlideStart: (h) => {
              const w = x(h.clientY);
              a?.(w);
            },
            onSlideMove: (h) => {
              const w = x(h.clientY);
              c?.(w);
            },
            onSlideEnd: () => {
              S.current = void 0, f?.();
            },
            onStepKeyDown: (h) => {
              const y = me[b ? "from-bottom" : "from-top"].includes(h.key);
              d?.({ event: h, direction: y ? -1 : 1 });
            }
          }
        )
      }
    );
  }, "SliderVertical")
), ge = /* @__PURE__ */ u.forwardRef(
  /* @__PURE__ */ l(function(e, n) {
    const {
      __scopeSlider: o,
      onSlideStart: s,
      onSlideMove: t,
      onSlideEnd: a,
      onHomeKeyDown: c,
      onEndKeyDown: f,
      onStepKeyDown: d,
      ...g
    } = e, v = A(U, o);
    return /* @__PURE__ */ m.jsx(
      F.span,
      {
        ...g,
        ref: n,
        onKeyDown: M(e.onKeyDown, (i) => {
          i.key === "Home" ? (c(i), i.preventDefault()) : i.key === "End" ? (f(i), i.preventDefault()) : de.concat(fe).includes(i.key) && (d(i), i.preventDefault());
        }),
        onPointerDown: M(e.onPointerDown, (i) => {
          const S = i.target;
          S.setPointerCapture(i.pointerId), i.preventDefault(), v.thumbs.has(S) ? S.focus({ preventScroll: !0, focusVisible: !1 }) : s(i);
        }),
        onPointerMove: M(e.onPointerMove, (i) => {
          i.target.hasPointerCapture(i.pointerId) && t(i);
        }),
        onPointerUp: M(e.onPointerUp, (i) => {
          const S = i.target;
          S.hasPointerCapture(i.pointerId) && (S.releasePointerCapture(i.pointerId), a(i));
        })
      }
    );
  }, "SliderImpl")
), Le = "SliderTrack", Oe = /* @__PURE__ */ u.forwardRef(
  /* @__PURE__ */ l(function(e, n) {
    const { __scopeSlider: o, ...s } = e, t = A(Le, o);
    return /* @__PURE__ */ m.jsx(
      F.span,
      {
        "data-disabled": t.disabled ? "" : void 0,
        "data-orientation": t.orientation,
        ...s,
        ref: n
      }
    );
  }, "SliderTrack")
), ce = "SliderRange", qe = /* @__PURE__ */ u.forwardRef(
  /* @__PURE__ */ l(function(e, n) {
    const { __scopeSlider: o, ...s } = e, t = A(ce, o), a = pe(ce, o), c = u.useRef(null), f = B(n, c), d = t.values.length, g = t.values.map(
      (S) => Z(S, t.min, t.max)
    ), v = d > 1 ? Math.min(...g) : 0, i = 100 - Math.max(...g);
    return /* @__PURE__ */ m.jsx(
      F.span,
      {
        "data-orientation": t.orientation,
        "data-disabled": t.disabled ? "" : void 0,
        ...s,
        ref: f,
        style: {
          ...e.style,
          [a.startEdge]: v + "%",
          [a.endEdge]: i + "%"
        }
      }
    );
  }, "SliderRange")
), Ye = "SliderThumb", [$e, be] = Q(Ye), Ge = "SliderThumbProvider";
function ve(r) {
  const {
    __scopeSlider: e,
    name: n,
    children: o,
    // @ts-expect-error internal render prop
    internal_do_not_use_render: s
  } = r, t = A(Ge, e), a = He(e), [c, f] = u.useState(null), d = u.useMemo(
    () => c ? a().findIndex((h) => h.ref.current === c) : -1,
    [a, c]
  ), g = je(c), v = c ? !!t.form || !!c.closest("form") : !0, i = t.values[d], S = n ?? (t.name ? t.name + (t.values.length > 1 ? "[]" : "") : void 0), b = i === void 0 ? 0 : Z(i, t.min, t.max);
  u.useEffect(() => {
    if (c)
      return t.thumbs.add(c), () => {
        t.thumbs.delete(c);
      };
  }, [c, t.thumbs]);
  const x = {
    value: i,
    name: S,
    form: t.form,
    isFormControl: v,
    index: d,
    thumb: c,
    onThumbChange: f,
    percent: b,
    size: g
  };
  return /* @__PURE__ */ m.jsx($e, { scope: e, ...x, children: Ve(s) ? s(x) : o });
}
l(ve, "SliderThumbProvider");
var X = "SliderThumbTrigger", Xe = /* @__PURE__ */ u.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ l(function(e, n) {
    const { __scopeSlider: o, ...s } = e, t = A(X, o), a = pe(X, o), { index: c, value: f, percent: d, size: g, onThumbChange: v } = be(
      X,
      o
    ), i = B(n, v), S = Re(c, t.values.length), b = g?.[a.size], x = b ? Pe(b, d, a.direction) : 0;
    return /* @__PURE__ */ m.jsx(
      "span",
      {
        style: {
          transform: "var(--radix-slider-thumb-transform)",
          position: "absolute",
          [a.startEdge]: `calc(${d}% + ${x}px)`
        },
        children: /* @__PURE__ */ m.jsx(J.ItemSlot, { scope: o, children: /* @__PURE__ */ m.jsx(
          F.span,
          {
            role: "slider",
            "aria-label": e["aria-label"] || S,
            "aria-valuemin": t.min,
            "aria-valuenow": f,
            "aria-valuemax": t.max,
            "aria-orientation": t.orientation,
            "data-orientation": t.orientation,
            "data-disabled": t.disabled ? "" : void 0,
            tabIndex: t.disabled ? void 0 : 0,
            ...s,
            ref: i,
            style: f === void 0 ? { display: "none" } : e.style,
            onFocus: M(e.onFocus, () => {
              t.valueIndexToChangeRef.current = c;
            })
          }
        ) })
      }
    );
  }, "SliderThumbTrigger")
), We = /* @__PURE__ */ u.forwardRef(
  /* @__PURE__ */ l(function(e, n) {
    const { __scopeSlider: o, name: s, ...t } = e;
    return /* @__PURE__ */ m.jsx(
      ve,
      {
        __scopeSlider: o,
        name: s,
        internal_do_not_use_render: ({ index: a, isFormControl: c }) => /* @__PURE__ */ m.jsxs(m.Fragment, { children: [
          /* @__PURE__ */ m.jsx(
            Xe,
            {
              ...t,
              ref: n,
              __scopeSlider: o
            }
          ),
          c ? /* @__PURE__ */ m.jsx(
            Je,
            {
              __scopeSlider: o
            },
            a
          ) : null
        ] })
      }
    );
  }, "SliderThumb")
), ue = "SliderBubbleInput", Je = /* @__PURE__ */ u.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ l(function({ __scopeSlider: e, onInput: n, ...o }, s) {
    const { index: t, value: a, name: c, form: f } = be(ue, e), { userRequestedValues: d } = A(ue, e), g = u.useRef(null), v = B(g, s), i = u.useRef(!1), S = u.useRef(a), b = u.useRef(d), x = u.useRef(d);
    return u.useEffect(() => {
      const h = g.current;
      if (!h)
        return;
      const w = window.HTMLInputElement.prototype, E = Object.getOwnPropertyDescriptor(w, "value").set, p = S.current, C = p !== a;
      S.current = a;
      const D = d !== x.current;
      if (x.current = d, C && E) {
        const q = d !== b.current;
        b.current = d;
        const I = d?.[t], K = q && (D && I !== p || I === a);
        i.current = !K;
        const Y = new Event("input", { bubbles: !0 });
        E.call(h, a), h.dispatchEvent(Y), i.current = !1;
      }
    }, [t, a, d]), /* @__PURE__ */ m.jsx(
      F.input,
      {
        style: { display: "none" },
        name: c,
        form: f,
        ...o,
        ref: v,
        defaultValue: a,
        onInput: M(n, (h) => {
          i.current && h.stopPropagation();
        })
      }
    );
  }, "SliderBubbleInput")
);
function xe(r = [], e, n) {
  const o = [...r];
  return o[n] = e, o.sort((s, t) => s - t);
}
l(xe, "getNextSortedValues");
function Z(r, e, n) {
  const t = 100 / (n - e) * (r - e);
  return W(t, [0, 100]);
}
l(Z, "convertValueToPercentage");
function Re(r, e) {
  return e > 2 ? `Value ${r + 1} of ${e}` : e === 2 ? ["Minimum", "Maximum"][r] : void 0;
}
l(Re, "getLabel");
function we(r, e) {
  if (r.length === 1) return 0;
  const n = r.map((s) => Math.abs(s - e)), o = Math.min(...n);
  return n.indexOf(o);
}
l(we, "getClosestValueIndex");
function Pe(r, e, n) {
  const o = r / 2, t = O([0, 50], [0, o]);
  return (o - t(e) * n) * n;
}
l(Pe, "getThumbInBoundsOffset");
function ye(r) {
  return r.slice(0, -1).map((e, n) => r[n + 1] - e);
}
l(ye, "getStepsBetweenValues");
function Ee(r, e) {
  if (e > 0) {
    const n = ye(r);
    return Math.min(...n) >= e;
  }
  return !0;
}
l(Ee, "hasMinStepsBetweenValues");
function O(r, e) {
  return (n) => {
    if (r[0] === r[1] || e[0] === e[1]) return e[0];
    const o = (e[1] - e[0]) / (r[1] - r[0]);
    return e[0] + o * (n - r[0]);
  };
}
l(O, "linearScale");
function ee(r) {
  if (!Number.isFinite(r)) return 0;
  const e = r.toString();
  if (e.includes("e")) {
    const [o, s] = e.split("e"), t = o.split(".")[1] || "", a = Number(s);
    return Math.max(0, t.length - a);
  }
  const n = e.split(".")[1];
  return n ? n.length : 0;
}
l(ee, "getDecimalCount");
function z(r, e) {
  const n = Math.pow(10, e);
  return Math.round(r * n) / n;
}
l(z, "roundValue");
function Ce(r, {
  min: e,
  step: n,
  direction: o,
  multiplier: s
}) {
  const t = ee(n), a = (r - e) / n, c = Math.round(a), f = z(c * n + e, t) === z(r, t);
  let d;
  return f ? d = c + s * o : o > 0 ? d = Math.ceil(a) : d = Math.floor(a), z(d * n + e, t);
}
l(Ce, "getNextStepValue");
function Ve(r) {
  return typeof r == "function";
}
l(Ve, "isFunction");
const Qe = u.forwardRef(({ className: r, ...e }, n) => /* @__PURE__ */ m.jsxs(
  Se,
  {
    ref: n,
    className: Ae("relative flex w-full touch-none select-none items-center", r),
    ...e,
    children: [
      /* @__PURE__ */ m.jsx(Oe, { className: "relative h-1.5 w-full grow overflow-hidden rounded-full bg-primary/20", children: /* @__PURE__ */ m.jsx(qe, { className: "absolute h-full bg-primary" }) }),
      /* @__PURE__ */ m.jsx(We, { className: "block h-4 w-4 rounded-full border border-primary/50 bg-background shadow transition-colors focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50" })
    ]
  }
));
Qe.displayName = Se.displayName;
export {
  Qe as Slider
};
