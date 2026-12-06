import { p as j } from "./createDimensions-Bv0CD-5Y.js";
import { X as G, a4 as W, b1 as O, b9 as y, bh as M, ab as C, bd as E, h as P, x as I, bi as V, bj as D } from "./extension-BzMhdOlg.js";
function X(e) {
  return {
    seriesType: e,
    reset: function(a, t) {
      var r = t.findComponents({
        mainType: "legend"
      });
      if (!(!r || !r.length)) {
        var n = a.getData();
        n.filterSelf(function(o) {
          for (var v = n.getName(o), i = 0; i < r.length; i++)
            if (!r[i].isSelected(v))
              return !1;
          return !0;
        });
      }
    }
  };
}
function Y(e, a, t) {
  a = G(a) && {
    coordDimensions: a
  } || W({
    encodeDefine: e.getEncode()
  }, a);
  var r = e.getSource(), n = j(r, a).dimensions, o = new O(n, e);
  return o.initData(r, t), o;
}
var k = (
  /** @class */
  (function() {
    function e(a, t) {
      this._getDataWithEncodedVisual = a, this._getRawData = t;
    }
    return e.prototype.getAllNames = function() {
      var a = this._getRawData();
      return a.mapArray(a.getName);
    }, e.prototype.containName = function(a) {
      var t = this._getRawData();
      return t.indexOfName(a) >= 0;
    }, e.prototype.indexOfName = function(a) {
      var t = this._getDataWithEncodedVisual();
      return t.indexOfName(a);
    }, e.prototype.getItemVisual = function(a, t) {
      var r = this._getDataWithEncodedVisual();
      return r.getItemVisual(a, t);
    }, e;
  })()
);
function _(e, a, t, r, n, o, v, i) {
  var d = n - e, c = o - a, f = t - e, h = r - a, b = Math.sqrt(f * f + h * h);
  f /= b, h /= b;
  var A = d * f + c * h, m = A / b;
  m *= b;
  var S = v[0] = e + m * f, w = v[1] = a + m * h;
  return Math.sqrt((S - n) * (S - n) + (w - o) * (w - o));
}
var x = new y(), s = new y(), u = new y(), p = new y(), g = new y(), L = [], l = new y();
function B(e, a) {
  if (a <= 180 && a > 0) {
    a = a / 180 * Math.PI, x.fromArray(e[0]), s.fromArray(e[1]), u.fromArray(e[2]), y.sub(p, x, s), y.sub(g, u, s);
    var t = p.len(), r = g.len();
    if (!(t < 1e-3 || r < 1e-3)) {
      p.scale(1 / t), g.scale(1 / r);
      var n = p.dot(g), o = Math.cos(a);
      if (o < n) {
        var v = _(s.x, s.y, u.x, u.y, x.x, x.y, L);
        l.fromArray(L), l.scaleAndAdd(g, v / Math.tan(Math.PI - a));
        var i = u.x !== s.x ? (l.x - s.x) / (u.x - s.x) : (l.y - s.y) / (u.y - s.y);
        if (isNaN(i))
          return;
        i < 0 ? y.copy(l, s) : i > 1 && y.copy(l, u), l.toArray(e[1]);
      }
    }
  }
}
function F(e, a, t) {
  if (t <= 180 && t > 0) {
    t = t / 180 * Math.PI, x.fromArray(e[0]), s.fromArray(e[1]), u.fromArray(e[2]), y.sub(p, s, x), y.sub(g, u, s);
    var r = p.len(), n = g.len();
    if (!(r < 1e-3 || n < 1e-3)) {
      p.scale(1 / r), g.scale(1 / n);
      var o = p.dot(a), v = Math.cos(t);
      if (o < v) {
        var i = _(s.x, s.y, u.x, u.y, x.x, x.y, L);
        l.fromArray(L);
        var d = Math.PI / 2, c = Math.acos(g.dot(a)), f = d + c - t;
        if (f >= d)
          y.copy(l, u);
        else {
          l.scaleAndAdd(g, i / Math.tan(Math.PI / 2 - f));
          var h = u.x !== s.x ? (l.x - s.x) / (u.x - s.x) : (l.y - s.y) / (u.y - s.y);
          if (isNaN(h))
            return;
          h < 0 ? y.copy(l, s) : h > 1 && y.copy(l, u);
        }
        l.toArray(e[1]);
      }
    }
  }
}
function T(e, a, t, r) {
  var n = t === "normal", o = n ? e : e.ensureState(t);
  o.ignore = a;
  var v = r.get("smooth");
  v = v === !0 ? 0.3 : Math.max(+v, 0) || 0, o.shape = o.shape || {}, o.shape.smooth = v;
  var i = r.getModel("lineStyle").getLineStyle();
  n ? e.useStyle(i) : o.style = i;
}
function R(e, a) {
  var t = a.smooth, r = a.points;
  if (r)
    if (e.moveTo(r[0][0], r[0][1]), t > 0 && r.length >= 3) {
      var n = V(r[0], r[1]), o = V(r[1], r[2]);
      if (!n || !o) {
        e.lineTo(r[1][0], r[1][1]), e.lineTo(r[2][0], r[2][1]);
        return;
      }
      var v = Math.min(n, o) * t, i = D([], r[1], r[0], v / n), d = D([], r[1], r[2], v / o), c = D([], i, d, 0.5);
      e.bezierCurveTo(i[0], i[1], i[0], i[1], c[0], c[1]), e.bezierCurveTo(d[0], d[1], d[0], d[1], r[2][0], r[2][1]);
    } else
      for (var f = 1; f < r.length; f++)
        e.lineTo(r[f][0], r[f][1]);
}
function J(e, a, t) {
  var r = e.getTextGuideLine(), n = e.getTextContent();
  if (!n) {
    r && e.removeTextGuideLine();
    return;
  }
  for (var o = a.normal, v = o.get("show"), i = n.ignore, d = 0; d < M.length; d++) {
    var c = M[d], f = a[c], h = c === "normal";
    if (f) {
      var b = f.get("show"), A = h ? i : C(n.states[c] && n.states[c].ignore, i);
      if (A || !C(b, v)) {
        var m = h ? r : r && r.states[c];
        m && (m.ignore = !0), r && T(r, !0, c, f);
        continue;
      }
      r || (r = new E(), e.setTextGuideLine(r), !h && (i || !v) && T(r, !0, "normal", a.normal), e.stateProxy && (r.stateProxy = e.stateProxy)), T(r, !1, c, f);
    }
  }
  if (r) {
    P(r.style, t), r.style.fill = null;
    var S = o.get("showAbove"), w = e.textGuideLineConfig = e.textGuideLineConfig || {};
    w.showAbove = S || !1, r.buildPath = R;
  }
}
function K(e, a) {
  a = a || "labelLine";
  for (var t = {
    normal: e.getModel(a)
  }, r = 0; r < I.length; r++) {
    var n = I[r];
    t[n] = e.getModel([n, a]);
  }
  return t;
}
export {
  k as L,
  F as a,
  Y as c,
  X as d,
  K as g,
  B as l,
  J as s
};
