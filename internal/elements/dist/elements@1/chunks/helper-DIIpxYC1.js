import { w as d, a8 as F, dJ as V, e as z, at as B, cY as U, ap as R, A as H, a4 as b, J as M, dF as K, am as q, N as w, d2 as T, c4 as J, dK as N, dL as k, dM as X, ao as j, cK as L, T as G } from "./extension-BzMhdOlg.js";
function ie(e, t, r) {
  r = r || {};
  var n = r.byIndex, i = r.stackedCoordDimension, a, o, c;
  Y(t) ? a = t : (o = t.schema, a = o.dimensions, c = t.store);
  var E = !!(e && e.get("stack")), f, u, v, x, D = !0;
  function h(s) {
    return s.type !== "ordinal" && s.type !== "time";
  }
  if (d(a, function(s, A) {
    F(s) && (a[A] = s = {
      name: s
    }), h(s) || (D = !1);
  }), d(a, function(s, A) {
    E && !s.isExtraCoord && (!n && !f && s.ordinalMeta && (f = s), !u && h(s) && (!D || s.coordDim !== "x" && s.coordDim !== "angle") && (!i || i === s.coordDim) && (u = s));
  }), u && !n && !f && (n = !0), u) {
    v = "__\0ecstackresult_" + e.id, x = "__\0ecstackedover_" + e.id, f && (f.createInvertedIndices = !0);
    var C = u.coordDim, S = u.type, _ = 0;
    d(a, function(s) {
      s.coordDim === C && _++;
    });
    var g = {
      name: v,
      coordDim: C,
      coordDimIndex: _,
      type: S,
      isExtraCoord: !0,
      isCalculationCoord: !0,
      storeDimIndex: a.length
    }, m = {
      name: x,
      // This dimension contains stack base (generally, 0), so do not set it as
      // `stackedDimCoordDim` to avoid extent calculation, consider log scale.
      coordDim: x,
      coordDimIndex: _ + 1,
      type: S,
      isExtraCoord: !0,
      isCalculationCoord: !0,
      storeDimIndex: a.length + 1
    };
    o ? (c && (g.storeDimIndex = c.ensureCalculationDimension(x, S), m.storeDimIndex = c.ensureCalculationDimension(v, S)), o.appendCalculationDimension(g), o.appendCalculationDimension(m)) : (a.push(g), a.push(m));
  }
  return {
    stackedDimension: u && u.name,
    stackedByDimension: f && f.name,
    isStackedByIndex: n,
    stackedOverDimension: x,
    stackResultDimension: v
  };
}
function Y(e) {
  return !V(e.schema);
}
function Q(e, t) {
  return !!t && t === e.getCalculationInfo("stackedDimension");
}
function se(e, t) {
  return Q(e, t) ? e.getCalculationInfo("stackResultDimension") : t;
}
var l = 0, p = 1, W = {
  needTransform: 1,
  normalize: 1,
  scale: 1,
  transformIn: 1,
  transformOut: 1,
  contain: 1,
  getExtent: 1,
  getExtentUnsafe: 1,
  setExtent: 1,
  setExtent2: 1,
  getFilter: 1,
  sanitize: 1,
  getDefaultStartValue: 1,
  freeze: 1
}, O = R(W), Z = 2, P = 3;
function oe(e, t, r) {
  var n;
  e = e || {};
  var i = U();
  if (i) {
    var a = i.createBreakScaleMapper(t, r);
    a.hasBreaks() && (d(O, function(o) {
      a[o] && (e[o] = z(a[o], a));
    }), n = a);
  }
  return n == null && ee(e, r), {
    brk: n,
    mapper: e
  };
}
function ce(e, t) {
  d(O, function(r) {
    e[r] = t[r];
  });
}
function ue(e, t) {
  e.freeze = B, process.env.NODE_ENV !== "production" && (e.freeze = function() {
    t.freeze();
  });
}
function $(e) {
  return e.getExtentUnsafe(l, Z);
}
function I(e, t) {
  return e.getExtentUnsafe(p, t) || e.getExtentUnsafe(l, t);
}
function fe(e) {
  var t = I(e, P);
  return t[1] - t[0];
}
function le(e) {
  var t = e.getExtentUnsafe(l, P);
  return t[1] - t[0];
}
function ee(e, t) {
  var r = e || {}, n = [];
  return r._extents = n, n[l] = t ? t.slice() : H(), b(r, te), r;
}
var te = {
  needTransform: function() {
    return !1;
  },
  normalize: function(e) {
    var t = this._extents[p] || this._extents[l];
    return t[1] === t[0] ? 0.5 : (e - t[0]) / (t[1] - t[0]);
  },
  scale: function(e) {
    var t = this._extents[p] || this._extents[l];
    return e * (t[1] - t[0]) + t[0];
  },
  transformIn: function(e) {
    return e;
  },
  transformOut: function(e) {
    return e;
  },
  contain: function(e) {
    var t = I(this, null);
    return e >= t[0] && e <= t[1];
  },
  getExtent: function() {
    return this._extents[l].slice();
  },
  getExtentUnsafe: function(e) {
    return this._extents[e];
  },
  setExtent: function(e, t) {
    process.env.NODE_ENV !== "production" && M(!this._frozen), y(this._extents, l, e, t);
  },
  setExtent2: function(e, t, r) {
    process.env.NODE_ENV !== "production" && M(!this._frozen);
    var n = this._extents;
    n[e] || (n[e] = n[l].slice()), y(n, e, t, r);
  },
  freeze: function() {
    process.env.NODE_ENV !== "production" && (this._frozen = !0);
  }
};
function y(e, t, r, n) {
  K(r, n) ? (e[t][0] = r, e[t][1] = n) : process.env.NODE_ENV !== "production" && r != null && n != null && r <= n && q("Invalid setExtent call - start: " + r + ", end: " + n);
}
function ve(e) {
  return ne(e) || re(e);
}
function ne(e) {
  return e.type === "interval";
}
function Ee(e) {
  return e.type === "time";
}
function re(e) {
  return e.type === "log";
}
function xe(e) {
  return e.type === "ordinal";
}
function de(e) {
  var t = X(e), r = N(10, t), n = L(e / r);
  return n ? n === 2 ? n = 3 : n === 3 ? n = 5 : n *= 2 : n = 1, j(n * r, -t);
}
function Se(e) {
  return J(e) + 2;
}
function _e(e, t) {
  return k(e) / k(t);
}
function ge(e, t, r) {
  var n = r && r.lookup;
  if (n) {
    for (var i = 0; i < n.from.length; i++)
      if (e === n.from[i])
        return n.to[i];
  }
  return N(t, e);
}
function me(e, t, r) {
  var n = e.slice();
  if (n[0] === n[1]) {
    var i = r && r.ctnShp;
    if (n[0] !== 0) {
      var a = w(n[0]);
      t[1] || (n[1] += a / 2), n[0] -= a / 2;
    } else
      i && (n[0] = -1), n[1] = 1;
  }
  return (!T(n[0]) || !T(n[1])) && (n[0] = 0, n[1] = 1), n[1] < n[0] && n.reverse(), n;
}
function pe(e, t) {
  return [e[0] !== t[0], e[1] !== t[1]];
}
function De(e, t) {
  return e = e || t, L(G(e, 1));
}
function he(e, t, r) {
  var n = $(e), i = n[0], a = e.count(), o = Math.max((t || 0) + 1, 1);
  i !== 0 && o > 1 && a / o > 2 && (i = Math.round(Math.ceil(i / o) * o)), i !== n[0] && E(n[0], !0, !0);
  for (var c = i; c <= n[1]; c += o)
    E(c, !1, c === n[0] || c === n[1]);
  c - o !== n[1] && E(n[1], !0, !0);
  function E(f, u, v) {
    r({
      value: f,
      offInterval: u
    }, v);
  }
}
export {
  p as S,
  xe as a,
  I as b,
  re as c,
  me as d,
  ie as e,
  Se as f,
  se as g,
  de as h,
  Q as i,
  ne as j,
  Ee as k,
  De as l,
  le as m,
  ve as n,
  he as o,
  ce as p,
  oe as q,
  ue as r,
  $ as s,
  ge as t,
  l as u,
  _e as v,
  Z as w,
  pe as x,
  fe as y
};
