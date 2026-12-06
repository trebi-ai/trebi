import { j as f } from "../chunks/jsx-runtime-CaKQgS7K.js";
import { r as c } from "../chunks/index-C_rwqks3.js";
import { P as j } from "../chunks/index-bauLLrWA.js";
import { P as U } from "../chunks/index-A6qzY5Pl.js";
import { u as y, a as he } from "../chunks/index-BSvZTj9C.js";
import { c as Se } from "../chunks/index-sLkLg841.js";
import { u as R } from "../chunks/index-CwGsX3lT.js";
import { u as be } from "../chunks/index-xY0J6lNf.js";
import { u as me } from "../chunks/index-Oktrhk6z.js";
import { c as pe } from "../chunks/index-BdrERefj.js";
import { c as T } from "../chunks/index-DEj0I9he.js";
import { cn as ee } from "../lib/utils.js";
var ve = Object.defineProperty, S = (l, e) => ve(l, "name", { value: e, configurable: !0 });
function re(l, e) {
  return c.useReducer((t, r) => e[t][r] ?? t, l);
}
S(re, "useStateMachine");
var L = {
  Auto: "auto",
  Always: "always",
  Scroll: "scroll",
  Hover: "hover"
}, _ = {
  Vertical: "vertical",
  Horizontal: "horizontal"
}, x = {
  LTR: "ltr",
  RTL: "rtl"
}, oe = "ScrollArea", [te, $e] = Se(oe), [we, w] = te(oe), le = /* @__PURE__ */ c.forwardRef(
  /* @__PURE__ */ S(function(e, t) {
    const {
      __scopeScrollArea: r,
      type: a = L.Hover,
      dir: o,
      scrollHideDelay: n = 600,
      ...i
    } = e, [s, d] = c.useState(null), [b, h] = c.useState(null), [m, u] = c.useState(null), [p, A] = c.useState(null), [D, k] = c.useState(null), [P, I] = c.useState(0), [B, V] = c.useState(0), [X, H] = c.useState(!1), [Y, W] = c.useState(!1), v = y(t, d), g = be(o);
    return /* @__PURE__ */ f.jsx(
      we,
      {
        scope: r,
        type: a,
        dir: g,
        scrollHideDelay: n,
        scrollArea: s,
        viewport: b,
        onViewportChange: h,
        content: m,
        onContentChange: u,
        scrollbarX: p,
        onScrollbarXChange: A,
        scrollbarXEnabled: X,
        onScrollbarXEnabledChange: H,
        scrollbarY: D,
        onScrollbarYChange: k,
        scrollbarYEnabled: Y,
        onScrollbarYEnabledChange: W,
        onCornerWidthChange: I,
        onCornerHeightChange: V,
        children: /* @__PURE__ */ f.jsx(
          j.div,
          {
            dir: g,
            ...i,
            ref: v,
            style: {
              position: "relative",
              // Pass corner sizes as CSS vars to reduce re-renders of context consumers
              "--radix-scroll-area-corner-width": P + "px",
              "--radix-scroll-area-corner-height": B + "px",
              ...e.style
            }
          }
        )
      }
    );
  }, "ScrollArea")
), ne = "ScrollAreaViewport", Q = he(ne), ge = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ S(function(e, t) {
    const { __scopeScrollArea: r, children: a, nonce: o, disableImplicitContentElement: n, ...i } = e, s = w(ne, r), d = c.useRef(null), b = y(t, d, s.onViewportChange), h = c.isValidElement(a);
    return /* @__PURE__ */ f.jsxs(f.Fragment, { children: [
      /* @__PURE__ */ f.jsx(Ae, { nonce: o }),
      /* @__PURE__ */ f.jsx(
        j.div,
        {
          "data-radix-scroll-area-viewport": "",
          ...i,
          ref: b,
          style: {
            /**
             * We don't support `visible` because the intention is to have at least one scrollbar
             * if this component is used and `visible` will behave like `auto` in that case
             * https://developer.mozilla.org/en-US/docs/Web/CSS/overflow#description
             *
             * We don't handle `auto` because the intention is for the native implementation
             * to be hidden if using this component. We just want to ensure the node is scrollable
             * so could have used either `scroll` or `auto` here. We picked `scroll` to prevent
             * the browser from having to work out whether to render native scrollbars or not,
             * we tell it to with the intention of hiding them in CSS.
             */
            overflowX: s.scrollbarXEnabled ? "scroll" : "hidden",
            overflowY: s.scrollbarYEnabled ? "scroll" : "hidden",
            ...e.style
          },
          children: n ? a : h ? /* @__PURE__ */ f.jsx(Q, { child: a, children: (m) => /* @__PURE__ */ f.jsx(
            Z,
            {
              __scopeScrollArea: r,
              children: m
            }
          ) }) : (
            // When `children` isn't a single element there is nothing for
            // `Slot` to redirect onto, so target the wrapper. This mirrors the
            // old [incorrect] behavior, but it's better than throwing on a
            // patch update.
            /* @__PURE__ */ f.jsx(Q, { children: /* @__PURE__ */ f.jsx(
              Z,
              {
                __scopeScrollArea: r,
                children: a
              }
            ) })
          )
        }
      )
    ] });
  }, "ScrollAreaViewport")
), Ae = /* @__PURE__ */ c.memo(
  /* @__PURE__ */ S(function({ nonce: e }) {
    return /* @__PURE__ */ f.jsx(
      "style",
      {
        dangerouslySetInnerHTML: {
          __html: "[data-radix-scroll-area-viewport]{scrollbar-width:none;-ms-overflow-style:none;-webkit-overflow-scrolling:touch;}[data-radix-scroll-area-viewport]::-webkit-scrollbar{display:none}"
        },
        nonce: e
      }
    );
  }, "ScrollAreaViewportStyle"),
  (l, e) => l.nonce === e.nonce
), xe = "ScrollAreaContent", Z = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { __scopeScrollArea: r, children: a, ...o } = e, n = w(xe, r), i = y(t, n.onContentChange);
  return (
    // `display: table` ensures our content div will match the size of its
    // children in both horizontal and vertical axis so we can determine if
    // scroll width/height changed and recalculate thumb sizes. This doesn't
    // account for children with *percentage* widths that change. We'll wait to
    // see what use-cases consumers come up with there before trying to resolve
    // it.
    /* @__PURE__ */ f.jsx(
      j.div,
      {
        role: "presentation",
        ...o,
        ref: i,
        style: { minWidth: "100%", display: "table", ...e.style },
        children: a
      }
    )
  );
}, "ScrollAreaContent")), C = "ScrollAreaScrollbar", ce = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ S(function(e, t) {
    const { forceMount: r, ...a } = e, o = w(C, e.__scopeScrollArea), { onScrollbarXEnabledChange: n, onScrollbarYEnabledChange: i } = o, s = e.orientation === _.Horizontal;
    return c.useEffect(() => (s ? n(!0) : i(!0), () => {
      s ? n(!1) : i(!1);
    }), [s, n, i]), o.type === L.Hover ? /* @__PURE__ */ f.jsx(Ce, { ...a, ref: t, forceMount: r }) : o.type === L.Scroll ? /* @__PURE__ */ f.jsx(Pe, { ...a, ref: t, forceMount: r }) : o.type === L.Auto ? /* @__PURE__ */ f.jsx(ae, { ...a, ref: t, forceMount: r }) : o.type === L.Always ? /* @__PURE__ */ f.jsx(q, { ...a, ref: t, "data-state": "visible" }) : null;
  }, "ScrollAreaScrollbar")
), Ce = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { forceMount: r, ...a } = e, o = w(C, e.__scopeScrollArea), [n, i] = c.useState(!1);
  return c.useEffect(() => {
    const s = o.scrollArea;
    let d = 0;
    if (s) {
      const b = /* @__PURE__ */ S(() => {
        window.clearTimeout(d), i(!0);
      }, "handlePointerEnter"), h = /* @__PURE__ */ S(() => {
        d = window.setTimeout(() => i(!1), o.scrollHideDelay);
      }, "handlePointerLeave");
      return s.addEventListener("pointerenter", b), s.addEventListener("pointerleave", h), () => {
        window.clearTimeout(d), s.removeEventListener("pointerenter", b), s.removeEventListener("pointerleave", h);
      };
    }
  }, [o.scrollArea, o.scrollHideDelay]), /* @__PURE__ */ f.jsx(U, { present: r || n, children: /* @__PURE__ */ f.jsx(
    ae,
    {
      "data-state": n ? "visible" : "hidden",
      ...a,
      ref: t
    }
  ) });
}, "ScrollAreaScrollbarHover")), Pe = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { forceMount: r, ...a } = e, o = w(C, e.__scopeScrollArea), n = e.orientation === _.Horizontal, i = z(() => d("SCROLL_END"), 100), [s, d] = re("hidden", {
    hidden: {
      SCROLL: "scrolling"
    },
    scrolling: {
      SCROLL_END: "idle",
      POINTER_ENTER: "interacting"
    },
    interacting: {
      SCROLL: "interacting",
      POINTER_LEAVE: "idle"
    },
    idle: {
      HIDE: "hidden",
      SCROLL: "scrolling",
      POINTER_ENTER: "interacting"
    }
  });
  return c.useEffect(() => {
    if (s === "idle") {
      const b = window.setTimeout(() => d("HIDE"), o.scrollHideDelay);
      return () => window.clearTimeout(b);
    }
  }, [s, o.scrollHideDelay, d]), c.useEffect(() => {
    const b = o.viewport, h = n ? "scrollLeft" : "scrollTop";
    if (b) {
      let m = b[h];
      const u = /* @__PURE__ */ S(() => {
        const p = b[h];
        m !== p && (d("SCROLL"), i()), m = p;
      }, "handleScroll");
      return b.addEventListener("scroll", u), () => b.removeEventListener("scroll", u);
    }
  }, [o.viewport, n, d, i]), /* @__PURE__ */ f.jsx(U, { present: r || s !== "hidden", children: /* @__PURE__ */ f.jsx(
    q,
    {
      "data-state": s === "hidden" ? "hidden" : "visible",
      ...a,
      ref: t,
      onPointerEnter: T(e.onPointerEnter, () => d("POINTER_ENTER")),
      onPointerLeave: T(e.onPointerLeave, () => d("POINTER_LEAVE"))
    }
  ) });
}, "ScrollAreaScrollbarScroll")), ae = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const r = w(C, e.__scopeScrollArea), { forceMount: a, ...o } = e, [n, i] = c.useState(!1), s = e.orientation === _.Horizontal, d = z(() => {
    if (r.viewport) {
      const b = r.viewport.offsetWidth < r.viewport.scrollWidth, h = r.viewport.offsetHeight < r.viewport.scrollHeight;
      i(s ? b : h);
    }
  }, 10);
  return E(r.viewport, d), E(r.content, d), /* @__PURE__ */ f.jsx(U, { present: a || n, children: /* @__PURE__ */ f.jsx(
    q,
    {
      "data-state": n ? "visible" : "hidden",
      ...o,
      ref: t
    }
  ) });
}, "ScrollAreaScrollbarAuto")), q = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { orientation: r = _.Vertical, ...a } = e, o = w(C, e.__scopeScrollArea), n = c.useRef(null), i = c.useRef(0), [s, d] = c.useState({
    content: 0,
    viewport: 0,
    scrollbar: { size: 0, paddingStart: 0, paddingEnd: 0 }
  }), b = G(s.viewport, s.content), h = {
    ...a,
    sizes: s,
    onSizesChange: d,
    hasThumb: b > 0 && b < 1,
    onThumbChange: /* @__PURE__ */ S((u) => n.current = u, "onThumbChange"),
    onThumbPointerUp: /* @__PURE__ */ S(() => i.current = 0, "onThumbPointerUp"),
    onThumbPointerDown: /* @__PURE__ */ S((u) => i.current = u, "onThumbPointerDown")
  };
  function m(u, p) {
    return ue(u, i.current, s, p);
  }
  return S(m, "getScrollPosition"), r === _.Horizontal ? /* @__PURE__ */ f.jsx(
    Re,
    {
      ...h,
      ref: t,
      onThumbPositionChange: () => {
        if (o.viewport && n.current) {
          const u = o.viewport.scrollLeft, p = $(u, s, o.dir);
          n.current.style.transform = `translate3d(${p}px, 0, 0)`;
        }
      },
      onWheelScroll: (u) => {
        o.viewport && (o.viewport.scrollLeft = u);
      },
      onDragScroll: (u) => {
        o.viewport && (o.viewport.scrollLeft = m(u, o.dir));
      }
    }
  ) : r === _.Vertical ? /* @__PURE__ */ f.jsx(
    Te,
    {
      ...h,
      ref: t,
      onThumbPositionChange: () => {
        if (o.viewport && n.current) {
          const u = o.viewport.scrollTop, p = $(u, s);
          n.current.style.transform = `translate3d(0, ${p}px, 0)`;
        }
      },
      onWheelScroll: (u) => {
        o.viewport && (o.viewport.scrollTop = u);
      },
      onDragScroll: (u) => {
        o.viewport && (o.viewport.scrollTop = m(u));
      }
    }
  ) : null;
}, "ScrollAreaScrollbarVisible")), Re = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { sizes: r, onSizesChange: a, ...o } = e, n = w(C, e.__scopeScrollArea), [i, s] = c.useState(), d = c.useRef(null), b = y(t, d, n.onScrollbarXChange);
  return c.useEffect(() => {
    d.current && s(getComputedStyle(d.current));
  }, [d]), /* @__PURE__ */ f.jsx(
    ie,
    {
      "data-orientation": "horizontal",
      ...o,
      ref: b,
      sizes: r,
      style: {
        bottom: 0,
        left: n.dir === x.RTL ? "var(--radix-scroll-area-corner-width)" : 0,
        right: n.dir === x.LTR ? "var(--radix-scroll-area-corner-width)" : 0,
        "--radix-scroll-area-thumb-width": O(r) + "px",
        ...e.style
      },
      onThumbPointerDown: (h) => e.onThumbPointerDown(h.x),
      onDragScroll: (h) => e.onDragScroll(h.x),
      onWheelScroll: (h, m) => {
        if (n.viewport) {
          const u = n.viewport.scrollLeft + h.deltaX;
          e.onWheelScroll(u), K(u, m) && h.preventDefault();
        }
      },
      onResize: () => {
        d.current && n.viewport && i && a({
          content: n.viewport.scrollWidth,
          viewport: n.viewport.offsetWidth,
          scrollbar: {
            size: d.current.clientWidth,
            paddingStart: N(i.paddingLeft),
            paddingEnd: N(i.paddingRight)
          }
        });
      }
    }
  );
}, "ScrollAreaScrollbarX")), Te = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { sizes: r, onSizesChange: a, ...o } = e, n = w(C, e.__scopeScrollArea), [i, s] = c.useState(), d = c.useRef(null), b = y(t, d, n.onScrollbarYChange);
  return c.useEffect(() => {
    d.current && s(getComputedStyle(d.current));
  }, [d]), /* @__PURE__ */ f.jsx(
    ie,
    {
      "data-orientation": "vertical",
      ...o,
      ref: b,
      sizes: r,
      style: {
        top: 0,
        right: n.dir === x.LTR ? 0 : void 0,
        left: n.dir === x.RTL ? 0 : void 0,
        bottom: "var(--radix-scroll-area-corner-height)",
        "--radix-scroll-area-thumb-height": O(r) + "px",
        ...e.style
      },
      onThumbPointerDown: (h) => e.onThumbPointerDown(h.y),
      onDragScroll: (h) => e.onDragScroll(h.y),
      onWheelScroll: (h, m) => {
        if (n.viewport) {
          const u = n.viewport.scrollTop + h.deltaY;
          e.onWheelScroll(u), K(u, m) && h.preventDefault();
        }
      },
      onResize: () => {
        d.current && n.viewport && i && a({
          content: n.viewport.scrollHeight,
          viewport: n.viewport.offsetHeight,
          scrollbar: {
            size: d.current.clientHeight,
            paddingStart: N(i.paddingTop),
            paddingEnd: N(i.paddingBottom)
          }
        });
      }
    }
  );
}, "ScrollAreaScrollbarY")), [Ee, se] = te(C), ie = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const {
    __scopeScrollArea: r,
    sizes: a,
    hasThumb: o,
    onThumbChange: n,
    onThumbPointerUp: i,
    onThumbPointerDown: s,
    onThumbPositionChange: d,
    onDragScroll: b,
    onWheelScroll: h,
    onResize: m,
    ...u
  } = e, p = w(C, r), [A, D] = c.useState(null), k = y(t, D), P = c.useRef(null), I = c.useRef(""), B = p.viewport, V = a.content - a.viewport, X = R(h), H = R(d), Y = z(m, 10);
  function W(v) {
    if (P.current) {
      const g = v.clientX - P.current.left, M = v.clientY - P.current.top;
      b({ x: g, y: M });
    }
  }
  return S(W, "handleDragScroll"), c.useEffect(() => {
    const v = /* @__PURE__ */ S((g) => {
      const M = g.target;
      A?.contains(M) && X(g, V);
    }, "handleWheel");
    return document.addEventListener("wheel", v, { passive: !1 }), () => document.removeEventListener("wheel", v, { passive: !1 });
  }, [B, A, V, X]), c.useEffect(H, [a, H]), E(A, Y), E(p.content, Y), /* @__PURE__ */ f.jsx(
    Ee,
    {
      scope: r,
      scrollbar: A,
      hasThumb: o,
      onThumbChange: R(n),
      onThumbPointerUp: R(i),
      onThumbPositionChange: H,
      onThumbPointerDown: R(s),
      children: /* @__PURE__ */ f.jsx(
        j.div,
        {
          ...u,
          ref: k,
          style: { position: "absolute", ...u.style },
          onPointerDown: T(e.onPointerDown, (v) => {
            v.button === 0 && (v.target.setPointerCapture(v.pointerId), P.current = A.getBoundingClientRect(), I.current = document.body.style.webkitUserSelect, document.body.style.webkitUserSelect = "none", p.viewport && (p.viewport.style.scrollBehavior = "auto"), W(v));
          }),
          onPointerMove: T(e.onPointerMove, W),
          onPointerUp: T(e.onPointerUp, (v) => {
            const g = v.target;
            g.hasPointerCapture(v.pointerId) && g.releasePointerCapture(v.pointerId), document.body.style.webkitUserSelect = I.current, p.viewport && (p.viewport.style.scrollBehavior = ""), P.current = null;
          })
        }
      )
    }
  );
}, "ScrollAreaScrollbarImpl")), F = "ScrollAreaThumb", ye = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ S(function(e, t) {
    const { forceMount: r, ...a } = e, o = se(F, e.__scopeScrollArea);
    return /* @__PURE__ */ f.jsx(U, { present: r || o.hasThumb, children: /* @__PURE__ */ f.jsx(Le, { ref: t, ...a }) });
  }, "ScrollAreaThumb")
), Le = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ S(function(e, t) {
    const { __scopeScrollArea: r, style: a, ...o } = e, n = w(F, r), i = se(F, r), { onThumbPositionChange: s } = i, d = y(t, i.onThumbChange), b = c.useRef(void 0), h = z(() => {
      b.current && (b.current(), b.current = void 0);
    }, 100);
    return c.useEffect(() => {
      const m = n.viewport;
      if (m) {
        const u = /* @__PURE__ */ S(() => {
          if (h(), !b.current) {
            const p = De(m, s);
            b.current = p, s();
          }
        }, "handleScroll");
        return s(), m.addEventListener("scroll", u), () => m.removeEventListener("scroll", u);
      }
    }, [n.viewport, h, s]), /* @__PURE__ */ f.jsx(
      j.div,
      {
        "data-state": i.hasThumb ? "visible" : "hidden",
        ...o,
        ref: d,
        style: {
          width: "var(--radix-scroll-area-thumb-width)",
          height: "var(--radix-scroll-area-thumb-height)",
          ...a
        },
        onPointerDownCapture: T(e.onPointerDownCapture, (m) => {
          const p = m.target.getBoundingClientRect(), A = m.clientX - p.left, D = m.clientY - p.top;
          i.onThumbPointerDown({ x: A, y: D });
        }),
        onPointerUp: T(e.onPointerUp, i.onThumbPointerUp)
      }
    );
  }, "ScrollAreaThumbImpl")
), de = "ScrollAreaCorner", _e = /* @__PURE__ */ c.forwardRef(
  // blank line to reduce diff noise
  /* @__PURE__ */ S(function(e, t) {
    const r = w(de, e.__scopeScrollArea), a = !!(r.scrollbarX && r.scrollbarY);
    return r.type !== L.Scroll && a ? /* @__PURE__ */ f.jsx(je, { ...e, ref: t }) : null;
  }, "ScrollAreaCorner")
), je = /* @__PURE__ */ c.forwardRef(/* @__PURE__ */ S(function(e, t) {
  const { __scopeScrollArea: r, ...a } = e, o = w(de, r), [n, i] = c.useState(0), [s, d] = c.useState(0), b = !!(n && s), { onCornerWidthChange: h, onCornerHeightChange: m } = o;
  return E(o.scrollbarX, () => {
    const u = o.scrollbarX?.offsetHeight || 0;
    o.onCornerHeightChange(u), d(u);
  }), E(o.scrollbarY, () => {
    const u = o.scrollbarY?.offsetWidth || 0;
    o.onCornerWidthChange(u), i(u);
  }), c.useEffect(() => () => {
    h(0), m(0);
  }, [h, m]), b ? /* @__PURE__ */ f.jsx(
    j.div,
    {
      ...a,
      ref: t,
      style: {
        width: n,
        height: s,
        position: "absolute",
        right: o.dir === x.LTR ? 0 : void 0,
        left: o.dir === x.RTL ? 0 : void 0,
        bottom: 0,
        ...e.style
      }
    }
  ) : null;
}, "ScrollAreaCornerImpl"));
function N(l) {
  return l ? parseInt(l, 10) : 0;
}
S(N, "toInt");
function G(l, e) {
  const t = l / e;
  return isNaN(t) ? 0 : t;
}
S(G, "getThumbRatio");
function O(l) {
  const e = G(l.viewport, l.content), t = l.scrollbar.paddingStart + l.scrollbar.paddingEnd, r = (l.scrollbar.size - t) * e;
  return Math.max(r, 18);
}
S(O, "getThumbSize");
function ue(l, e, t, r = x.LTR) {
  const a = O(t), o = a / 2, n = e || o, i = a - n, s = t.scrollbar.paddingStart + n, d = t.scrollbar.size - t.scrollbar.paddingEnd - i, b = t.content - t.viewport, h = r === x.LTR ? [0, b] : [b * -1, 0];
  return J([s, d], h)(l);
}
S(ue, "getScrollPositionFromPointer");
function $(l, e, t = x.LTR) {
  const r = O(e), a = e.scrollbar.paddingStart + e.scrollbar.paddingEnd, o = e.scrollbar.size - a, n = e.content - e.viewport, i = o - r, s = t === x.LTR ? [0, n] : [n * -1, 0], d = pe(l, s);
  return J([0, n], [0, i])(d);
}
S($, "getThumbOffsetFromScroll");
function J(l, e) {
  return (t) => {
    if (l[0] === l[1] || e[0] === e[1]) return e[0];
    const r = (e[1] - e[0]) / (l[1] - l[0]);
    return e[0] + r * (t - l[0]);
  };
}
S(J, "linearScale");
function K(l, e) {
  return l > 0 && l < e;
}
S(K, "isScrollingWithinScrollbarBounds");
var De = /* @__PURE__ */ S((l, e = () => {
}) => {
  let t = { left: l.scrollLeft, top: l.scrollTop }, r = 0;
  function a() {
    const o = { left: l.scrollLeft, top: l.scrollTop }, n = t.left !== o.left, i = t.top !== o.top;
    (n || i) && e(), t = o, r = window.requestAnimationFrame(a);
  }
  return S(a, "loop"), a(), () => window.cancelAnimationFrame(r);
}, "addUnlinkedScrollListener");
function z(l, e) {
  const t = R(l), r = c.useRef(0);
  return c.useEffect(() => () => window.clearTimeout(r.current), []), c.useCallback(() => {
    window.clearTimeout(r.current), r.current = window.setTimeout(t, e);
  }, [t, e]);
}
S(z, "useDebounceCallback");
function E(l, e) {
  const t = R(e);
  me(() => {
    let r = 0;
    if (l) {
      const a = new ResizeObserver(() => {
        cancelAnimationFrame(r), r = window.requestAnimationFrame(t);
      });
      return a.observe(l), () => {
        window.cancelAnimationFrame(r), a.unobserve(l);
      };
    }
  }, [l, t]);
}
S(E, "useResizeObserver");
const He = c.forwardRef(({ className: l, children: e, ...t }, r) => /* @__PURE__ */ f.jsxs(
  le,
  {
    ref: r,
    className: ee("relative overflow-hidden", l),
    ...t,
    children: [
      /* @__PURE__ */ f.jsx(ge, { className: "h-full w-full rounded-[inherit]", children: e }),
      /* @__PURE__ */ f.jsx(fe, {}),
      /* @__PURE__ */ f.jsx(_e, {})
    ]
  }
));
He.displayName = le.displayName;
const fe = c.forwardRef(({ className: l, orientation: e = "vertical", ...t }, r) => /* @__PURE__ */ f.jsx(
  ce,
  {
    ref: r,
    orientation: e,
    className: ee(
      "flex touch-none select-none transition-colors",
      e === "vertical" && "h-full w-2.5 border-l border-l-transparent p-[1px]",
      e === "horizontal" && "h-2.5 flex-col border-t border-t-transparent p-[1px]",
      l
    ),
    ...t,
    children: /* @__PURE__ */ f.jsx(ye, { className: "relative flex-1 rounded-full bg-border" })
  }
));
fe.displayName = ce.displayName;
export {
  He as ScrollArea,
  fe as ScrollBar
};
