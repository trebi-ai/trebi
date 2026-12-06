import { w as d, a6 as O, dF as B, e as U, ap as H, cU as N, al as R, A as V, a2 as b, dB as z, M as K, c_ as A, c0 as q, dG as T, dH as k, dI as w, ak as G, cH as L, R as X } from "./extension-D_WX6s5S.js";
function ae(e, t, a) {
  a = a || {};
  var n = a.byIndex, i = a.stackedCoordDimension, r, o, c;
  j(t) ? r = t : (o = t.schema, r = o.dimensions, c = t.store);
  var x = !!(e && e.get("stack")), f, u, v, E, D = !0;
  function p(s) {
    return s.type !== "ordinal" && s.type !== "time";
  }
  if (d(r, function(s, M) {
    O(s) && (r[M] = s = {
      name: s
    }), p(s) || (D = !1);
  }), d(r, function(s, M) {
    x && !s.isExtraCoord && (!n && !f && s.ordinalMeta && (f = s), !u && p(s) && (!D || s.coordDim !== "x" && s.coordDim !== "angle") && (!i || i === s.coordDim) && (u = s));
  }), u && !n && !f && (n = !0), u) {
    v = "__\0ecstackresult_" + e.id, E = "__\0ecstackedover_" + e.id, f && (f.createInvertedIndices = !0);
    var C = u.coordDim, S = u.type, g = 0;
    d(r, function(s) {
      s.coordDim === C && g++;
    });
    var m = {
      name: v,
      coordDim: C,
      coordDimIndex: g,
      type: S,
      isExtraCoord: !0,
      isCalculationCoord: !0,
      storeDimIndex: r.length
    }, _ = {
      name: E,
      // This dimension contains stack base (generally, 0), so do not set it as
      // `stackedDimCoordDim` to avoid extent calculation, consider log scale.
      coordDim: E,
      coordDimIndex: g + 1,
      type: S,
      isExtraCoord: !0,
      isCalculationCoord: !0,
      storeDimIndex: r.length + 1
    };
    o ? (c && (m.storeDimIndex = c.ensureCalculationDimension(E, S), _.storeDimIndex = c.ensureCalculationDimension(v, S)), o.appendCalculationDimension(m), o.appendCalculationDimension(_)) : (r.push(m), r.push(_));
  }
  return {
    stackedDimension: u && u.name,
    stackedByDimension: f && f.name,
    isStackedByIndex: n,
    stackedOverDimension: E,
    stackResultDimension: v
  };
}
function j(e) {
  return !B(e.schema);
}
function J(e, t) {
  return !!t && t === e.getCalculationInfo("stackedDimension");
}
function re(e, t) {
  return J(e, t) ? e.getCalculationInfo("stackResultDimension") : t;
}
var l = 0, h = 1, Q = {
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
}, P = R(Q), W = 2, I = 3;
function ie(e, t, a) {
  var n;
  e = e || {};
  var i = N();
  if (i) {
    var r = i.createBreakScaleMapper(t, a);
    r.hasBreaks() && (d(P, function(o) {
      r[o] && (e[o] = U(r[o], r));
    }), n = r);
  }
  return n == null && Z(e, a), {
    brk: n,
    mapper: e
  };
}
function se(e, t) {
  d(P, function(a) {
    e[a] = t[a];
  });
}
function oe(e, t) {
  e.freeze = H;
}
function Y(e) {
  return e.getExtentUnsafe(l, W);
}
function F(e, t) {
  return e.getExtentUnsafe(h, t) || e.getExtentUnsafe(l, t);
}
function ce(e) {
  var t = F(e, I);
  return t[1] - t[0];
}
function ue(e) {
  var t = e.getExtentUnsafe(l, I);
  return t[1] - t[0];
}
function Z(e, t) {
  var a = e || {}, n = [];
  return a._extents = n, n[l] = t ? t.slice() : V(), b(a, $), a;
}
var $ = {
  needTransform: function() {
    return !1;
  },
  normalize: function(e) {
    var t = this._extents[h] || this._extents[l];
    return t[1] === t[0] ? 0.5 : (e - t[0]) / (t[1] - t[0]);
  },
  scale: function(e) {
    var t = this._extents[h] || this._extents[l];
    return e * (t[1] - t[0]) + t[0];
  },
  transformIn: function(e) {
    return e;
  },
  transformOut: function(e) {
    return e;
  },
  contain: function(e) {
    var t = F(this, null);
    return e >= t[0] && e <= t[1];
  },
  getExtent: function() {
    return this._extents[l].slice();
  },
  getExtentUnsafe: function(e) {
    return this._extents[e];
  },
  setExtent: function(e, t) {
    y(this._extents, l, e, t);
  },
  setExtent2: function(e, t, a) {
    var n = this._extents;
    n[e] || (n[e] = n[l].slice()), y(n, e, t, a);
  },
  freeze: function() {
  }
};
function y(e, t, a, n) {
  z(a, n) && (e[t][0] = a, e[t][1] = n);
}
function fe(e) {
  return ee(e) || te(e);
}
function ee(e) {
  return e.type === "interval";
}
function le(e) {
  return e.type === "time";
}
function te(e) {
  return e.type === "log";
}
function ve(e) {
  return e.type === "ordinal";
}
function xe(e) {
  var t = w(e), a = T(10, t), n = L(e / a);
  return n ? n === 2 ? n = 3 : n === 3 ? n = 5 : n *= 2 : n = 1, G(n * a, -t);
}
function Ee(e) {
  return q(e) + 2;
}
function de(e, t) {
  return k(e) / k(t);
}
function Se(e, t, a) {
  var n = a && a.lookup;
  if (n) {
    for (var i = 0; i < n.from.length; i++)
      if (e === n.from[i])
        return n.to[i];
  }
  return T(t, e);
}
function ge(e, t, a) {
  var n = e.slice();
  if (n[0] === n[1]) {
    var i = a && a.ctnShp;
    if (n[0] !== 0) {
      var r = K(n[0]);
      t[1] || (n[1] += r / 2), n[0] -= r / 2;
    } else
      i && (n[0] = -1), n[1] = 1;
  }
  return (!A(n[0]) || !A(n[1])) && (n[0] = 0, n[1] = 1), n[1] < n[0] && n.reverse(), n;
}
function me(e, t) {
  return [e[0] !== t[0], e[1] !== t[1]];
}
function _e(e, t) {
  return e = e || t, L(X(e, 1));
}
function he(e, t, a) {
  var n = Y(e), i = n[0], r = e.count(), o = Math.max((t || 0) + 1, 1);
  i !== 0 && o > 1 && r / o > 2 && (i = Math.round(Math.ceil(i / o) * o)), i !== n[0] && x(n[0], !0, !0);
  for (var c = i; c <= n[1]; c += o)
    x(c, !1, c === n[0] || c === n[1]);
  c - o !== n[1] && x(n[1], !0, !0);
  function x(f, u, v) {
    a({
      value: f,
      offInterval: u
    }, v);
  }
}
export {
  h as S,
  ve as a,
  F as b,
  te as c,
  ge as d,
  ae as e,
  Ee as f,
  re as g,
  xe as h,
  J as i,
  ee as j,
  le as k,
  _e as l,
  ue as m,
  fe as n,
  he as o,
  se as p,
  ie as q,
  oe as r,
  Y as s,
  Se as t,
  l as u,
  de as v,
  W as w,
  me as x,
  ce as y
};
