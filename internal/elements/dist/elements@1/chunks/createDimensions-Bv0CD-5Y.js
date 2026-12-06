import { bk as W, bl as Z, D as _, bm as G, bn as J, bo as P, bp as Q, bq as k, a8 as A, w as b, a4 as X, h as q, aj as E, br as Y, bs as $, bt as R, bu as I, bv as aa, bw as na } from "./extension-BzMhdOlg.js";
function oa(i, r) {
  W(i) || (i = Z(i)), r = r || {};
  var h = r.coordDimensions || [], f = r.dimensionsDefine || i.dimensionsDefine || [], m = _(), v = [], t = ea(i, h, f, r.dimensionsCount), O = r.canOmitUnusedDimensions && G(t), w = f === i.dimensionsDefine, L = w ? J(i) : P(f), U = r.encodeDefine;
  !U && r.encodeDefaulter && (U = r.encodeDefaulter(i, t));
  for (var M = _(U), N = new Q(t), c = 0; c < N.length; c++)
    N[c] = -1;
  function p(n) {
    var e = N[n];
    if (e < 0) {
      var o = f[n], l = E(o) ? o : {
        name: o
      }, a = new na(), u = l.name;
      u != null && L.get(u) != null && (a.name = a.displayName = u), l.type != null && (a.type = l.type), l.displayName != null && (a.displayName = l.displayName);
      var s = v.length;
      return N[n] = s, a.storeDimIndex = n, v.push(a), a;
    }
    return v[e];
  }
  if (!O)
    for (var c = 0; c < t; c++)
      p(c);
  M.each(function(n, e) {
    var o = k(n).slice();
    if (o.length === 1 && !A(o[0]) && o[0] < 0) {
      M.set(e, !1);
      return;
    }
    var l = M.set(e, []);
    b(o, function(a, u) {
      var s = A(a) ? L.get(a) : a;
      s != null && s < t && (l[u] = s, T(p(s), e, u));
    });
  });
  var g = 0;
  b(h, function(n) {
    var e, o, l, a;
    if (A(n))
      e = n, a = {};
    else {
      a = n, e = a.name;
      var u = a.ordinalMeta;
      a.ordinalMeta = null, a = X({}, a), a.ordinalMeta = u, o = a.dimsDef, l = a.otherDims, a.name = a.coordDim = a.coordDimIndex = a.dimsDef = a.otherDims = null;
    }
    var s = M.get(e);
    if (s !== !1) {
      if (s = k(s), !s.length)
        for (var F = 0; F < (o && o.length || 1); F++) {
          for (; g < t && p(g).coordDim != null; )
            g++;
          g < t && s.push(g++);
        }
      b(s, function(V, K) {
        var D = p(V);
        if (w && a.type != null && (D.type = a.type), T(q(D, a), e, K), D.name == null && o) {
          var y = o[K];
          !E(y) && (y = {
            name: y
          }), D.name = D.displayName = y.name, D.defaultTooltip = y.defaultTooltip;
        }
        l && q(D.otherDims, l);
      });
    }
  });
  function T(n, e, o) {
    Y.get(e) != null ? n.otherDims[e] = o : (n.coordDim = e, n.coordDimIndex = o, m.set(e, !0));
  }
  var x = r.generateCoord, C = r.generateCoordCount, z = C != null;
  C = x ? C || 1 : 0;
  var B = x || "value";
  function j(n) {
    n.name == null && (n.name = n.coordDim);
  }
  if (O)
    b(v, function(n) {
      j(n);
    }), v.sort(function(n, e) {
      return n.storeDimIndex - e.storeDimIndex;
    });
  else
    for (var S = 0; S < t; S++) {
      var d = p(S), H = d.coordDim;
      H == null && (d.coordDim = ia(B, m, z), d.coordDimIndex = 0, (!x || C <= 0) && (d.isExtraCoord = !0), C--), j(d), d.type == null && ($(i, S) === R.Must || d.isExtraCoord && (d.otherDims.itemName != null || d.otherDims.seriesName != null)) && (d.type = "ordinal");
    }
  return I(v, function(n) {
    return n.name;
  }, function(n, e) {
    e > 0 && (n.name = n.name + (e - 1));
  }), new aa({
    source: i,
    dimensions: v,
    fullDimensionCount: t,
    dimensionOmitted: O
  });
}
function ea(i, r, h, f) {
  var m = Math.max(i.dimensionsDetectedCount || 1, r.length, h.length, f || 0);
  return b(r, function(v) {
    var t;
    E(v) && (t = v.dimsDef) && (m = Math.max(m, t.length));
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
