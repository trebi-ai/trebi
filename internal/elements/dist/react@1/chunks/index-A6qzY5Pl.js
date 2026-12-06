import { r as i } from "./index-C_rwqks3.js";
import { u as y } from "./index-Oktrhk6z.js";
var T = Object.defineProperty, c = (n, e) => T(n, "name", { value: e, configurable: !0 });
function M(n, e) {
  return i.useReducer((t, r) => e[t][r] ?? t, n);
}
c(M, "useStateMachine");
var I = /* @__PURE__ */ c((n) => {
  const { present: e, children: t } = n, r = O(e), s = typeof t == "function" ? t({ present: r.isPresent }) : i.Children.only(t), a = E(r.ref, v(s));
  return typeof t == "function" || r.isPresent ? i.cloneElement(s, { ref: a }) : null;
}, "Presence");
function O(n) {
  const [e, t] = i.useState(), r = i.useRef(null), s = i.useRef(n), a = i.useRef("none"), o = i.useRef(void 0), d = n ? "mounted" : "unmounted", [g, f] = M(d, {
    mounted: {
      UNMOUNT: "unmounted",
      ANIMATION_OUT: "unmountSuspended"
    },
    unmountSuspended: {
      MOUNT: "mounted",
      ANIMATION_END: "unmounted"
    },
    unmounted: {
      MOUNT: "mounted"
    }
  });
  return i.useEffect(() => {
    g === "mounted" ? (a.current = o.current ?? p(r.current), o.current = void 0) : a.current = "none";
  }, [g]), y(() => {
    const u = r.current, l = s.current;
    if (l !== n) {
      const A = a.current, m = p(u);
      n ? (o.current = m, f("MOUNT")) : m === "none" || u?.display === "none" ? f("UNMOUNT") : f(l && A !== m ? "ANIMATION_OUT" : "UNMOUNT"), s.current = n;
    }
  }, [n, f]), y(() => {
    if (e) {
      let u;
      const l = e.ownerDocument.defaultView ?? window, N = /* @__PURE__ */ c((m) => {
        const S = p(r.current).includes(CSS.escape(m.animationName));
        if (m.target === e && S && (f("ANIMATION_END"), !s.current)) {
          const h = e.style.animationFillMode;
          e.style.animationFillMode = "forwards", u = l.setTimeout(() => {
            e.style.animationFillMode === "forwards" && (e.style.animationFillMode = h);
          });
        }
      }, "handleAnimationEnd"), A = /* @__PURE__ */ c((m) => {
        m.target === e && (a.current = p(r.current));
      }, "handleAnimationStart");
      return e.addEventListener("animationstart", A), e.addEventListener("animationcancel", N), e.addEventListener("animationend", N), () => {
        l.clearTimeout(u), e.removeEventListener("animationstart", A), e.removeEventListener("animationcancel", N), e.removeEventListener("animationend", N);
      };
    } else
      f("ANIMATION_END");
  }, [e, f]), {
    isPresent: ["mounted", "unmountSuspended"].includes(g),
    ref: i.useCallback((u) => {
      if (u) {
        const l = getComputedStyle(u);
        r.current = l, o.current = p(l);
      } else
        r.current = null;
      t(u);
    }, [])
  };
}
c(O, "usePresence");
function R(n, e) {
  if (typeof n == "function")
    return n(e);
  n != null && (n.current = e);
}
c(R, "setRef");
function E(...n) {
  const e = i.useRef(n);
  return e.current = n, i.useCallback((t) => {
    const r = e.current;
    let s = !1;
    const a = r.map((o) => {
      const d = R(o, t);
      return !s && typeof d == "function" && (s = !0), d;
    });
    if (s)
      return () => {
        for (let o = 0; o < a.length; o++) {
          const d = a[o];
          typeof d == "function" ? d() : R(r[o], null);
        }
      };
  }, []);
}
c(E, "useStableComposedRefs");
function p(n) {
  return n?.animationName || "none";
}
c(p, "getAnimationName");
function v(n) {
  let e = Object.getOwnPropertyDescriptor(n.props, "ref")?.get, t = e && "isReactWarning" in e && e.isReactWarning;
  return t ? n.ref : (e = Object.getOwnPropertyDescriptor(n, "ref")?.get, t = e && "isReactWarning" in e && e.isReactWarning, t ? n.props.ref : n.props.ref || n.ref);
}
c(v, "getElementRef");
export {
  I as P
};
