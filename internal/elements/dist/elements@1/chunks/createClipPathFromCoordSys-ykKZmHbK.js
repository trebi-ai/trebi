import { ah as p, W as C, ai as y, aj as A, ak as v, a0 as D, a1 as P, g as d, n as b } from "./extension-D_WX6s5S.js";
function k(e, a) {
  var r = e.mapDimensionsAll("defaultedLabel"), l = r.length;
  if (l === 1) {
    var t = p(e, a, r[0]);
    return t != null ? t + "" : null;
  } else if (l) {
    for (var n = [], i = 0; i < r.length; i++)
      n.push(p(e, a, r[i]));
    return n.join(" ");
  }
}
function N(e, a) {
  var r = e.mapDimensionsAll("defaultedLabel");
  if (!C(a))
    return a + "";
  for (var l = [], t = 0; t < r.length; t++) {
    var n = e.getDimensionIndex(r[t]);
    n >= 0 && l.push(a[n]);
  }
  return l.join(" ");
}
var E = typeof Float32Array !== A ? Float32Array : void 0, T = typeof Float64Array !== A ? Float64Array : void 0;
function _(e) {
  return L({
    ctor: E
  }, e).arr;
}
function L(e, a) {
  var r = e.arr, l = e.ctor;
  if (a > y && (a = y), !r || e.typed && r.length < a) {
    var t = void 0;
    if (l)
      try {
        t = new l(a), e.typed = !0, r && t.set(r);
      } catch {
      }
    if (!t && (t = [], e.typed = !1, r))
      for (var n = 0, i = r.length; n < i; n++)
        t[n] = r[n];
    e.arr = t;
  }
  return e;
}
function R(e, a, r, l, t) {
  var n = e.getArea(), i = n.x, f = n.y, s = n.width, h = n.height, u = r.get(["lineStyle", "width"]) || 0;
  i -= u / 2, f -= u / 2, s += u, h += u, s = Math.ceil(s), i !== Math.floor(i) && (i = Math.floor(i), s++);
  var o = new P({
    shape: {
      x: i,
      y: f,
      width: s,
      height: h
    }
  });
  if (a) {
    var g = e.getBaseAxis(), F = g.isHorizontal(), c = g.inverse;
    F ? (c && (o.shape.x += s), o.shape.width = 0) : (c || (o.shape.y += h), o.shape.height = 0);
    var m = b(t) ? function(w) {
      t(w, o);
    } : null;
    d(o, {
      shape: {
        width: s,
        height: h,
        x: i,
        y: f
      }
    }, r, null, l, m);
  }
  return o;
}
function S(e, a, r) {
  var l = e.getArea(), t = v(l.r0, 1), n = v(l.r, 1), i = new D({
    shape: {
      cx: v(e.cx, 1),
      cy: v(e.cy, 1),
      r0: t,
      r: n,
      startAngle: l.startAngle,
      endAngle: l.endAngle,
      clockwise: l.clockwise
    }
  });
  if (a) {
    var f = e.getBaseAxis().dim === "angle";
    f ? i.shape.endAngle = l.startAngle : i.shape.r = t, d(i, {
      shape: {
        endAngle: l.endAngle,
        r: n
      }
    }, r);
  }
  return i;
}
function B(e, a, r, l, t) {
  if (e) {
    if (e.type === "polar")
      return S(e, a, r);
    if (e.type === "cartesian2d")
      return R(e, a, r, l, t);
  } else return null;
  return null;
}
function G(e) {
  var a = e.coordinateSystem;
  if (e.get("clip", !0) && a && (!a.shouldClip || a.shouldClip()))
    return a.getArea && a.getArea(0.1);
}
export {
  T as F,
  k as a,
  R as b,
  _ as c,
  S as d,
  B as e,
  G as f,
  N as g,
  L as t
};
