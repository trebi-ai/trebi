import { bg as W, bh as Z, D as _, bi as G, bj as J, bk as P, bl as Q, bm as k, a6 as A, w as b, a2 as X, h as q, ag as E, bn as Y, bo as $, bp as R, bq as I, br as aa, bs as na } from "./extension-D_WX6s5S.js";
function oa(i, r) {
  W(i) || (i = Z(i)), r = r || {};
  var h = r.coordDimensions || [], f = r.dimensionsDefine || i.dimensionsDefine || [], m = _(), v = [], l = ea(i, h, f, r.dimensionsCount), O = r.canOmitUnusedDimensions && G(l), L = f === i.dimensionsDefine, T = L ? J(i) : P(f), U = r.encodeDefine;
  !U && r.encodeDefaulter && (U = r.encodeDefaulter(i, l));
  for (var M = _(U), N = new Q(l), c = 0; c < N.length; c++)
    N[c] = -1;
  function g(n) {
    var e = N[n];
    if (e < 0) {
      var o = f[n], t = E(o) ? o : {
        name: o
      }, a = new na(), u = t.name;
      u != null && T.get(u) != null && (a.name = a.displayName = u), t.type != null && (a.type = t.type), t.displayName != null && (a.displayName = t.displayName);
      var s = v.length;
      return N[n] = s, a.storeDimIndex = n, v.push(a), a;
    }
    return v[e];
  }
  if (!O)
    for (var c = 0; c < l; c++)
      g(c);
  M.each(function(n, e) {
    var o = k(n).slice();
    if (o.length === 1 && !A(o[0]) && o[0] < 0) {
      M.set(e, !1);
      return;
    }
    var t = M.set(e, []);
    b(o, function(a, u) {
      var s = A(a) ? T.get(a) : a;
      s != null && s < l && (t[u] = s, j(g(s), e, u));
    });
  });
  var p = 0;
  b(h, function(n) {
    var e, o, t, a;
    if (A(n))
      e = n, a = {};
    else {
      a = n, e = a.name;
      var u = a.ordinalMeta;
      a.ordinalMeta = null, a = X({}, a), a.ordinalMeta = u, o = a.dimsDef, t = a.otherDims, a.name = a.coordDim = a.coordDimIndex = a.dimsDef = a.otherDims = null;
    }
    var s = M.get(e);
    if (s !== !1) {
      if (s = k(s), !s.length)
        for (var F = 0; F < (o && o.length || 1); F++) {
          for (; p < l && g(p).coordDim != null; )
            p++;
          p < l && s.push(p++);
        }
      b(s, function(V, K) {
        var D = g(V);
        if (L && a.type != null && (D.type = a.type), j(q(D, a), e, K), D.name == null && o) {
          var y = o[K];
          !E(y) && (y = {
            name: y
          }), D.name = D.displayName = y.name, D.defaultTooltip = y.defaultTooltip;
        }
        t && q(D.otherDims, t);
      });
    }
  });
  function j(n, e, o) {
    Y.get(e) != null ? n.otherDims[e] = o : (n.coordDim = e, n.coordDimIndex = o, m.set(e, !0));
  }
  var x = r.generateCoord, C = r.generateCoordCount, z = C != null;
  C = x ? C || 1 : 0;
  var B = x || "value";
  function w(n) {
    n.name == null && (n.name = n.coordDim);
  }
  if (O)
    b(v, function(n) {
      w(n);
    }), v.sort(function(n, e) {
      return n.storeDimIndex - e.storeDimIndex;
    });
  else
    for (var S = 0; S < l; S++) {
      var d = g(S), H = d.coordDim;
      H == null && (d.coordDim = ia(B, m, z), d.coordDimIndex = 0, (!x || C <= 0) && (d.isExtraCoord = !0), C--), w(d), d.type == null && ($(i, S) === R.Must || d.isExtraCoord && (d.otherDims.itemName != null || d.otherDims.seriesName != null)) && (d.type = "ordinal");
    }
  return I(v, function(n) {
    return n.name;
  }, function(n, e) {
    e > 0 && (n.name = n.name + (e - 1));
  }), new aa({
    source: i,
    dimensions: v,
    fullDimensionCount: l,
    dimensionOmitted: O
  });
}
function ea(i, r, h, f) {
  var m = Math.max(i.dimensionsDetectedCount || 1, r.length, h.length, f || 0);
  return b(r, function(v) {
    var l;
    E(v) && (l = v.dimsDef) && (m = Math.max(m, l.length));
  }), m;
}
function ia(i, r, h) {
  if (h || r.hasKey(i)) {
    for (var f = 0; r.hasKey(i + f); )
      f++;
    i += f;
  }
  return r.set(i, !0), i;
}
export {
  oa as p
};
