import { J as o, dH as d, b7 as M, w as C, M as F, D as v, dI as R, ab as K, N as b, H as y, T as G } from "./extension-BzMhdOlg.js";
import { y as L, a as U } from "./helper-DIIpxYC1.js";
var W = F(), I = "|&", f = M(), H = -2, ee = -1, X = M(), l;
process.env.NODE_ENV !== "production" && (l = function(e) {
  o(e && e.model && e.model.uid && e.model.ecModel);
});
function _(e, r) {
  var n = e.model, i = f(d(n.ecModel)).keyed, a = i && i.get(r);
  return a && a.get(n.uid);
}
function Y(e, r) {
  return process.env.NODE_ENV !== "production" && (o(r != null), l(e)), w(_(e, r));
}
function q(e, r) {
  process.env.NODE_ENV !== "production" && l(e);
  var n = [];
  return T(e.model.ecModel, function(i) {
    for (var a = 0; a < r.length; a++)
      r[a] && i.serByIdx[r[a].seriesIndex] && n.push(w(i));
  }), n;
}
function T(e, r) {
  var n = f(d(e)).keyed;
  n && n.each(function(i, a) {
    i.each(function(s, t) {
      r(s, a, t);
    });
  });
}
function w(e) {
  return {
    liPosMinGap: e ? e.liPosMinGap : void 0
  };
}
function re(e, r) {
  process.env.NODE_ENV !== "production" && l(e);
  var n = e.model.ecModel, i = f(d(n)).axSer;
  i && B(n, i.get(e.model.uid), r);
}
function ne(e, r, n) {
  process.env.NODE_ENV !== "production" && (o(r != null), l(e));
  var i = _(e, r);
  i && B(e.model.ecModel, i.sers, n);
}
function B(e, r, n) {
  if (r)
    for (var i = 0; i < r.length; i++) {
      var a = r[i];
      e.isSeriesFiltered(a) || n(a);
    }
}
function ae(e, r, n) {
  process.env.NODE_ENV !== "production" && o(r != null);
  var i = f(d(e)).keyed, a = i && i.get(r);
  a && a.each(function(s) {
    process.env.NODE_ENV !== "production" && o(s.sers.length > 0), n(s.axis);
  });
}
function ie(e, r) {
  process.env.NODE_ENV !== "production" && l(e);
  var n = e.model, i = f(d(n.ecModel)).keys;
  i && C(i.get(n.uid), function(a) {
    if (process.env.NODE_ENV !== "production") {
      var s = _(e, a);
      o(s && s.sers.length > 0);
    }
    r(a);
  });
}
function J(e) {
  var r = X(R(e)), n = r.keyed || (r.keyed = v());
  T(e, function(i, a, s) {
    var t = n.get(a) || n.set(a, v()), u = t.get(s) || t.set(s, {});
    i.metrics.liPosMinGap && x.liPosMinGap(e, i, u);
  });
}
function se(e, r) {
  x[e] = r;
}
var x = {};
function te(e, r, n) {
  if (e) {
    var i = r.ecModel, a = f(d(i)), s = e.model.uid;
    if (process.env.NODE_ENV !== "production") {
      l(e);
      var t = a.axSerPairCheck || (a.axSerPairCheck = v()), u = "" + s + I + r.uid;
      o(!t.get(u)), t.set(u, 1);
    }
    var c = a.axSer || (a.axSer = v()), E = c.get(s) || c.set(s, []);
    if (process.env.NODE_ENV !== "production") {
      var k = E[E.length - 1];
      k && o(k.seriesIndex < r.seriesIndex);
    }
    E.push(r);
    var m = r.subType, P = r.getBaseAxis() === e, A = N.get(O(m, P, n)) || N.get(O(m, P, null));
    if (A) {
      var D = a.keyed || (a.keyed = v()), S = a.keys || (a.keys = v()), h = A.key, V = D.get(h) || D.set(h, v()), p = V.get(s);
      p || (p = V.set(s, {
        axis: e,
        sers: [],
        serByIdx: []
      }), p.metrics = A.getMetrics(e), (S.get(s) || S.set(s, [])).push(h)), p.sers.push(r), p.serByIdx[r.seriesIndex] = r;
    }
  }
}
function O(e, r, n) {
  return e + I + K(r, !0) + I + (n || "");
}
function ce(e, r) {
  var n = O(r.seriesType, r.baseAxis, r.coordSysType);
  process.env.NODE_ENV !== "production" && (o(r.seriesType && r.key && !g.get(r.key) && !N.get(n)), g.set(r.key, 1)), N.set(n, r), W(e, function() {
    e.registerProcessor(e.PRIORITY.PROCESSOR.AXIS_STATISTICS, {
      // NOTE: Theoretically, `appendData` requires `dirtyOnOverallProgress: true` here to re-calculate them.
      // But this OVERALL_STAGE_TASK is applied to all series (no `getTargetSeries` specified),
      // `dirtyOnOverallProgress: true` can cause irrelevant series (e.g., series on geo)
      // to be re-rendered when `appendData` is called, which cause `appendData` meaningless,
      // thereby not setting `dirtyOnOverallProgress: true`.
      overallReset: J
    });
  });
}
var g;
process.env.NODE_ENV !== "production" && (g = v());
var N = v(), j = 0.8;
function oe(e, r) {
  r = r || {};
  var n = {
    w: NaN,
    w2: NaN
  }, i = e.scale, a = r.fromStat, s = r.min, t = L(i);
  y(t) || (t = NaN);
  var u = e.getExtent(), c = b(u[1] - u[0]);
  return U(i) ? z(n, e, t, c) : a ? Q(n, e, t, c, a) : s == null && process.env.NODE_ENV !== "production" && o(!1), s != null && (n.w = y(n.w) ? G(s, n.w) : s), n;
}
function z(e, r, n, i) {
  var a = r.onBand, s = n + (a ? 1 : 0);
  s === 0 && (s = 1), e.w = i / s, !a && n && i && (e.w2 = e.w * n / i);
}
function Q(e, r, n, i, a) {
  process.env.NODE_ENV !== "production" && o(a);
  var s = !1, t = -1 / 0;
  C(a.key ? [Y(r, a.key)] : q(r, a.sers || []), function(u) {
    var c = u.liPosMinGap;
    c != null && (c > 0 ? (c > t && (t = c), s = !1) : c === H && (s = !0));
  }), y(n) && n > 0 && y(t) ? (e.w = i / n * t, e.w2 = t) : s && (e.w = i * j, e.w2 = e.w * n / i);
}
export {
  I as A,
  ee as L,
  H as a,
  ce as b,
  oe as c,
  ae as d,
  B as e,
  ne as f,
  te as g,
  re as h,
  ie as i,
  se as r
};
