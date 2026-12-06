import { ak as c, X as D, J as E, al as d, am as C, an as y, ao as v, a2 as P, a3 as N, g as A, n as b } from "./extension-BzMhdOlg.js";
function x(e, r) {
  var a = e.mapDimensionsAll("defaultedLabel"), n = a.length;
  if (n === 1) {
    var t = c(e, r, a[0]);
    return t != null ? t + "" : null;
  } else if (n) {
    for (var l = [], i = 0; i < a.length; i++)
      l.push(c(e, r, a[i]));
    return l.join(" ");
  }
}
function O(e, r) {
  var a = e.mapDimensionsAll("defaultedLabel");
  if (!D(r))
    return r + "";
  for (var n = [], t = 0; t < a.length; t++) {
    var l = e.getDimensionIndex(a[t]);
    l >= 0 && n.push(r[l]);
  }
  return n.join(" ");
}
var _ = typeof Float32Array !== y ? Float32Array : void 0, T = typeof Float64Array !== y ? Float64Array : void 0;
function j(e) {
  return L({
    ctor: _
  }, e).arr;
}
function L(e, r) {
  process.env.NODE_ENV !== "production" && E(r != null && isFinite(r) && r >= 0 && e.hasOwnProperty("ctor"));
  var a = e.arr, n = e.ctor;
  if (r > d && (r = d), !a || e.typed && a.length < r) {
    var t = void 0;
    if (n)
      try {
        t = new n(r), e.typed = !0, a && t.set(a);
      } catch (s) {
        process.env.NODE_ENV !== "production" && C(s);
      }
    if (!t && (t = [], e.typed = !1, a))
      for (var l = 0, i = a.length; l < i; l++)
        t[l] = a[l];
    e.arr = t;
  }
  return e;
}
function R(e, r, a, n, t) {
  var l = e.getArea(), i = l.x, s = l.y, o = l.width, h = l.height, u = a.get(["lineStyle", "width"]) || 0;
  i -= u / 2, s -= u / 2, o += u, h += u, o = Math.ceil(o), i !== Math.floor(i) && (i = Math.floor(i), o++);
  var f = new N({
    shape: {
      x: i,
      y: s,
      width: o,
      height: h
    }
  });
  if (r) {
    var g = e.getBaseAxis(), w = g.isHorizontal(), p = g.inverse;
    w ? (p && (f.shape.x += o), f.shape.width = 0) : (p || (f.shape.y += h), f.shape.height = 0);
    var F = b(t) ? function(m) {
      t(m, f);
    } : null;
    A(f, {
      shape: {
        width: o,
        height: h,
        x: i,
        y: s
      }
    }, a, null, n, F);
  }
  return f;
}
function S(e, r, a) {
  var n = e.getArea(), t = v(n.r0, 1), l = v(n.r, 1), i = new P({
    shape: {
      cx: v(e.cx, 1),
      cy: v(e.cy, 1),
      r0: t,
      r: l,
      startAngle: n.startAngle,
      endAngle: n.endAngle,
      clockwise: n.clockwise
    }
  });
  if (r) {
    var s = e.getBaseAxis().dim === "angle";
    s ? i.shape.endAngle = n.startAngle : i.shape.r = t, A(i, {
      shape: {
        endAngle: n.endAngle,
        r: l
      }
    }, a);
  }
  return i;
}
function B(e, r, a, n, t) {
  if (e) {
    if (e.type === "polar")
      return S(e, r, a);
    if (e.type === "cartesian2d")
      return R(e, r, a, n, t);
  } else return null;
  return null;
}
function G(e) {
  var r = e.coordinateSystem;
  if (e.get("clip", !0) && r && (!r.shouldClip || r.shouldClip()))
    return r.getArea && r.getArea(0.1);
}
export {
  T as F,
  x as a,
  R as b,
  j as c,
  S as d,
  B as e,
  G as f,
  O as g,
  L as t
};
