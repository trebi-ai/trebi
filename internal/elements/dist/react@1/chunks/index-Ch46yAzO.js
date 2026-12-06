import { r } from "./index-C_rwqks3.js";
import { c as x } from "./index-DEj0I9he.js";
import { P as j, d as ae } from "./index-bauLLrWA.js";
import { u as Q } from "./index-BSvZTj9C.js";
import { u as R } from "./index-CwGsX3lT.js";
import { j as _ } from "./jsx-runtime-CaKQgS7K.js";
import { r as de } from "./index-C1RTlI6c.js";
import { u as le } from "./index-Oktrhk6z.js";
var fe = Object.defineProperty, E = (e, t) => fe(e, "name", { value: t, configurable: !0 }), B = "dismissableLayer.update", me = "dismissableLayer.pointerDownOutside", ve = "dismissableLayer.focusOutside", q, Y = r.createContext({
  layers: /* @__PURE__ */ new Set(),
  layersWithOutsidePointerEventsDisabled: /* @__PURE__ */ new Set(),
  branches: /* @__PURE__ */ new Set(),
  // Outside elements that belong to a layer's own dismiss affordance (eg, a
  // dialog overlay). Pressing them should dismiss the layer regardless of
  // whether or not they stop propagation.
  //
  // See https://github.com/radix-ui/primitives/issues/3346
  dismissableSurfaces: /* @__PURE__ */ new Set()
}), Re = /* @__PURE__ */ r.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ E(function(t, n) {
    const {
      disableOutsidePointerEvents: s = !1,
      deferPointerDownOutside: i = !1,
      onEscapeKeyDown: v,
      onPointerDownOutside: D,
      onFocusOutside: S,
      onInteractOutside: w,
      onDismiss: u,
      ...F
    } = t, c = r.useContext(Y), [d, P] = r.useState(null), h = d?.ownerDocument ?? globalThis?.document, [, L] = r.useState({}), C = Q(n, P), y = Array.from(c.layers), [T] = [
      ...c.layersWithOutsidePointerEventsDisabled
    ].slice(-1), a = T ? y.indexOf(T) : -1, O = d ? y.indexOf(d) : -1, o = c.layersWithOutsidePointerEventsDisabled.size > 0 || s, p = O >= a, b = r.useRef(!1), l = Z(
      (f) => {
        D?.(f), w?.(f), f.defaultPrevented || u?.();
      },
      {
        ownerDocument: h,
        deferPointerDownOutside: i,
        isDeferredPointerDownOutsideRef: b,
        dismissableSurfaces: c.dismissableSurfaces,
        shouldHandlePointerDownOutside: r.useCallback(
          (f) => {
            if (!(f instanceof Node))
              return !1;
            const N = [...c.branches].some(
              (z) => z.contains(f)
            );
            return p && !N;
          },
          [c.branches, p]
        )
      }
    ), g = ee((f) => {
      if (i && b.current)
        return;
      const N = f.target;
      [...c.branches].some((ce) => ce.contains(N)) || (S?.(f), w?.(f), f.defaultPrevented || u?.());
    }, h), $ = d ? O === y.length - 1 : !1, k = R((f) => {
      f.key === "Escape" && (f.isComposing || f.keyCode === 229 || (v?.(f), !f.defaultPrevented && u && (f.preventDefault(), u())));
    });
    return r.useEffect(() => {
      if ($)
        return h.addEventListener("keydown", k, { capture: !0 }), () => h.removeEventListener("keydown", k, { capture: !0 });
    }, [h, $, k]), r.useEffect(() => {
      if (d)
        return s && (c.layersWithOutsidePointerEventsDisabled.size === 0 && (q = h.body.style.pointerEvents, h.body.style.pointerEvents = "none"), c.layersWithOutsidePointerEventsDisabled.add(d)), c.layers.add(d), K(), () => {
          s && (c.layersWithOutsidePointerEventsDisabled.delete(d), c.layersWithOutsidePointerEventsDisabled.size === 0 && (h.body.style.pointerEvents = q));
        };
    }, [d, h, s, c]), r.useEffect(() => () => {
      d && (c.layers.delete(d), c.layersWithOutsidePointerEventsDisabled.delete(d), K());
    }, [d, c]), r.useEffect(() => {
      const f = /* @__PURE__ */ E(() => L({}), "handleUpdate");
      return document.addEventListener(B, f), () => document.removeEventListener(B, f);
    }, []), /* @__PURE__ */ _.jsx(
      j.div,
      {
        ...F,
        ref: C,
        style: {
          pointerEvents: o ? p ? "auto" : "none" : void 0,
          ...t.style
        },
        onFocusCapture: x(t.onFocusCapture, g.onFocusCapture),
        onBlurCapture: x(t.onBlurCapture, g.onBlurCapture),
        onPointerDownCapture: x(
          t.onPointerDownCapture,
          l.onPointerDownCapture
        )
      }
    );
  }, "DismissableLayer")
), X = /* @__PURE__ */ E(() => {
}, "NOOP_CLICK_LISTENER_FOR_IOS_SAFARI_TAPS");
function pe() {
  const e = r.useContext(Y), [t, n] = r.useState(null);
  return r.useEffect(() => {
    if (t)
      return e.dismissableSurfaces.add(t), t.addEventListener("click", X), () => {
        e.dismissableSurfaces.delete(t), t.removeEventListener("click", X);
      };
  }, [t, e.dismissableSurfaces]), n;
}
E(pe, "useDismissableLayerSurface");
var Ee = /* @__PURE__ */ E(() => !0, "IS_TRUE");
function Z(e, t) {
  const {
    ownerDocument: n = globalThis?.document,
    deferPointerDownOutside: s = !1,
    isDeferredPointerDownOutsideRef: i,
    dismissableSurfaces: v,
    shouldHandlePointerDownOutside: D = Ee
  } = t, S = R(e), w = r.useRef(!1), u = r.useRef(!1), F = r.useRef(/* @__PURE__ */ new Map()), c = r.useRef((d) => {
  });
  return r.useEffect(() => {
    let d = !0;
    const P = /* @__PURE__ */ new Set();
    function h() {
      u.current = !1, i.current = !1, F.current.clear();
    }
    E(h, "resetOutsideInteraction");
    function L() {
      return Array.from(F.current.values()).some(Boolean);
    }
    E(L, "isOutsideInteractionIntercepted");
    function C(o) {
      if (!u.current)
        return;
      const p = o.target;
      if (p instanceof Node && [...v].some((l) => l.contains(p)) || F.current.set(o.type, !0), o.type === "click") {
        const l = window.setTimeout(() => {
          P.delete(l), u.current && c.current(o);
        }, 0);
        P.add(l);
      }
    }
    E(C, "handleInteractionCapture");
    function y(o) {
      u.current && F.current.set(o.type, !1);
    }
    E(y, "handleInteractionBubble");
    const T = /* @__PURE__ */ E((o) => {
      if (o.target && !w.current) {
        let p = function() {
          n.removeEventListener("click", c.current);
          const l = L();
          h(), l || V(
            me,
            S,
            b,
            { discrete: !0 }
          );
        };
        if (E(p, "handleAndDispatchPointerDownOutsideEvent"), !D(o.target)) {
          n.removeEventListener("click", c.current), h(), w.current = !1;
          return;
        }
        const b = { originalEvent: o };
        u.current = !0, i.current = s && o.button === 0, F.current.clear(), !s || o.button !== 0 ? p() : (n.removeEventListener("click", c.current), c.current = (l) => {
          if (l.isTrusted) {
            p();
            return;
          }
          queueMicrotask(() => {
            d && u.current && p();
          });
        }, n.addEventListener("click", c.current, { once: !0 }));
      } else
        n.removeEventListener("click", c.current), h();
      w.current = !1;
    }, "handlePointerDown"), a = [
      "pointerup",
      "mousedown",
      "mouseup",
      "touchstart",
      "touchend",
      "click"
    ];
    for (const o of a)
      n.addEventListener(o, C, !0), n.addEventListener(o, y);
    const O = window.setTimeout(() => {
      P.delete(O), n.addEventListener("pointerdown", T);
    }, 0);
    return P.add(O), () => {
      d = !1, h();
      for (const o of P)
        window.clearTimeout(o);
      n.removeEventListener("pointerdown", T), n.removeEventListener("click", c.current);
      for (const o of a)
        n.removeEventListener(o, C, !0), n.removeEventListener(o, y);
    };
  }, [
    n,
    S,
    s,
    i,
    v,
    D
  ]), {
    // ensures we check React component tree (not just DOM tree)
    onPointerDownCapture: /* @__PURE__ */ E(() => w.current = !0, "onPointerDownCapture")
  };
}
E(Z, "usePointerDownOutside");
function ee(e, t = globalThis?.document) {
  const n = R(e), s = r.useRef(!1);
  return r.useEffect(() => {
    const i = /* @__PURE__ */ E((v) => {
      v.target && !s.current && V(ve, n, { originalEvent: v }, {
        discrete: !1
      });
    }, "handleFocus");
    return t.addEventListener("focusin", i), () => t.removeEventListener("focusin", i);
  }, [t, n]), {
    onFocusCapture: /* @__PURE__ */ E(() => s.current = !0, "onFocusCapture"),
    onBlurCapture: /* @__PURE__ */ E(() => s.current = !1, "onBlurCapture")
  };
}
E(ee, "useFocusOutside");
function K() {
  const e = new CustomEvent(B);
  document.dispatchEvent(e);
}
E(K, "dispatchUpdate");
function V(e, t, n, { discrete: s }) {
  const i = n.originalEvent.target, v = new CustomEvent(e, { bubbles: !1, cancelable: !0, detail: n });
  t && i.addEventListener(e, t, { once: !0 }), s ? ae(i, v) : i.dispatchEvent(v);
}
E(V, "handleAndDispatchCustomEvent");
var be = Object.defineProperty, m = (e, t) => be(e, "name", { value: t, configurable: !0 }), U = "focusScope.autoFocusOnMount", A = "focusScope.autoFocusOnUnmount", G = { bubbles: !1, cancelable: !0 }, _e = /* @__PURE__ */ r.forwardRef(
  /* @__PURE__ */ m(function(t, n) {
    const {
      loop: s = !1,
      trapped: i = !1,
      branches: v,
      onMountAutoFocus: D,
      onUnmountAutoFocus: S,
      ...w
    } = t, [u, F] = r.useState(null), c = R(D), d = R(S), P = r.useRef(null), h = Q(n, F), L = r.useRef(v);
    r.useEffect(() => {
      L.current = v;
    });
    const C = r.useCallback(
      (a) => a ? u?.contains(a) ? !0 : !!L.current?.some((O) => O.contains(a)) : !1,
      [u]
    ), y = r.useRef({
      paused: !1,
      pause() {
        this.paused = !0;
      },
      resume() {
        this.paused = !1;
      }
    }).current;
    r.useEffect(() => {
      if (i) {
        let a = function(b) {
          if (y.paused || !u) return;
          const l = b.target;
          C(l) ? P.current = l : I(P.current, { select: !0 });
        }, O = function(b) {
          if (y.paused || !u) return;
          const l = b.relatedTarget;
          l !== null && (C(l) || I(P.current, { select: !0 }));
        }, o = function(b) {
          if (document.activeElement === document.body)
            for (const g of b)
              g.removedNodes.length > 0 && I(u);
        };
        m(a, "handleFocusIn"), m(O, "handleFocusOut"), m(o, "handleMutations"), document.addEventListener("focusin", a), document.addEventListener("focusout", O);
        const p = new MutationObserver(o);
        return u && p.observe(u, { childList: !0, subtree: !0 }), () => {
          document.removeEventListener("focusin", a), document.removeEventListener("focusout", O), p.disconnect();
        };
      }
    }, [i, u, y.paused, C]), r.useEffect(() => {
      if (u) {
        J.add(y);
        const a = document.activeElement;
        if (!u.contains(a)) {
          const o = new CustomEvent(U, G);
          u.addEventListener(U, c), u.dispatchEvent(o), o.defaultPrevented || (ne(ue(H(u)), { select: !0 }), document.activeElement === a && I(u));
        }
        return () => {
          u.removeEventListener(U, c);
          const o = u.ownerDocument, p = CustomEvent;
          setTimeout(() => {
            const b = new p(A, G);
            u.addEventListener(A, d), u.dispatchEvent(b), b.defaultPrevented || I(a ?? o.body, { select: !0 }), u.removeEventListener(A, d), J.remove(y);
          }, 0);
        };
      }
    }, [u, c, d, y]);
    const T = r.useCallback(
      (a) => {
        if (!s && !i || y.paused || a.nativeEvent.isComposing || a.keyCode === 229)
          return;
        const O = a.key === "Tab" && !a.altKey && !a.ctrlKey && !a.metaKey, o = document.activeElement;
        if (O && o) {
          const p = a.currentTarget, [b, l] = se(p);
          b && l ? !a.shiftKey && o === l ? (a.preventDefault(), s && I(b, { select: !0 })) : a.shiftKey && o === b && (a.preventDefault(), s && I(l, { select: !0 })) : o === p && a.preventDefault();
        }
      },
      [s, i, y.paused]
    );
    return /* @__PURE__ */ _.jsx(j.div, { tabIndex: -1, ...w, ref: h, onKeyDown: T });
  }, "FocusScope")
), te = r.createContext(null);
function he({ registry: e, children: t }) {
  return e ? /* @__PURE__ */ _.jsx(te.Provider, { value: e, children: t }) : t;
}
m(he, "FocusScopeBranchProvider");
function ye() {
  const [e, t] = r.useState([]), n = r.useMemo(
    () => ({
      add: /* @__PURE__ */ m((s) => t((i) => i.includes(s) ? i : [...i, s]), "add"),
      remove: /* @__PURE__ */ m((s) => t((i) => i.filter((v) => v !== s)), "remove")
    }),
    []
  );
  return { nodes: e, registry: n };
}
m(ye, "useFocusScopeBranchRegistry");
function Oe(e) {
  const t = r.useContext(te);
  r.useEffect(() => {
    if (!(!e || !t))
      return t.add(e), () => t.remove(e);
  }, [e, t]);
}
m(Oe, "useFocusScopeBranch");
function ne(e, { select: t = !1 } = {}) {
  const n = document.activeElement;
  for (const s of e)
    if (I(s, { select: t }), document.activeElement !== n) return;
}
m(ne, "focusFirst");
function se(e) {
  const t = H(e), n = M(t, e), s = M(t.reverse(), e);
  return [n, s];
}
m(se, "getTabbableEdges");
function H(e) {
  const t = [], s = e.ownerDocument.createTreeWalker(e, NodeFilter.SHOW_ELEMENT, {
    acceptNode: /* @__PURE__ */ m((i) => {
      const v = i.tagName === "INPUT" && i.type === "hidden";
      return i.disabled || i.hidden || v ? NodeFilter.FILTER_SKIP : i.tabIndex >= 0 ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP;
    }, "acceptNode")
  });
  for (; s.nextNode(); )
    t.push(s.currentNode);
  return t;
}
m(H, "getTabbableCandidates");
function M(e, t) {
  const n = typeof t.checkVisibility == "function" && t.checkVisibility({ checkVisibilityCSS: !0 });
  for (const s of e)
    if (!(n ? !s.checkVisibility({ checkVisibilityCSS: !0 }) : re(s, { upTo: t })))
      return s;
}
m(M, "findVisible");
function re(e, { upTo: t }) {
  if (getComputedStyle(e).visibility === "hidden") return !0;
  for (; e; ) {
    if (t !== void 0 && e === t) return !1;
    if (getComputedStyle(e).display === "none") return !0;
    e = e.parentElement;
  }
  return !1;
}
m(re, "isHidden");
function oe(e) {
  return e.tagName === "INPUT" && typeof e.select == "function";
}
m(oe, "isSelectableInput");
function I(e, { select: t = !1 } = {}) {
  if (e && e.focus) {
    const s = (e.ownerDocument ?? document).activeElement;
    e.focus({ preventScroll: !0 }), e !== s && oe(e) && t && e.select();
  }
}
m(I, "focus");
var J = ie();
function ie() {
  let e = [];
  return {
    add(t) {
      const n = e[0];
      t !== n && n?.pause(), e = W(e, t), e.unshift(t);
    },
    remove(t) {
      e = W(e, t), e[0]?.resume();
    }
  };
}
m(ie, "createFocusScopesStack");
function W(e, t) {
  const n = [...e], s = n.indexOf(t);
  return s !== -1 && n.splice(s, 1), n;
}
m(W, "arrayRemove");
function ue(e) {
  return e.filter((t) => t.tagName !== "A");
}
m(ue, "removeLinks");
var Pe = Object.defineProperty, De = (e, t) => Pe(e, "name", { value: t, configurable: !0 }), ke = /* @__PURE__ */ r.forwardRef(
  /* @__PURE__ */ De(function(t, n) {
    const { container: s, ...i } = t, [v, D] = r.useState(!1);
    le(() => D(!0), []);
    const S = s || v && globalThis?.document?.body;
    return S ? de.createPortal(/* @__PURE__ */ _.jsx(j.div, { ...i, ref: n }), S) : null;
  }, "Portal")
);
export {
  Re as D,
  he as F,
  ke as P,
  pe as a,
  _e as b,
  Oe as c,
  ye as u
};
