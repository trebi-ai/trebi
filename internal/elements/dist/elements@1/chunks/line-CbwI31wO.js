import { _ as Q, G as _t, c as et, t as Dt, S as Gt, m as Et, i as Pt, P as Ft, a as at, b as kt, d as rt, e as Rt, f as nt, g as Ht, h as it, s as ot, j as K, k as st, q as lt, C as X, l as vt, n as Y, Z as zt, o as Bt, p as Wt, r as Ut, u as Mt, v as ut, w as Lt, L as qt, x as ht, y as ft, z as Zt, A as ct, B as Jt } from "./extension-BzMhdOlg.js";
import { c as jt } from "./createSeriesData-CkZaOLeW.js";
import { S as $t, a as wt, p as Qt } from "./points-D2yrYdxc.js";
import { i as gt } from "./helper-DIIpxYC1.js";
import { c as $, g as Kt, a as Xt, b as Yt, d as xt } from "./createClipPathFromCoordSys-C6-pA0ry.js";
import { i as te } from "./CoordinateSystem-DPDKRjj9.js";
import { g as ee } from "./axisHelper-CwzMsHb7.js";
import { d as ae } from "./dataSample-DOTvn0kn.js";
var re = (
  /** @class */
  (function(o) {
    Q(e, o);
    function e() {
      var t = o !== null && o.apply(this, arguments) || this;
      return t.type = e.type, t.hasSymbolVisual = !0, t;
    }
    return e.prototype.getInitialData = function(t) {
      if (process.env.NODE_ENV !== "production") {
        var a = t.coordinateSystem;
        if (a !== "polar" && a !== "cartesian2d")
          throw new Error("Line not support coordinateSystem besides cartesian and polar");
      }
      return jt(null, this, {
        useEncodeDefaulter: !0
      });
    }, e.prototype.getLegendIcon = function(t) {
      var a = new _t(), s = et("line", 0, t.itemHeight / 2, t.itemWidth, 0, t.lineStyle.stroke, !1);
      a.add(s), s.setStyle(t.lineStyle);
      var r = this.getData().getVisual("symbol"), n = this.getData().getVisual("symbolRotate"), l = r === "none" ? "circle" : r, v = t.itemHeight * 0.8, i = et(l, (t.itemWidth - v) / 2, (t.itemHeight - v) / 2, v, v, t.itemStyle.fill);
      a.add(i), i.setStyle(t.itemStyle);
      var u = t.iconRotate === "inherit" ? n : t.iconRotate || 0;
      return i.rotation = u * Math.PI / 180, i.setOrigin([t.itemWidth / 2, t.itemHeight / 2]), l.indexOf("empty") > -1 && (i.style.stroke = i.style.fill, i.style.fill = Dt.color.neutral00, i.style.lineWidth = 2), a;
    }, e.type = "series.line", e.dependencies = ["grid", "polar"], e.defaultOption = {
      // zlevel: 0,
      z: 3,
      coordinateSystem: "cartesian2d",
      legendHoverLink: !0,
      clip: !0,
      label: {
        position: "top"
      },
      // itemStyle: {
      // },
      endLabel: {
        show: !1,
        valueAnimation: !0,
        distance: 8
      },
      lineStyle: {
        width: 2,
        type: "solid"
      },
      emphasis: {
        scale: !0
      },
      // areaStyle: {
      // origin of areaStyle. Valid values:
      // `'auto'/null/undefined`: from axisLine to data
      // `'start'`: from min to data
      // `'end'`: from data to max
      // origin: 'auto'
      // },
      // false, 'start', 'end', 'middle'
      step: !1,
      // Disabled if step is true
      smooth: !1,
      smoothMonotone: null,
      symbol: "emptyCircle",
      symbolSize: 6,
      symbolRotate: null,
      showSymbol: !0,
      // `false`: follow the label interval strategy.
      // `true`: show all symbols.
      // `'auto'`: If possible, show all symbols, otherwise
      //           follow the label interval strategy.
      showAllSymbol: "auto",
      // Whether to connect break point. (non-finite values)
      connectNulls: !1,
      // Sampling for large data. Can be: 'average', 'max', 'min', 'sum', 'lttb'.
      sampling: "none",
      animationEasing: "linear",
      // Disable progressive
      progressive: 0,
      hoverLayerThreshold: 1 / 0,
      universalTransition: {
        divideShape: "clone"
      },
      /**
       * @deprecated
       */
      triggerLineEvent: !1,
      triggerEvent: !1
    }, e;
  })(Gt)
);
function At(o, e, t) {
  var a = o.getBaseAxis(), s = o.getOtherAxis(a), r = ne(s, t), n = a.dim, l = s.dim, v = e.mapDimension(l), i = e.mapDimension(n), u = l === "x" || l === "radius" ? 1 : 0, h = Et(o.dimensions, function(p) {
    return e.mapDimension(p);
  }), g = !1, f = e.getCalculationInfo("stackResultDimension");
  return gt(
    e,
    h[0]
    /* , dims[1] */
  ) && (g = !0, h[0] = f), gt(
    e,
    h[1]
    /* , dims[0] */
  ) && (g = !0, h[1] = f), {
    dataDimsForPoint: h,
    valueStart: r,
    valueAxisDim: l,
    baseAxisDim: n,
    stacked: !!g,
    valueDim: v,
    baseDim: i,
    baseDataOffset: u,
    stackedOverDimension: e.getCalculationInfo("stackedOverDimension")
  };
}
function ne(o, e) {
  var t = 0, a = o.scale.getExtent();
  return e === "start" ? t = a[0] : e === "end" ? t = a[1] : Pt(e) && !isNaN(e) ? t = e : a[0] > 0 ? t = a[0] : a[1] < 0 && (t = a[1]), t;
}
function Tt(o, e, t, a) {
  var s = NaN;
  o.stacked && (s = t.get(t.getCalculationInfo("stackedOverDimension"), a)), isNaN(s) && (s = o.valueStart);
  var r = o.baseDataOffset, n = [];
  return n[r] = t.get(o.baseDim, a), n[1 - r] = s, e.dataToPoint(n);
}
function N(o, e) {
  return !isFinite(o) || !isFinite(e);
}
function ie(o, e) {
  var t = [];
  return e.diff(o).add(function(a) {
    t.push({
      cmd: "+",
      idx: a
    });
  }).update(function(a, s) {
    t.push({
      cmd: "=",
      idx: s,
      idx1: a
    });
  }).remove(function(a) {
    t.push({
      cmd: "-",
      idx: a
    });
  }).execute(), t;
}
function oe(o, e, t, a, s, r, n, l) {
  for (var v = ie(o, e), i = [], u = [], h = [], g = [], f = [], p = [], c = [], D = At(s, e, n), y = o.getLayout("points") || [], m = e.getLayout("points") || [], d = 0; d < v.length; d++) {
    var E = v[d], _ = !0, S = void 0, b = void 0;
    switch (E.cmd) {
      case "=":
        S = E.idx * 2, b = E.idx1 * 2;
        var A = y[S], w = y[S + 1], k = m[b], L = m[b + 1];
        (isNaN(A) || isNaN(w)) && (A = k, w = L), i.push(A, w), u.push(k, L), h.push(t[S], t[S + 1]), g.push(a[b], a[b + 1]), c.push(e.getRawIndex(E.idx1));
        break;
      case "+":
        var P = E.idx, T = D.dataDimsForPoint, H = s.dataToPoint([e.get(T[0], P), e.get(T[1], P)]);
        b = P * 2, i.push(H[0], H[1]), u.push(m[b], m[b + 1]);
        var V = Tt(D, s, e, P);
        h.push(V[0], V[1]), g.push(a[b], a[b + 1]), c.push(e.getRawIndex(P));
        break;
      case "-":
        _ = !1;
    }
    _ && (f.push(E), p.push(p.length));
  }
  p.sort(function(Z, j) {
    return c[Z] - c[j];
  });
  for (var I = i.length, z = $(I), O = $(I), C = $(I), B = $(I), W = [], d = 0; d < p.length; d++) {
    var J = p[d], G = d * 2, F = J * 2;
    z[G] = i[F], z[G + 1] = i[F + 1], O[G] = u[F], O[G + 1] = u[F + 1], C[G] = h[F], C[G + 1] = h[F + 1], B[G] = g[F], B[G + 1] = g[F + 1], W[d] = f[J];
  }
  return {
    current: z,
    next: O,
    stackedOnCurrent: C,
    stackedOnNext: B,
    status: W
  };
}
var U = Math.min, M = Math.max;
function tt(o, e, t, a, s, r, n, l, v) {
  for (var i, u, h, g, f, p, c = t, D = 0; D < a; D++) {
    var y = e[c * 2], m = e[c * 2 + 1];
    if (c >= s || c < 0)
      break;
    if (N(y, m)) {
      if (v) {
        c += r;
        continue;
      }
      break;
    }
    if (c === t)
      o[r > 0 ? "moveTo" : "lineTo"](y, m), h = y, g = m;
    else {
      var d = y - i, E = m - u;
      if (d * d + E * E < 0.5) {
        c += r;
        continue;
      }
      if (n > 0) {
        for (var _ = c + r, S = e[_ * 2], b = e[_ * 2 + 1]; S === y && b === m && D < a; )
          D++, _ += r, c += r, S = e[_ * 2], b = e[_ * 2 + 1], y = e[c * 2], m = e[c * 2 + 1], d = y - i, E = m - u;
        var A = D + 1;
        if (v)
          for (; N(S, b) && A < a; )
            A++, _ += r, S = e[_ * 2], b = e[_ * 2 + 1];
        var w = 0.5, k = 0, L = 0, P = void 0, T = void 0;
        if (A >= a || N(S, b))
          f = y, p = m;
        else {
          k = S - i, L = b - u;
          var H = y - i, V = S - y, I = m - u, z = b - m, O = void 0, C = void 0;
          if (l === "x") {
            O = Math.abs(H), C = Math.abs(V);
            var B = k > 0 ? 1 : -1;
            f = y - B * O * n, p = m, P = y + B * C * n, T = m;
          } else if (l === "y") {
            O = Math.abs(I), C = Math.abs(z);
            var W = L > 0 ? 1 : -1;
            f = y, p = m - W * O * n, P = y, T = m + W * C * n;
          } else
            O = Math.sqrt(H * H + I * I), C = Math.sqrt(V * V + z * z), w = C / (C + O), f = y - k * n * (1 - w), p = m - L * n * (1 - w), P = y + k * n * w, T = m + L * n * w, P = U(P, M(S, y)), T = U(T, M(b, m)), P = M(P, U(S, y)), T = M(T, U(b, m)), k = P - y, L = T - m, f = y - k * O / C, p = m - L * O / C, f = U(f, M(i, y)), p = U(p, M(u, m)), f = M(f, U(i, y)), p = M(p, U(u, m)), k = y - f, L = m - p, P = y + k * C / O, T = m + L * C / O;
        }
        o.bezierCurveTo(h, g, f, p, y, m), h = P, g = T;
      } else
        o.lineTo(y, m);
    }
    i = y, u = m, c += r;
  }
  return D;
}
var Ot = (
  /** @class */
  /* @__PURE__ */ (function() {
    function o() {
      this.smooth = 0, this.smoothConstraint = !0;
    }
    return o;
  })()
), se = (
  /** @class */
  (function(o) {
    Q(e, o);
    function e(t) {
      var a = o.call(this, t) || this;
      return a.type = "ec-polyline", a;
    }
    return e.prototype.getDefaultStyle = function() {
      return {
        stroke: Dt.color.neutral99,
        fill: null
      };
    }, e.prototype.getDefaultShape = function() {
      return new Ot();
    }, e.prototype.buildPath = function(t, a) {
      var s = a.points, r = 0, n = s.length / 2;
      if (a.connectNulls) {
        for (; n > 0 && N(s[n * 2 - 2], s[n * 2 - 1]); n--)
          ;
        for (; r < n && N(s[r * 2], s[r * 2 + 1]); r++)
          ;
      }
      for (; r < n; )
        r += tt(t, s, r, n, n, 1, a.smooth, a.smoothMonotone, a.connectNulls) + 1;
    }, e.prototype.getPointOn = function(t, a) {
      this.path || (this.createPathProxy(), this.buildPath(this.path, this.shape));
      for (var s = this.path, r = s.data, n = Ft.CMD, l, v, i = a === "x", u = [], h = 0; h < r.length; ) {
        var g = r[h++], f = void 0, p = void 0, c = void 0, D = void 0, y = void 0, m = void 0, d = void 0;
        switch (g) {
          case n.M:
            l = r[h++], v = r[h++];
            break;
          case n.L:
            if (f = r[h++], p = r[h++], d = i ? (t - l) / (f - l) : (t - v) / (p - v), d <= 1 && d >= 0) {
              var E = i ? (p - v) * d + v : (f - l) * d + l;
              return i ? [t, E] : [E, t];
            }
            l = f, v = p;
            break;
          case n.C:
            f = r[h++], p = r[h++], c = r[h++], D = r[h++], y = r[h++], m = r[h++];
            var _ = i ? at(l, f, c, y, t, u) : at(v, p, D, m, t, u);
            if (_ > 0)
              for (var S = 0; S < _; S++) {
                var b = u[S];
                if (b <= 1 && b >= 0) {
                  var E = i ? rt(v, p, D, m, b) : rt(l, f, c, y, b);
                  return i ? [t, E] : [E, t];
                }
              }
            l = y, v = m;
            break;
        }
      }
    }, e;
  })(kt)
), le = (
  /** @class */
  (function(o) {
    Q(e, o);
    function e() {
      return o !== null && o.apply(this, arguments) || this;
    }
    return e;
  })(Ot)
), ve = (
  /** @class */
  (function(o) {
    Q(e, o);
    function e(t) {
      var a = o.call(this, t) || this;
      return a.type = "ec-polygon", a;
    }
    return e.prototype.getDefaultShape = function() {
      return new le();
    }, e.prototype.buildPath = function(t, a) {
      var s = a.points, r = a.stackedOnPoints, n = 0, l = s.length / 2, v = a.smoothMonotone;
      if (a.connectNulls) {
        for (; l > 0 && N(s[l * 2 - 2], s[l * 2 - 1]); l--)
          ;
        for (; n < l && N(s[n * 2], s[n * 2 + 1]); n++)
          ;
      }
      for (; n < l; ) {
        var i = tt(t, s, n, l, l, 1, a.smooth, v, a.connectNulls);
        tt(t, r, n + i - 1, i, l, -1, a.stackedOnSmooth, v, a.connectNulls), n += i + 1, t.closePath();
      }
    }, e;
  })(kt)
), pt = {};
function ue(o, e) {
  if (process.env.NODE_ENV !== "production") {
    var t = o + "^_^" + e;
    pt[t] || (console.warn('[ECharts] DEPRECATED: "' + o + '" has been deprecated. ' + e), pt[t] = !0);
  }
}
function mt(o, e) {
  if (o.length === e.length) {
    for (var t = 0; t < o.length; t++)
      if (o[t] !== e[t])
        return;
    return !0;
  }
}
function yt(o) {
  for (var e = ct(), t = ct(), a = 0; a < o.length; ) {
    var s = o[a++], r = o[a++];
    N(s, r) || (ft(e, s), ft(t, r));
  }
  return [e, t];
}
function dt(o, e) {
  var t = yt(o), a = t[0], s = t[1], r = yt(e), n = r[0], l = r[1];
  return Math.max(Math.abs(a[0] - n[0]), Math.abs(s[0] - l[0]), Math.abs(a[1] - n[1]), Math.abs(s[1] - l[1]));
}
function bt(o) {
  return Pt(o) ? o : o ? 0.5 : 0;
}
function he(o, e, t) {
  if (t.valueDim == null)
    return [];
  for (var a = e.count(), s = $(a * 2), r = 0; r < a; r++) {
    var n = Tt(t, o, e, r);
    s[r * 2] = n[0], s[r * 2 + 1] = n[1];
  }
  return s;
}
function q(o, e, t, a, s) {
  var r = t.getBaseAxis(), n = r.dim === "x" || r.dim === "radius" ? 0 : 1, l = [], v = 0, i = [], u = [], h = [], g = [];
  if (s) {
    for (v = 0; v < o.length; v += 2) {
      var f = e || o;
      N(f[v], f[v + 1]) || g.push(o[v], o[v + 1]);
    }
    o = g;
  }
  for (v = 0; v < o.length - 2; v += 2)
    switch (h[0] = o[v + 2], h[1] = o[v + 3], u[0] = o[v], u[1] = o[v + 1], l.push(u[0], u[1]), a) {
      case "end":
        i[n] = h[n], i[1 - n] = u[1 - n], l.push(i[0], i[1]);
        break;
      case "middle":
        var p = (u[n] + h[n]) / 2, c = [];
        i[n] = c[n] = p, i[1 - n] = u[1 - n], c[1 - n] = h[1 - n], l.push(i[0], i[1]), l.push(c[0], c[1]);
        break;
      default:
        i[n] = u[n], i[1 - n] = h[1 - n], l.push(i[0], i[1]);
    }
  return l.push(o[v++], o[v++]), l;
}
function fe(o, e) {
  var t = [], a = o.length, s, r;
  function n(u, h, g) {
    var f = u.coord, p = (g - f) / (h.coord - f), c = Zt(p, [u.color, h.color]);
    return {
      coord: g,
      color: c
    };
  }
  for (var l = 0; l < a; l++) {
    var v = o[l], i = v.coord;
    if (i < 0)
      s = v;
    else if (i > e) {
      r ? t.push(n(r, v, e)) : s && t.push(n(s, v, 0), n(s, v, e));
      break;
    } else
      s && (t.push(n(s, v, 0)), s = null), t.push(v), r = v;
  }
  return t;
}
function ce(o, e, t) {
  var a = o.getVisual("visualMeta");
  if (!(!a || !a.length || !o.count())) {
    if (e.type !== "cartesian2d") {
      process.env.NODE_ENV !== "production" && console.warn("Visual map on line style is only supported on cartesian2d.");
      return;
    }
    for (var s, r, n = a.length - 1; n >= 0; n--) {
      var l = o.getDimensionInfo(a[n].dimension);
      if (s = l && l.coordDim, s === "x" || s === "y") {
        r = a[n];
        break;
      }
    }
    if (!r) {
      process.env.NODE_ENV !== "production" && console.warn("Visual map on line style only support x or y dimension.");
      return;
    }
    var v = e.getAxis(s), i = Et(r.stops, function(d) {
      return {
        coord: v.toGlobalCoord(v.dataToCoord(d.value)),
        color: d.color
      };
    }), u = i.length, h = r.outerColors.slice();
    u && i[0].coord > i[u - 1].coord && (i.reverse(), h.reverse());
    var g = fe(i, s === "x" ? t.getWidth() : t.getHeight()), f = g.length;
    if (!f && u)
      return i[0].coord < 0 ? h[1] ? h[1] : i[u - 1].color : h[0] ? h[0] : i[0].color;
    var p = 10, c = g[0].coord - p, D = g[f - 1].coord + p, y = D - c;
    if (y < 1e-3)
      return "transparent";
    Lt(g, function(d) {
      d.offset = (d.coord - c) / y;
    }), g.push({
      // NOTE: inRangeStopLen may still be 0 if stoplen is zero.
      offset: f ? g[f - 1].offset : 0.5,
      color: h[1] || "transparent"
    }), g.unshift({
      offset: f ? g[0].offset : 0.5,
      color: h[0] || "transparent"
    });
    var m = new qt(0, 0, 0, 0, g, !0);
    return m[s] = c, m[s + "2"] = D, m;
  }
}
function ge(o, e, t) {
  var a = o.get("showAllSymbol"), s = a === "auto";
  if (!(a && !s)) {
    var r = t.getAxesByScale("ordinal")[0];
    if (r && !(s && pe(r, e))) {
      var n = e.mapDimension(r.dim), l = {};
      return Lt(r.getViewLabels(), function(v) {
        v.tick.offInterval || (l[ee(r.scale, v.tick)] = 1);
      }), function(v) {
        return !l.hasOwnProperty(e.get(n, v));
      };
    }
  }
}
function pe(o, e) {
  var t = o.getExtent(), a = Math.abs(t[1] - t[0]) / o.scale.count();
  isNaN(a) && (a = 0);
  for (var s = e.count(), r = Math.max(1, Math.round(s / 5)), n = 0; n < s; n += r)
    if (wt.getSymbolSize(
      e,
      n
      // Only for cartesian, where `isHorizontal` exists.
    )[o.isHorizontal() ? 1 : 0] * 1.5 > a)
      return !1;
  return !0;
}
function me(o) {
  for (var e = o.length / 2; e > 0 && N(o[e * 2 - 2], o[e * 2 - 1]); e--)
    ;
  return e - 1;
}
function St(o, e) {
  return [o[e * 2], o[e * 2 + 1]];
}
function ye(o, e, t) {
  for (var a = o.length / 2, s = t === "x" ? 0 : 1, r, n, l = 0, v = -1, i = 0; i < a; i++)
    if (n = o[i * 2 + s], !N(n, o[i * 2 + 1 - s])) {
      if (i === 0) {
        r = n;
        continue;
      }
      if (r <= e && n >= e || r >= e && n <= e) {
        v = i;
        break;
      }
      l = i, r = n;
    }
  return {
    range: [l, v],
    t: (e - r) / (n - r)
  };
}
function Ct(o) {
  if (o.get(["endLabel", "show"]))
    return !0;
  for (var e = 0; e < ht.length; e++)
    if (o.get([ht[e], "endLabel", "show"]))
      return !0;
  return !1;
}
function x(o, e, t, a) {
  if (te(e, "cartesian2d")) {
    var s = a.getModel("endLabel"), r = s.get("valueAnimation"), n = a.getData(), l = {
      lastFrameIndex: 0
    }, v = Ct(a) ? function(f, p) {
      o._endLabelOnDuring(f, p, n, l, r, s, e);
    } : null, i = e.getBaseAxis().isHorizontal(), u = Yt(e, t, a, function() {
      var f = o._endLabel;
      f && t && l.originalX != null && f.attr({
        x: l.originalX,
        y: l.originalY
      });
    }, v);
    if (!a.get("clip", !0)) {
      var h = u.shape, g = Math.max(h.width, h.height);
      i ? (h.y -= g, h.height += g * 2) : (h.x -= g, h.width += g * 2);
    }
    return v && v(1, u), u;
  } else
    return process.env.NODE_ENV !== "production" && a.get(["endLabel", "show"]) && console.warn("endLabel is not supported for lines in polar systems."), xt(e, t, a);
}
function de(o, e) {
  var t = e.getBaseAxis(), a = t.isHorizontal(), s = t.inverse, r = a ? s ? "right" : "left" : "center", n = a ? "middle" : s ? "top" : "bottom";
  return {
    normal: {
      align: o.get("align") || r,
      verticalAlign: o.get("verticalAlign") || n
    }
  };
}
var be = (
  /** @class */
  (function(o) {
    Q(e, o);
    function e() {
      return o !== null && o.apply(this, arguments) || this;
    }
    return e.prototype.init = function() {
      var t = new _t(), a = new $t();
      this.group.add(a.group), this._symbolDraw = a, this._lineGroup = t, this._changePolyState = Rt(this._changePolyState, this);
    }, e.prototype.render = function(t, a, s) {
      var r = t.coordinateSystem, n = this.group, l = t.getData(), v = t.getModel("lineStyle"), i = t.getModel("areaStyle"), u = l.getLayout("points") || [], h = r.type === "polar", g = this._coordSys, f = this._symbolDraw, p = this._polyline, c = this._polygon, D = this._lineGroup, y = !a.ssr && t.get("animation"), m = !i.isEmpty(), d = i.get("origin"), E = At(r, l, d), _ = m && he(r, l, E), S = t.get("showSymbol"), b = t.get("connectNulls"), A = S && !h && ge(t, l, r), w = this._data;
      w && w.eachItemGraphicEl(function(R, Nt) {
        R.__temp && (n.remove(R), w.setItemGraphicEl(Nt, null));
      }), S || f.remove(), n.add(D);
      var k = h ? !1 : t.get("step"), L;
      r && r.getArea && t.get("clip", !0) && (L = r.getArea(), L.width != null ? (L.x -= 0.1, L.y -= 0.1, L.width += 0.2, L.height += 0.2) : L.r0 && (L.r0 -= 0.5, L.r += 0.5)), this._clipShapeForSymbol = L;
      var P = ce(l, r, s) || l.getVisual("style")[l.getVisual("drawType")];
      if (!(p && g.type === r.type && k === this._step))
        S && f.updateData(l, {
          isIgnore: A,
          clipShape: L,
          disableAnimation: !0,
          getSymbolPoint: function(R) {
            return [u[R * 2], u[R * 2 + 1]];
          }
        }), y && this._initSymbolLabelAnimation(l, r, L), k && (_ && (_ = q(_, u, r, k, b)), u = q(u, null, r, k, b)), p = this._newPolyline(u), m ? c = this._newPolygon(u, _) : c && (D.remove(c), c = this._polygon = null), h || this._initOrUpdateEndLabel(t, r, nt(P)), D.setClipPath(x(this, r, !0, t));
      else {
        m && !c ? c = this._newPolygon(u, _) : c && !m && (D.remove(c), c = this._polygon = null), h || this._initOrUpdateEndLabel(t, r, nt(P));
        var T = D.getClipPath();
        if (T) {
          var H = x(this, r, !1, t);
          Ht(T, {
            shape: H.shape
          }, t);
        } else
          D.setClipPath(x(this, r, !0, t));
        S && f.updateData(l, {
          isIgnore: A,
          clipShape: L,
          disableAnimation: !0,
          getSymbolPoint: function(R) {
            return [u[R * 2], u[R * 2 + 1]];
          }
        }), (!mt(this._stackedOnPoints, _) || !mt(this._points, u)) && (y ? this._doUpdateAnimation(l, _, r, s, k, d, b) : (k && (_ && (_ = q(_, u, r, k, b)), u = q(u, null, r, k, b)), p.setShape({
          points: u
        }), c && c.setShape({
          points: u,
          stackedOnPoints: _
        })));
      }
      var V = t.getModel("emphasis"), I = V.get("focus"), z = V.get("blurScope"), O = V.get("disabled");
      if (p.useStyle(it(
        // Use color in lineStyle first
        v.getLineStyle(),
        {
          fill: "none",
          stroke: P,
          lineJoin: "bevel"
        }
      )), ot(p, t, "lineStyle"), p.style.lineWidth > 0 && t.get(["emphasis", "lineStyle", "width"]) === "bolder") {
        var C = p.getState("emphasis").style;
        C.lineWidth = +p.style.lineWidth + 1;
      }
      K(p).seriesIndex = t.seriesIndex, st(p, I, z, O);
      var B = bt(t.get("smooth")), W = t.get("smoothMonotone");
      if (p.setShape({
        smooth: B,
        smoothMonotone: W,
        connectNulls: b
      }), c) {
        var J = l.getCalculationInfo("stackedOnSeries"), G = 0;
        c.useStyle(it(i.getAreaStyle(), {
          fill: P,
          opacity: 0.7,
          lineJoin: "bevel",
          decal: l.getVisual("style").decal
        })), J && (G = bt(J.get("smooth"))), c.setShape({
          smooth: B,
          stackedOnSmooth: G,
          smoothMonotone: W,
          connectNulls: b
        }), ot(c, t, "areaStyle"), K(c).seriesIndex = t.seriesIndex, st(c, I, z, O);
      }
      var F = this._changePolyState;
      l.eachItemGraphicEl(function(R) {
        R && (R.onHoverStateChange = F);
      }), this._polyline.onHoverStateChange = F, this._data = l, this._coordSys = r, this._stackedOnPoints = _, this._points = u, this._step = k, this._valueOrigin = d;
      var Z = t.get("triggerEvent"), j = t.get("triggerLineEvent");
      process.env.NODE_ENV !== "production" && j && ue("triggerLineEvent", "Use the `triggerEvent` option instead.");
      var It = j === !0 || Z === !0 || Z === "line", Vt = j === !0 || Z === !0 || Z === "area";
      this.packEventData(t, p, It), c && this.packEventData(t, c, Vt);
    }, e.prototype.packEventData = function(t, a, s) {
      K(a).eventData = s ? {
        componentType: "series",
        componentSubType: "line",
        componentIndex: t.componentIndex,
        seriesIndex: t.seriesIndex,
        seriesName: t.name,
        seriesType: "line",
        // for determining this event is triggered by area or line
        selfType: a === this._polygon ? "area" : "line"
      } : null;
    }, e.prototype.highlight = function(t, a, s, r) {
      var n = t.getData(), l = lt(n, r);
      if (this._changePolyState("emphasis"), !(l instanceof Array) && l != null && l >= 0) {
        var v = n.getLayout("points"), i = n.getItemGraphicEl(l);
        if (!i) {
          var u = v[l * 2], h = v[l * 2 + 1];
          if (N(u, h) || this._clipShapeForSymbol && !this._clipShapeForSymbol.contain(u, h))
            return;
          var g = t.get("zlevel") || 0, f = t.get("z") || 0;
          i = new wt(n, l), i.x = u, i.y = h, i.setZ(g, f);
          var p = i.getSymbolPath().getTextContent();
          p && (p.zlevel = g, p.z = f, p.z2 = this._polyline.z2 + 1), i.__temp = !0, n.setItemGraphicEl(l, i), i.stopSymbolAnimation(!0), this.group.add(i);
        }
        i.highlight();
      } else
        X.prototype.highlight.call(this, t, a, s, r);
    }, e.prototype.downplay = function(t, a, s, r) {
      var n = t.getData(), l = lt(n, r);
      if (this._changePolyState("normal"), l != null && l >= 0) {
        var v = n.getItemGraphicEl(l);
        v && (v.__temp ? (n.setItemGraphicEl(l, null), this.group.remove(v)) : v.downplay());
      } else
        X.prototype.downplay.call(this, t, a, s, r);
    }, e.prototype._changePolyState = function(t) {
      var a = this._polygon;
      vt(this._polyline, t), a && vt(a, t);
    }, e.prototype._newPolyline = function(t) {
      var a = this._polyline;
      return a && this._lineGroup.remove(a), a = new se({
        shape: {
          points: t
        },
        segmentIgnoreThreshold: 2,
        z2: 10
      }), this._lineGroup.add(a), this._polyline = a, a;
    }, e.prototype._newPolygon = function(t, a) {
      var s = this._polygon;
      return s && this._lineGroup.remove(s), s = new ve({
        shape: {
          points: t,
          stackedOnPoints: a
        },
        segmentIgnoreThreshold: 2
      }), this._lineGroup.add(s), this._polygon = s, s;
    }, e.prototype._initSymbolLabelAnimation = function(t, a, s) {
      var r, n, l = a.getBaseAxis(), v = l.inverse;
      a.type === "cartesian2d" ? (r = l.isHorizontal(), n = !1) : a.type === "polar" && (r = l.dim === "angle", n = !0);
      var i = t.hostModel, u = i.get("animationDuration");
      Y(u) && (u = u(null));
      var h = i.get("animationDelay") || 0, g = Y(h) ? h(null) : h;
      t.eachItemGraphicEl(function(f, p) {
        var c = f;
        if (c) {
          var D = [f.x, f.y], y = void 0, m = void 0, d = void 0;
          if (s)
            if (n) {
              var E = s, _ = a.pointToCoord(D);
              r ? (y = E.startAngle, m = E.endAngle, d = -_[1] / 180 * Math.PI) : (y = E.r0, m = E.r, d = _[0]);
            } else {
              var S = s;
              r ? (y = S.x, m = S.x + S.width, d = f.x) : (y = S.y + S.height, m = S.y, d = f.y);
            }
          var b = m === y ? 0 : (d - y) / (m - y);
          v && (b = 1 - b);
          var A = Y(h) ? h(p) : u * b + g, w = c.getSymbolPath(), k = w.getTextContent();
          c.attr({
            scaleX: 0,
            scaleY: 0
          }), c.animateTo({
            scaleX: 1,
            scaleY: 1
          }, {
            duration: 200,
            setToFinal: !0,
            delay: A
          }), k && k.animateFrom({
            style: {
              opacity: 0
            }
          }, {
            duration: 300,
            delay: A
          }), w.disableLabelAnimation = !0;
        }
      });
    }, e.prototype._initOrUpdateEndLabel = function(t, a, s) {
      var r = t.getModel("endLabel");
      if (Ct(t)) {
        var n = t.getData(), l = this._polyline, v = n.getLayout("points");
        if (!v) {
          l.removeTextContent(), this._endLabel = null;
          return;
        }
        var i = this._endLabel;
        i || (i = this._endLabel = new zt({
          z2: 200
          // should be higher than item symbol
        }), i.ignoreClip = !0, l.setTextContent(this._endLabel), l.disableLabelAnimation = !0);
        var u = me(v);
        u >= 0 && (Bt(l, Wt(t, "endLabel"), {
          inheritColor: s,
          labelFetcher: t,
          labelDataIndex: u,
          defaultText: function(h, g, f) {
            return f != null ? Kt(n, f) : Xt(n, h);
          },
          enableTextSetter: !0
        }, de(r, a)), l.textConfig.position = null);
      } else this._endLabel && (this._polyline.removeTextContent(), this._endLabel = null);
    }, e.prototype._endLabelOnDuring = function(t, a, s, r, n, l, v) {
      var i = this._endLabel, u = this._polyline;
      if (i) {
        t < 1 && r.originalX == null && (r.originalX = i.x, r.originalY = i.y);
        var h = s.getLayout("points"), g = s.hostModel, f = g.get("connectNulls"), p = l.get("precision"), c = l.get("distance") || 0, D = v.getBaseAxis(), y = D.isHorizontal(), m = D.inverse, d = a.shape, E = m ? y ? d.x : d.y + d.height : y ? d.x + d.width : d.y, _ = (y ? c : 0) * (m ? -1 : 1), S = (y ? 0 : -c) * (m ? -1 : 1), b = y ? "x" : "y", A = ye(h, E, b), w = A.range, k = w[1] - w[0], L = void 0;
        if (k >= 1) {
          if (k > 1 && !f) {
            var P = St(h, w[0]);
            i.attr({
              x: P[0] + _,
              y: P[1] + S
            }), n && (L = g.getRawValue(w[0]));
          } else {
            var P = u.getPointOn(E, b);
            P && i.attr({
              x: P[0] + _,
              y: P[1] + S
            });
            var T = g.getRawValue(w[0]), H = g.getRawValue(w[1]);
            n && (L = Ut(s, p, T, H, A.t));
          }
          r.lastFrameIndex = w[0];
        } else {
          var V = t === 1 || r.lastFrameIndex > 0 ? w[0] : 0, P = St(h, V);
          n && (L = g.getRawValue(V)), i.attr({
            x: P[0] + _,
            y: P[1] + S
          });
        }
        if (n) {
          var I = Mt(i);
          typeof I.setLabelText == "function" && I.setLabelText(L);
        }
      }
    }, e.prototype._doUpdateAnimation = function(t, a, s, r, n, l, v) {
      var i = this._polyline, u = this._polygon, h = t.hostModel, g = oe(this._data, t, this._stackedOnPoints, a, this._coordSys, s, this._valueOrigin), f = g.current, p = g.stackedOnCurrent, c = g.next, D = g.stackedOnNext;
      if (n && (p = q(g.stackedOnCurrent, g.current, s, n, v), f = q(g.current, null, s, n, v), D = q(g.stackedOnNext, g.next, s, n, v), c = q(g.next, null, s, n, v)), dt(f, c) > 3e3 || u && dt(p, D) > 3e3) {
        i.stopAnimation(), i.setShape({
          points: c
        }), u && (u.stopAnimation(), u.setShape({
          points: c,
          stackedOnPoints: D
        }));
        return;
      }
      i.shape.__points = g.current, i.shape.points = f;
      var y = {
        shape: {
          points: c
        }
      };
      g.current !== f && (y.shape.__points = g.next), i.stopAnimation(), ut(i, y, h), u && (u.setShape({
        // Reuse the points with polyline.
        points: f,
        stackedOnPoints: p
      }), u.stopAnimation(), ut(u, {
        shape: {
          stackedOnPoints: D
        }
      }, h), i.shape.points !== u.shape.points && (u.shape.points = i.shape.points));
      for (var m = [], d = g.status, E = 0; E < d.length; E++) {
        var _ = d[E].cmd;
        if (_ === "=") {
          var S = t.getItemGraphicEl(d[E].idx1);
          S && m.push({
            el: S,
            ptIdx: E
            // Index of points
          });
        }
      }
      i.animators && i.animators.length && i.animators[0].during(function() {
        u && u.dirtyShape();
        for (var b = i.shape.__points, A = 0; A < m.length; A++) {
          var w = m[A].el, k = m[A].ptIdx * 2;
          w.x = b[k], w.y = b[k + 1], w.markRedraw();
        }
      });
    }, e.prototype.remove = function(t) {
      var a = this.group, s = this._data;
      this._lineGroup.removeAll(), this._symbolDraw.remove(!0), s && s.eachItemGraphicEl(function(r, n) {
        r.__temp && (a.remove(r), s.setItemGraphicEl(n, null));
      }), this._polyline = this._polygon = this._coordSys = this._points = this._stackedOnPoints = this._endLabel = this._data = null;
    }, e.type = "line", e;
  })(X)
);
function Se(o) {
  o.registerChartView(be), o.registerSeriesModel(re), o.registerLayout(Qt("line", !0)), o.registerVisual({
    seriesType: "line",
    reset: function(e) {
      var t = e.getData(), a = e.getModel("lineStyle").getLineStyle();
      a && !a.stroke && (a.stroke = t.getVisual("style").fill), t.setVisual("legendLineStyle", a);
    }
  }), o.registerProcessor(o.PRIORITY.PROCESSOR.STATISTIC, ae("line"));
}
Jt([Se]);
