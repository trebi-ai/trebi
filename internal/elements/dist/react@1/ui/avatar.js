import { j as m } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as d } from "../chunks/index-C_rwqks3.js";
import { c as N } from "../chunks/index-sLkLg841.js";
import { u as R } from "../chunks/index-CwGsX3lT.js";
import { u as L } from "../chunks/index-Oktrhk6z.js";
import { P as p } from "../chunks/index-bauLLrWA.js";
import { cn as A } from "../lib/utils.js";
var j = Object.defineProperty, l = (a, r) => j(a, "name", { value: r, configurable: !0 }), E = "Avatar", [y, z] = N(E), c = {
  Idle: "idle",
  Loading: "loading",
  Loaded: "loaded",
  Error: "error"
}, b = [
  0,
  () => {
  }
], [P, x] = y(E), C = /* @__PURE__ */ d.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ l(function(r, e) {
    const { __scopeAvatar: u, ...o } = r, [t, s] = d.useState(
      c.Idle
    ), [i, n] = h();
    return /* @__PURE__ */ m.jsx(
      P,
      {
        scope: u,
        imageLoadingStatus: t,
        setImageLoadingStatus: s,
        imageCount: i,
        setImageCount: n,
        children: /* @__PURE__ */ m.jsx(p.span, { ...o, ref: e })
      }
    );
  }, "Avatar")
), T = "AvatarImage", S = /* @__PURE__ */ d.forwardRef(
  /* @__PURE__ */ l(function(r, e) {
    const { __scopeAvatar: u, src: o, onLoadingStatusChange: t, ...s } = r, i = x(T, u);
    i.setImageCount;
    const n = _(o, {
      referrerPolicy: s.referrerPolicy,
      crossOrigin: s.crossOrigin,
      loadingStatus: i.imageLoadingStatus,
      setLoadingStatus: i.setImageLoadingStatus
    }), f = R((g) => {
      t?.(g);
    }), I = d.useRef(n);
    return L(() => {
      const g = I.current;
      I.current = n, n !== g && f(n);
    }, [n, f]), n === c.Loaded ? /* @__PURE__ */ m.jsx(p.img, { ...s, ref: e, src: o }) : null;
  }, "AvatarImage")
), k = "AvatarFallback", w = /* @__PURE__ */ d.forwardRef(
  /* @__PURE__ */ l(function(r, e) {
    const { __scopeAvatar: u, delayMs: o, ...t } = r, s = x(k, u), [i, n] = d.useState(o === void 0);
    return d.useEffect(() => {
      if (o !== void 0) {
        const f = window.setTimeout(() => n(!0), o);
        return () => window.clearTimeout(f);
      }
    }, [o]), i && s.imageLoadingStatus !== c.Loaded ? /* @__PURE__ */ m.jsx(p.span, { ...t, ref: e }) : null;
  }, "AvatarFallback")
);
function _(a, {
  loadingStatus: r,
  setLoadingStatus: e,
  referrerPolicy: u,
  crossOrigin: o
}) {
  return L(() => {
    if (!a) {
      e(c.Error);
      return;
    }
    const t = new window.Image(), s = /* @__PURE__ */ l((n) => {
      const f = n.currentTarget;
      e(v(f));
    }, "handleLoad"), i = /* @__PURE__ */ l(() => e(c.Error), "handleError");
    return t.addEventListener("load", s), t.addEventListener("error", i), u && (t.referrerPolicy = u), t.crossOrigin = o ?? null, t.src = a, e(v(t)), () => {
      t.removeEventListener("load", s), t.removeEventListener("error", i), e(c.Idle);
    };
  }, [a, o, u, e]), r;
}
l(_, "useImageLoadingStatus");
function v(a) {
  return a.complete ? a.naturalWidth > 0 ? c.Loaded : c.Error : c.Loading;
}
l(v, "getImageLoadingStatus");
function h() {
  return b;
}
l(h, "useImageCount");
function F(a) {
}
l(F, "useUpdateImageCount");
const M = d.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ m.jsx(
  C,
  {
    ref: e,
    className: A("relative flex h-10 w-10 shrink-0 overflow-hidden rounded-full", a),
    ...r
  }
));
M.displayName = C.displayName;
const O = d.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ m.jsx(
  S,
  {
    ref: e,
    className: A("aspect-square h-full w-full", a),
    ...r
  }
));
O.displayName = S.displayName;
const U = d.forwardRef(({ className: a, ...r }, e) => /* @__PURE__ */ m.jsx(
  w,
  {
    ref: e,
    className: A(
      "flex h-full w-full items-center justify-center rounded-full bg-muted",
      a
    ),
    ...r
  }
));
U.displayName = w.displayName;
export {
  M as Avatar,
  U as AvatarFallback,
  O as AvatarImage
};
