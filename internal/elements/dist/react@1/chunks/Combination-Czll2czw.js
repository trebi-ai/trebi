import { r as o } from "./index-C_rwqks3.js";
var ce = Object.defineProperty, V = (e, t) => ce(e, "name", { value: t, configurable: !0 }), L = 0, P = null;
function ie(e) {
  return $(), e.children;
}
V(ie, "FocusGuards");
function $() {
  o.useEffect(() => {
    P || (P = { start: Y(), end: Y() });
    const { start: e, end: t } = P;
    return document.body.firstElementChild !== e && document.body.insertAdjacentElement("afterbegin", e), document.body.lastElementChild !== t && document.body.insertAdjacentElement("beforeend", t), L++, () => {
      L === 1 && (P?.start.remove(), P?.end.remove(), P = null), L = Math.max(0, L - 1);
    };
  }, []);
}
V($, "useFocusGuards");
function Y() {
  const e = document.createElement("span");
  return e.setAttribute("data-radix-focus-guard", ""), e.tabIndex = 0, e.style.outline = "none", e.style.opacity = "0", e.style.position = "fixed", e.style.pointerEvents = "none", e;
}
V(Y, "createFocusGuard");
var b = function() {
  return b = Object.assign || function(t) {
    for (var r, n = 1, a = arguments.length; n < a; n++) {
      r = arguments[n];
      for (var i in r) Object.prototype.hasOwnProperty.call(r, i) && (t[i] = r[i]);
    }
    return t;
  }, b.apply(this, arguments);
};
function q(e, t) {
  var r = {};
  for (var n in e) Object.prototype.hasOwnProperty.call(e, n) && t.indexOf(n) < 0 && (r[n] = e[n]);
  if (e != null && typeof Object.getOwnPropertySymbols == "function")
    for (var a = 0, n = Object.getOwnPropertySymbols(e); a < n.length; a++)
      t.indexOf(n[a]) < 0 && Object.prototype.propertyIsEnumerable.call(e, n[a]) && (r[n[a]] = e[n[a]]);
  return r;
}
function le(e, t, r) {
  for (var n = 0, a = t.length, i; n < a; n++)
    (i || !(n in t)) && (i || (i = Array.prototype.slice.call(t, 0, n)), i[n] = t[n]);
  return e.concat(i || t);
}
var A = "right-scroll-bar-position", I = "width-before-scroll-bar", ue = "with-scroll-bars-hidden", se = "--removed-body-scroll-bar-size";
function F(e, t) {
  return typeof e == "function" ? e(t) : e && (e.current = t), e;
}
function fe(e, t) {
  var r = o.useState(function() {
    return {
      // value
      value: e,
      // last callback
      callback: t,
      // "memoized" public interface
      facade: {
        get current() {
          return r.value;
        },
        set current(n) {
          var a = r.value;
          a !== n && (r.value = n, r.callback(n, a));
        }
      }
    };
  })[0];
  return r.callback = t, r.facade;
}
var de = typeof window < "u" ? o.useLayoutEffect : o.useEffect, z = /* @__PURE__ */ new WeakMap();
function ve(e, t) {
  var r = fe(null, function(n) {
    return e.forEach(function(a) {
      return F(a, n);
    });
  });
  return de(function() {
    var n = z.get(r);
    if (n) {
      var a = new Set(n), i = new Set(e), u = r.current;
      a.forEach(function(l) {
        i.has(l) || F(l, null);
      }), i.forEach(function(l) {
        a.has(l) || F(l, u);
      });
    }
    z.set(r, e);
  }, [e]), r;
}
function he(e) {
  return e;
}
function me(e, t) {
  t === void 0 && (t = he);
  var r = [], n = !1, a = {
    read: function() {
      if (n)
        throw new Error("Sidecar: could not `read` from an `assigned` medium. `read` could be used only with `useMedium`.");
      return r.length ? r[r.length - 1] : e;
    },
    useMedium: function(i) {
      var u = t(i, n);
      return r.push(u), function() {
        r = r.filter(function(l) {
          return l !== u;
        });
      };
    },
    assignSyncMedium: function(i) {
      for (n = !0; r.length; ) {
        var u = r;
        r = [], u.forEach(i);
      }
      r = {
        push: function(l) {
          return i(l);
        },
        filter: function() {
          return r;
        }
      };
    },
    assignMedium: function(i) {
      n = !0;
      var u = [];
      if (r.length) {
        var l = r;
        r = [], l.forEach(i), u = r;
      }
      var m = function() {
        var v = u;
        u = [], v.forEach(i);
      }, g = function() {
        return Promise.resolve().then(m);
      };
      g(), r = {
        push: function(v) {
          u.push(v), g();
        },
        filter: function(v) {
          return u = u.filter(v), r;
        }
      };
    }
  };
  return a;
}
function ge(e) {
  e === void 0 && (e = {});
  var t = me(null);
  return t.options = b({ async: !0, ssr: !1 }, e), t;
}
var J = function(e) {
  var t = e.sideCar, r = q(e, ["sideCar"]);
  if (!t)
    throw new Error("Sidecar: please provide `sideCar` property to import the right car");
  var n = t.read();
  if (!n)
    throw new Error("Sidecar medium not found");
  return o.createElement(n, b({}, r));
};
J.isSideCarExport = !0;
function ye(e, t) {
  return e.useMedium(t), J;
}
var ee = ge(), D = function() {
}, W = o.forwardRef(function(e, t) {
  var r = o.useRef(null), n = o.useState({
    onScrollCapture: D,
    onWheelCapture: D,
    onTouchMoveCapture: D
  }), a = n[0], i = n[1], u = e.forwardProps, l = e.children, m = e.className, g = e.removeScrollBar, v = e.enabled, C = e.shards, k = e.sideCar, E = e.noRelative, R = e.noIsolation, c = e.inert, s = e.allowPinchZoom, h = e.as, f = h === void 0 ? "div" : h, y = e.gapMode, S = q(e, ["forwardProps", "children", "className", "removeScrollBar", "enabled", "shards", "sideCar", "noRelative", "noIsolation", "inert", "allowPinchZoom", "as", "gapMode"]), d = k, w = ve([r, t]), p = b(b({}, S), a);
  return o.createElement(
    o.Fragment,
    null,
    v && o.createElement(d, { sideCar: ee, removeScrollBar: g, shards: C, noRelative: E, noIsolation: R, inert: c, setCallbacks: i, allowPinchZoom: !!s, lockRef: r, gapMode: y }),
    u ? o.cloneElement(o.Children.only(l), b(b({}, p), { ref: w })) : o.createElement(f, b({}, p, { className: m, ref: w }), l)
  );
});
W.defaultProps = {
  enabled: !0,
  removeScrollBar: !0,
  inert: !1
};
W.classNames = {
  fullWidth: I,
  zeroRight: A
};
var be = function() {
  if (typeof __webpack_nonce__ < "u")
    return __webpack_nonce__;
};
function Se() {
  if (!document)
    return null;
  var e = document.createElement("style");
  e.type = "text/css";
  var t = be();
  return t && e.setAttribute("nonce", t), e;
}
function we(e, t) {
  e.styleSheet ? e.styleSheet.cssText = t : e.appendChild(document.createTextNode(t));
}
function pe(e) {
  var t = document.head || document.getElementsByTagName("head")[0];
  t.appendChild(e);
}
var Ce = function() {
  var e = 0, t = null;
  return {
    add: function(r) {
      e == 0 && (t = Se()) && (we(t, r), pe(t)), e++;
    },
    remove: function() {
      e--, !e && t && (t.parentNode && t.parentNode.removeChild(t), t = null);
    }
  };
}, Ee = function() {
  var e = Ce();
  return function(t, r) {
    o.useEffect(function() {
      return e.add(t), function() {
        e.remove();
      };
    }, [t && r]);
  };
}, te = function() {
  var e = Ee(), t = function(r) {
    var n = r.styles, a = r.dynamic;
    return e(n, a), null;
  };
  return t;
}, Re = {
  left: 0,
  top: 0,
  right: 0,
  gap: 0
}, X = function(e) {
  return parseInt(e || "", 10) || 0;
}, ke = function(e) {
  var t = window.getComputedStyle(document.body), r = t[e === "padding" ? "paddingLeft" : "marginLeft"], n = t[e === "padding" ? "paddingTop" : "marginTop"], a = t[e === "padding" ? "paddingRight" : "marginRight"];
  return [X(r), X(n), X(a)];
}, Pe = function(e) {
  if (e === void 0 && (e = "margin"), typeof window > "u")
    return Re;
  var t = ke(e), r = document.documentElement.clientWidth, n = window.innerWidth;
  return {
    left: t[0],
    top: t[1],
    right: t[2],
    gap: Math.max(0, n - r + t[2] - t[0])
  };
}, Ne = te(), x = "data-scroll-locked", Te = function(e, t, r, n) {
  var a = e.left, i = e.top, u = e.right, l = e.gap;
  return r === void 0 && (r = "margin"), `
  .`.concat(ue, ` {
   overflow: hidden `).concat(n, `;
   padding-right: `).concat(l, "px ").concat(n, `;
  }
  body[`).concat(x, `] {
    overflow: hidden `).concat(n, `;
    overscroll-behavior: contain;
    `).concat([
    t && "position: relative ".concat(n, ";"),
    r === "margin" && `
    padding-left: `.concat(a, `px;
    padding-top: `).concat(i, `px;
    padding-right: `).concat(u, `px;
    margin-left:0;
    margin-top:0;
    margin-right: `).concat(l, "px ").concat(n, `;
    `),
    r === "padding" && "padding-right: ".concat(l, "px ").concat(n, ";")
  ].filter(Boolean).join(""), `
  }
  
  .`).concat(A, ` {
    right: `).concat(l, "px ").concat(n, `;
  }
  
  .`).concat(I, ` {
    margin-right: `).concat(l, "px ").concat(n, `;
  }
  
  .`).concat(A, " .").concat(A, ` {
    right: 0 `).concat(n, `;
  }
  
  .`).concat(I, " .").concat(I, ` {
    margin-right: 0 `).concat(n, `;
  }
  
  body[`).concat(x, `] {
    `).concat(se, ": ").concat(l, `px;
  }
`);
}, Z = function() {
  var e = parseInt(document.body.getAttribute(x) || "0", 10);
  return isFinite(e) ? e : 0;
}, xe = function() {
  o.useEffect(function() {
    return document.body.setAttribute(x, (Z() + 1).toString()), function() {
      var e = Z() - 1;
      e <= 0 ? document.body.removeAttribute(x) : document.body.setAttribute(x, e.toString());
    };
  }, []);
}, Me = function(e) {
  var t = e.noRelative, r = e.noImportant, n = e.gapMode, a = n === void 0 ? "margin" : n;
  xe();
  var i = o.useMemo(function() {
    return Pe(a);
  }, [a]);
  return o.createElement(Ne, { styles: Te(i, !t, a, r ? "" : "!important") });
}, G = !1;
if (typeof window < "u")
  try {
    var B = Object.defineProperty({}, "passive", {
      get: function() {
        return G = !0, !0;
      }
    });
    window.addEventListener("test", B, B), window.removeEventListener("test", B, B);
  } catch {
    G = !1;
  }
var N = G ? { passive: !1 } : !1, Le = function(e) {
  return e.tagName === "TEXTAREA";
}, ne = function(e, t) {
  if (!(e instanceof Element))
    return !1;
  var r = window.getComputedStyle(e);
  return (
    // not-not-scrollable
    r[t] !== "hidden" && // contains scroll inside self
    !(r.overflowY === r.overflowX && !Le(e) && r[t] === "visible")
  );
}, Be = function(e) {
  return ne(e, "overflowY");
}, Oe = function(e) {
  return ne(e, "overflowX");
}, Q = function(e, t) {
  var r = t.ownerDocument, n = t;
  do {
    typeof ShadowRoot < "u" && n instanceof ShadowRoot && (n = n.host);
    var a = re(e, n);
    if (a) {
      var i = ae(e, n), u = i[1], l = i[2];
      if (u > l)
        return !0;
    }
    n = n.parentNode;
  } while (n && n !== r.body);
  return !1;
}, Ae = function(e) {
  var t = e.scrollTop, r = e.scrollHeight, n = e.clientHeight;
  return [
    t,
    r,
    n
  ];
}, Ie = function(e) {
  var t = e.scrollLeft, r = e.scrollWidth, n = e.clientWidth;
  return [
    t,
    r,
    n
  ];
}, re = function(e, t) {
  return e === "v" ? Be(t) : Oe(t);
}, ae = function(e, t) {
  return e === "v" ? Ae(t) : Ie(t);
}, We = function(e, t) {
  return e === "h" && t === "rtl" ? -1 : 1;
}, je = function(e, t, r, n, a) {
  var i = We(e, window.getComputedStyle(t).direction), u = i * n, l = r.target, m = t.contains(l), g = !1, v = u > 0, C = 0, k = 0;
  do {
    if (!l)
      break;
    var E = ae(e, l), R = E[0], c = E[1], s = E[2], h = c - s - i * R;
    (R || h) && re(e, l) && (C += h, k += R);
    var f = l.parentNode;
    l = f && f.nodeType === Node.DOCUMENT_FRAGMENT_NODE ? f.host : f;
  } while (
    // portaled content
    !m && l !== document.body || // self content
    m && (t.contains(l) || t === l)
  );
  return (v && Math.abs(C) < 1 || !v && Math.abs(k) < 1) && (g = !0), g;
}, O = function(e) {
  return "changedTouches" in e ? [e.changedTouches[0].clientX, e.changedTouches[0].clientY] : [0, 0];
}, U = function(e) {
  return [e.deltaX, e.deltaY];
}, K = function(e) {
  return e && "current" in e ? e.current : e;
}, Fe = function(e, t) {
  return e[0] === t[0] && e[1] === t[1];
}, De = function(e) {
  return `
  .block-interactivity-`.concat(e, ` {pointer-events: none;}
  .allow-interactivity-`).concat(e, ` {pointer-events: all;}
`);
}, Xe = 0, T = [];
function Ye(e) {
  var t = o.useRef([]), r = o.useRef([0, 0]), n = o.useRef(), a = o.useState(Xe++)[0], i = o.useState(te)[0], u = o.useRef(e);
  o.useEffect(function() {
    u.current = e;
  }, [e]), o.useEffect(function() {
    if (e.inert) {
      document.body.classList.add("block-interactivity-".concat(a));
      var c = le([e.lockRef.current], (e.shards || []).map(K)).filter(Boolean);
      return c.forEach(function(s) {
        return s.classList.add("allow-interactivity-".concat(a));
      }), function() {
        document.body.classList.remove("block-interactivity-".concat(a)), c.forEach(function(s) {
          return s.classList.remove("allow-interactivity-".concat(a));
        });
      };
    }
  }, [e.inert, e.lockRef.current, e.shards]);
  var l = o.useCallback(function(c, s) {
    if ("touches" in c && c.touches.length === 2 || c.type === "wheel" && c.ctrlKey)
      return !u.current.allowPinchZoom;
    var h = O(c), f = r.current, y = "deltaX" in c ? c.deltaX : f[0] - h[0], S = "deltaY" in c ? c.deltaY : f[1] - h[1], d, w = c.target, p = Math.abs(y) > Math.abs(S) ? "h" : "v";
    if ("touches" in c && p === "h" && w.type === "range")
      return !1;
    var H = window.getSelection(), j = H && H.anchorNode, oe = j ? j === w || j.contains(w) : !1;
    if (oe)
      return !1;
    var M = Q(p, w);
    if (!M)
      return !0;
    if (M ? d = p : (d = p === "v" ? "h" : "v", M = Q(p, w)), !M)
      return !1;
    if (!n.current && "changedTouches" in c && (y || S) && (n.current = d), !d)
      return !0;
    var _ = n.current || d;
    return je(_, s, c, _ === "h" ? y : S);
  }, []), m = o.useCallback(function(c) {
    var s = c;
    if (!(!T.length || T[T.length - 1] !== i)) {
      var h = "deltaY" in s ? U(s) : O(s), f = t.current.filter(function(d) {
        return d.name === s.type && (d.target === s.target || s.target === d.shadowParent) && Fe(d.delta, h);
      })[0];
      if (f && f.should) {
        s.cancelable && s.preventDefault();
        return;
      }
      if (!f) {
        var y = (u.current.shards || []).map(K).filter(Boolean).filter(function(d) {
          return d.contains(s.target);
        }), S = y.length > 0 ? l(s, y[0]) : !u.current.noIsolation;
        S && s.cancelable && s.preventDefault();
      }
    }
  }, []), g = o.useCallback(function(c, s, h, f) {
    var y = { name: c, delta: s, target: h, should: f, shadowParent: Ge(h) };
    t.current.push(y), setTimeout(function() {
      t.current = t.current.filter(function(S) {
        return S !== y;
      });
    }, 1);
  }, []), v = o.useCallback(function(c) {
    r.current = O(c), n.current = void 0;
  }, []), C = o.useCallback(function(c) {
    g(c.type, U(c), c.target, l(c, e.lockRef.current));
  }, []), k = o.useCallback(function(c) {
    g(c.type, O(c), c.target, l(c, e.lockRef.current));
  }, []);
  o.useEffect(function() {
    return T.push(i), e.setCallbacks({
      onScrollCapture: C,
      onWheelCapture: C,
      onTouchMoveCapture: k
    }), document.addEventListener("wheel", m, N), document.addEventListener("touchmove", m, N), document.addEventListener("touchstart", v, N), function() {
      T = T.filter(function(c) {
        return c !== i;
      }), document.removeEventListener("wheel", m, N), document.removeEventListener("touchmove", m, N), document.removeEventListener("touchstart", v, N);
    };
  }, []);
  var E = e.removeScrollBar, R = e.inert;
  return o.createElement(
    o.Fragment,
    null,
    R ? o.createElement(i, { styles: De(a) }) : null,
    E ? o.createElement(Me, { noRelative: e.noRelative, gapMode: e.gapMode }) : null
  );
}
function Ge(e) {
  for (var t = null; e !== null; )
    e instanceof ShadowRoot && (t = e.host, e = e.host), e = e.parentNode;
  return t;
}
const Ve = ye(ee, Ye);
var He = o.forwardRef(function(e, t) {
  return o.createElement(W, b({}, e, { ref: t, sideCar: Ve }));
});
He.classNames = W.classNames;
export {
  He as R,
  $ as u
};
