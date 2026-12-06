import { dD as v, b3 as k, w as x, K, D as o, a8 as N, dE as w, M as T, H as d, R as B } from "./extension-D_WX6s5S.js";
import { y as R, a as F } from "./helper-CzJ_M5_D.js";
var D = K(), S = "|&", u = k(), G = -2, j = -1, b = k();
function O(e, a) {
  var r = e.model, t = u(v(r.ecModel)).keyed, i = t && t.get(a);
  return i && i.get(r.uid);
}
function L(e, a) {
  return _(O(e, a));
}
function U(e, a) {
  var r = [];
  return M(e.model.ecModel, function(t) {
    for (var i = 0; i < a.length; i++)
      a[i] && t.serByIdx[a[i].seriesIndex] && r.push(_(t));
  }), r;
}
function M(e, a) {
  var r = u(v(e)).keyed;
  r && r.each(function(t, i) {
    t.each(function(n, s) {
      a(n, i, s);
    });
  });
}
function _(e) {
  return {
    liPosMinGap: e ? e.liPosMinGap : void 0
  };
}
function z(e, a) {
  var r = e.model.ecModel, t = u(v(r)).axSer;
  t && E(r, t.get(e.model.uid), a);
}
function J(e, a, r) {
  var t = O(e, a);
  t && E(e.model.ecModel, t.sers, r);
}
function E(e, a, r) {
  if (a)
    for (var t = 0; t < a.length; t++) {
      var i = a[t];
      e.isSeriesFiltered(i) || r(i);
    }
}
function Q(e, a, r) {
  var t = u(v(e)).keyed, i = t && t.get(a);
  i && i.each(function(n) {
    r(n.axis);
  });
}
function Z(e, a) {
  var r = e.model, t = u(v(r.ecModel)).keys;
  t && x(t.get(r.uid), function(i) {
    a(i);
  });
}
function V(e) {
  var a = b(w(e)), r = a.keyed || (a.keyed = o());
  M(e, function(t, i, n) {
    var s = r.get(i) || r.set(i, o()), l = s.get(n) || s.set(n, {});
    t.metrics.liPosMinGap && C.liPosMinGap(e, t, l);
  });
}
function $(e, a) {
  C[e] = a;
}
var C = {};
function ee(e, a, r) {
  if (e) {
    var t = a.ecModel, i = u(v(t)), n = e.model.uid, s = i.axSer || (i.axSer = o()), l = s.get(n) || s.set(n, []);
    l.push(a);
    var c = a.subType, g = a.getBaseAxis() === e, y = I.get(h(c, g, r)) || I.get(h(c, g, null));
    if (y) {
      var p = i.keyed || (i.keyed = o()), m = i.keys || (i.keys = o()), A = y.key, P = p.get(A) || p.set(A, o()), f = P.get(n);
      f || (f = P.set(n, {
        axis: e,
        sers: [],
        serByIdx: []
      }), f.metrics = y.getMetrics(e), (m.get(n) || m.set(n, [])).push(A)), f.sers.push(a), f.serByIdx[a.seriesIndex] = a;
    }
  }
}
function h(e, a, r) {
  return e + S + N(a, !0) + S + (r || "");
}
function ae(e, a) {
  var r = h(a.seriesType, a.baseAxis, a.coordSysType);
  I.set(r, a), D(e, function() {
    e.registerProcessor(e.PRIORITY.PROCESSOR.AXIS_STATISTICS, {
      // NOTE: Theoretically, `appendData` requires `dirtyOnOverallProgress: true` here to re-calculate them.
      // But this OVERALL_STAGE_TASK is applied to all series (no `getTargetSeries` specified),
      // `dirtyOnOverallProgress: true` can cause irrelevant series (e.g., series on geo)
      // to be re-rendered when `appendData` is called, which cause `appendData` meaningless,
      // thereby not setting `dirtyOnOverallProgress: true`.
      overallReset: V
    });
  });
}
var I = o(), W = 0.8;
function re(e, a) {
  a = a || {};
  var r = {
    w: NaN,
    w2: NaN
  }, t = e.scale, i = a.fromStat, n = a.min, s = R(t);
  d(s) || (s = NaN);
  var l = e.getExtent(), c = T(l[1] - l[0]);
  return F(t) ? H(r, e, s, c) : i && X(r, e, s, c, i), n != null && (r.w = d(r.w) ? B(n, r.w) : n), r;
}
function H(e, a, r, t) {
  var i = a.onBand, n = r + (i ? 1 : 0);
  n === 0 && (n = 1), e.w = t / n, !i && r && t && (e.w2 = e.w * r / t);
}
function X(e, a, r, t, i) {
  var n = !1, s = -1 / 0;
  x(i.key ? [L(a, i.key)] : U(a, i.sers || []), function(l) {
    var c = l.liPosMinGap;
    c != null && (c > 0 ? (c > s && (s = c), n = !1) : c === G && (n = !0));
  }), d(r) && r > 0 && d(s) ? (e.w = t / r * s, e.w2 = s) : n && (e.w = t * W, e.w2 = e.w * r / t);
}
export {
  S as A,
  j as L,
  G as a,
  ae as b,
  re as c,
  Q as d,
  E as e,
  J as f,
  ee as g,
  z as h,
  Z as i,
  $ as r
};
