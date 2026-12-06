import { _ as $, G as St, c as at, t as _t, S as Ft, m as Dt, i as Pt, P as Vt, a as et, b as kt, d as rt, e as Rt, f as it, g as Nt, h as nt, s as ot, j as K, k as lt, q as st, C as X, l as vt, n as Y, Z as Ht, o as zt, p as Bt, r as Wt, u as Ut, v as ut, w as Lt, L as qt, x as ht, y as ft, z as Mt, A as gt, B as Zt } from "./extension-D_WX6s5S.js";
import { c as Jt } from "./createSeriesData-BKqGgsHs.js";
import { S as jt, a as Et, p as $t } from "./points-CbKlRiE9.js";
import { i as ct } from "./helper-CzJ_M5_D.js";
import { c as j, g as Qt, a as Kt, b as Xt, d as Yt } from "./createClipPathFromCoordSys-ykKZmHbK.js";
import { i as xt } from "./CoordinateSystem-DPDKRjj9.js";
import { g as ta } from "./axisHelper-C4g5CiQv.js";
import { d as aa } from "./dataSample-CweSqApe.js";
var ea = (
  /** @class */
  (function(l) {
    $(a, l);
    function a() {
      var t = l !== null && l.apply(this, arguments) || this;
      return t.type = a.type, t.hasSymbolVisual = !0, t;
    }
    return a.prototype.getInitialData = function(t) {
      return Jt(null, this, {
        useEncodeDefaulter: !0
      });
    }, a.prototype.getLegendIcon = function(t) {
      var e = new St(), o = at("line", 0, t.itemHeight / 2, t.itemWidth, 0, t.lineStyle.stroke, !1);
      e.add(o), o.setStyle(t.lineStyle);
      var r = this.getData().getVisual("symbol"), i = this.getData().getVisual("symbolRotate"), s = r === "none" ? "circle" : r, v = t.itemHeight * 0.8, n = at(s, (t.itemWidth - v) / 2, (t.itemHeight - v) / 2, v, v, t.itemStyle.fill);
      e.add(n), n.setStyle(t.itemStyle);
      var u = t.iconRotate === "inherit" ? i : t.iconRotate || 0;
      return n.rotation = u * Math.PI / 180, n.setOrigin([t.itemWidth / 2, t.itemHeight / 2]), s.indexOf("empty") > -1 && (n.style.stroke = n.style.fill, n.style.fill = _t.color.neutral00, n.style.lineWidth = 2), e;
    }, a.type = "series.line", a.dependencies = ["grid", "polar"], a.defaultOption = {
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
    }, a;
  })(Ft)
);
function At(l, a, t) {
  var e = l.getBaseAxis(), o = l.getOtherAxis(e), r = ra(o, t), i = e.dim, s = o.dim, v = a.mapDimension(s), n = a.mapDimension(i), u = s === "x" || s === "radius" ? 1 : 0, h = Dt(l.dimensions, function(p) {
    return a.mapDimension(p);
  }), c = !1, f = a.getCalculationInfo("stackResultDimension");
  return ct(
    a,
    h[0]
    /* , dims[1] */
  ) && (c = !0, h[0] = f), ct(
    a,
    h[1]
    /* , dims[0] */
  ) && (c = !0, h[1] = f), {
    dataDimsForPoint: h,
    valueStart: r,
    valueAxisDim: s,
    baseAxisDim: i,
    stacked: !!c,
    valueDim: v,
    baseDim: n,
    baseDataOffset: u,
    stackedOverDimension: a.getCalculationInfo("stackedOverDimension")
  };
}
function ra(l, a) {
  var t = 0, e = l.scale.getExtent();
  return a === "start" ? t = e[0] : a === "end" ? t = e[1] : Pt(a) && !isNaN(a) ? t = a : e[0] > 0 ? t = e[0] : e[1] < 0 && (t = e[1]), t;
}
function wt(l, a, t, e) {
  var o = NaN;
  l.stacked && (o = t.get(t.getCalculationInfo("stackedOverDimension"), e)), isNaN(o) && (o = l.valueStart);
  var r = l.baseDataOffset, i = [];
  return i[r] = t.get(l.baseDim, e), i[1 - r] = o, a.dataToPoint(i);
}
function F(l, a) {
  return !isFinite(l) || !isFinite(a);
}
function ia(l, a) {
  var t = [];
  return a.diff(l).add(function(e) {
    t.push({
      cmd: "+",
      idx: e
    });
  }).update(function(e, o) {
    t.push({
      cmd: "=",
      idx: o,
      idx1: e
    });
  }).remove(function(e) {
    t.push({
      cmd: "-",
      idx: e
    });
  }).execute(), t;
}
function na(l, a, t, e, o, r, i, s) {
  for (var v = ia(l, a), n = [], u = [], h = [], c = [], f = [], p = [], g = [], D = At(o, a, i), y = l.getLayout("points") || [], m = a.getLayout("points") || [], b = 0; b < v.length; b++) {
    var P = v[b], _ = !0, S = void 0, d = void 0;
    switch (P.cmd) {
      case "=":
        S = P.idx * 2, d = P.idx1 * 2;
        var w = y[S], A = y[S + 1], L = m[d], E = m[d + 1];
        (isNaN(w) || isNaN(A)) && (w = L, A = E), n.push(w, A), u.push(L, E), h.push(t[S], t[S + 1]), c.push(e[d], e[d + 1]), g.push(a.getRawIndex(P.idx1));
        break;
      case "+":
        var k = P.idx, T = D.dataDimsForPoint, H = o.dataToPoint([a.get(T[0], k), a.get(T[1], k)]);
        d = k * 2, n.push(H[0], H[1]), u.push(m[d], m[d + 1]);
        var G = wt(D, o, a, k);
        h.push(G[0], G[1]), c.push(e[d], e[d + 1]), g.push(a.getRawIndex(k));
        break;
      case "-":
        _ = !1;
    }
    _ && (f.push(P), p.push(p.length));
  }
  p.sort(function(Z, Q) {
    return g[Z] - g[Q];
  });
  for (var O = n.length, z = j(O), C = j(O), I = j(O), B = j(O), W = [], b = 0; b < p.length; b++) {
    var J = p[b], V = b * 2, R = J * 2;
    z[V] = n[R], z[V + 1] = n[R + 1], C[V] = u[R], C[V + 1] = u[R + 1], I[V] = h[R], I[V + 1] = h[R + 1], B[V] = c[R], B[V + 1] = c[R + 1], W[b] = f[J];
  }
  return {
    current: z,
    next: C,
    stackedOnCurrent: I,
    stackedOnNext: B,
    status: W
  };
}
var U = Math.min, q = Math.max;
function tt(l, a, t, e, o, r, i, s, v) {
  for (var n, u, h, c, f, p, g = t, D = 0; D < e; D++) {
    var y = a[g * 2], m = a[g * 2 + 1];
    if (g >= o || g < 0)
      break;
    if (F(y, m)) {
      if (v) {
        g += r;
        continue;
      }
      break;
    }
    if (g === t)
      l[r > 0 ? "moveTo" : "lineTo"](y, m), h = y, c = m;
    else {
      var b = y - n, P = m - u;
      if (b * b + P * P < 0.5) {
        g += r;
        continue;
      }
      if (i > 0) {
        for (var _ = g + r, S = a[_ * 2], d = a[_ * 2 + 1]; S === y && d === m && D < e; )
          D++, _ += r, g += r, S = a[_ * 2], d = a[_ * 2 + 1], y = a[g * 2], m = a[g * 2 + 1], b = y - n, P = m - u;
        var w = D + 1;
        if (v)
          for (; F(S, d) && w < e; )
            w++, _ += r, S = a[_ * 2], d = a[_ * 2 + 1];
        var A = 0.5, L = 0, E = 0, k = void 0, T = void 0;
        if (w >= e || F(S, d))
          f = y, p = m;
        else {
          L = S - n, E = d - u;
          var H = y - n, G = S - y, O = m - u, z = d - m, C = void 0, I = void 0;
          if (s === "x") {
            C = Math.abs(H), I = Math.abs(G);
            var B = L > 0 ? 1 : -1;
            f = y - B * C * i, p = m, k = y + B * I * i, T = m;
          } else if (s === "y") {
            C = Math.abs(O), I = Math.abs(z);
            var W = E > 0 ? 1 : -1;
            f = y, p = m - W * C * i, k = y, T = m + W * I * i;
          } else
            C = Math.sqrt(H * H + O * O), I = Math.sqrt(G * G + z * z), A = I / (I + C), f = y - L * i * (1 - A), p = m - E * i * (1 - A), k = y + L * i * A, T = m + E * i * A, k = U(k, q(S, y)), T = U(T, q(d, m)), k = q(k, U(S, y)), T = q(T, U(d, m)), L = k - y, E = T - m, f = y - L * C / I, p = m - E * C / I, f = U(f, q(n, y)), p = U(p, q(u, m)), f = q(f, U(n, y)), p = q(p, U(u, m)), L = y - f, E = m - p, k = y + L * I / C, T = m + E * I / C;
        }
        l.bezierCurveTo(h, c, f, p, y, m), h = k, c = T;
      } else
        l.lineTo(y, m);
    }
    n = y, u = m, g += r;
  }
  return D;
}
var Tt = (
  /** @class */
  /* @__PURE__ */ (function() {
    function l() {
      this.smooth = 0, this.smoothConstraint = !0;
    }
    return l;
  })()
), oa = (
  /** @class */
  (function(l) {
    $(a, l);
    function a(t) {
      var e = l.call(this, t) || this;
      return e.type = "ec-polyline", e;
    }
    return a.prototype.getDefaultStyle = function() {
      return {
        stroke: _t.color.neutral99,
        fill: null
      };
    }, a.prototype.getDefaultShape = function() {
      return new Tt();
    }, a.prototype.buildPath = function(t, e) {
      var o = e.points, r = 0, i = o.length / 2;
      if (e.connectNulls) {
        for (; i > 0 && F(o[i * 2 - 2], o[i * 2 - 1]); i--)
          ;
        for (; r < i && F(o[r * 2], o[r * 2 + 1]); r++)
          ;
      }
      for (; r < i; )
        r += tt(t, o, r, i, i, 1, e.smooth, e.smoothMonotone, e.connectNulls) + 1;
    }, a.prototype.getPointOn = function(t, e) {
      this.path || (this.createPathProxy(), this.buildPath(this.path, this.shape));
      for (var o = this.path, r = o.data, i = Vt.CMD, s, v, n = e === "x", u = [], h = 0; h < r.length; ) {
        var c = r[h++], f = void 0, p = void 0, g = void 0, D = void 0, y = void 0, m = void 0, b = void 0;
        switch (c) {
          case i.M:
            s = r[h++], v = r[h++];
            break;
          case i.L:
            if (f = r[h++], p = r[h++], b = n ? (t - s) / (f - s) : (t - v) / (p - v), b <= 1 && b >= 0) {
              var P = n ? (p - v) * b + v : (f - s) * b + s;
              return n ? [t, P] : [P, t];
            }
            s = f, v = p;
            break;
          case i.C:
            f = r[h++], p = r[h++], g = r[h++], D = r[h++], y = r[h++], m = r[h++];
            var _ = n ? et(s, f, g, y, t, u) : et(v, p, D, m, t, u);
            if (_ > 0)
              for (var S = 0; S < _; S++) {
                var d = u[S];
                if (d <= 1 && d >= 0) {
                  var P = n ? rt(v, p, D, m, d) : rt(s, f, g, y, d);
                  return n ? [t, P] : [P, t];
                }
              }
            s = y, v = m;
            break;
        }
      }
    }, a;
  })(kt)
), la = (
  /** @class */
  (function(l) {
    $(a, l);
    function a() {
      return l !== null && l.apply(this, arguments) || this;
    }
    return a;
  })(Tt)
), sa = (
  /** @class */
  (function(l) {
    $(a, l);
    function a(t) {
      var e = l.call(this, t) || this;
      return e.type = "ec-polygon", e;
    }
    return a.prototype.getDefaultShape = function() {
      return new la();
    }, a.prototype.buildPath = function(t, e) {
      var o = e.points, r = e.stackedOnPoints, i = 0, s = o.length / 2, v = e.smoothMonotone;
      if (e.connectNulls) {
        for (; s > 0 && F(o[s * 2 - 2], o[s * 2 - 1]); s--)
          ;
        for (; i < s && F(o[i * 2], o[i * 2 + 1]); i++)
          ;
      }
      for (; i < s; ) {
        var n = tt(t, o, i, s, s, 1, e.smooth, v, e.connectNulls);
        tt(t, r, i + n - 1, n, s, -1, e.stackedOnSmooth, v, e.connectNulls), i += n + 1, t.closePath();
      }
    }, a;
  })(kt)
);
function pt(l, a) {
  if (l.length === a.length) {
    for (var t = 0; t < l.length; t++)
      if (l[t] !== a[t])
        return;
    return !0;
  }
}
function mt(l) {
  for (var a = gt(), t = gt(), e = 0; e < l.length; ) {
    var o = l[e++], r = l[e++];
    F(o, r) || (ft(a, o), ft(t, r));
  }
  return [a, t];
}
function yt(l, a) {
  var t = mt(l), e = t[0], o = t[1], r = mt(a), i = r[0], s = r[1];
  return Math.max(Math.abs(e[0] - i[0]), Math.abs(o[0] - s[0]), Math.abs(e[1] - i[1]), Math.abs(o[1] - s[1]));
}
function bt(l) {
  return Pt(l) ? l : l ? 0.5 : 0;
}
function va(l, a, t) {
  if (t.valueDim == null)
    return [];
  for (var e = a.count(), o = j(e * 2), r = 0; r < e; r++) {
    var i = wt(t, l, a, r);
    o[r * 2] = i[0], o[r * 2 + 1] = i[1];
  }
  return o;
}
function M(l, a, t, e, o) {
  var r = t.getBaseAxis(), i = r.dim === "x" || r.dim === "radius" ? 0 : 1, s = [], v = 0, n = [], u = [], h = [], c = [];
  if (o) {
    for (v = 0; v < l.length; v += 2) {
      var f = a || l;
      F(f[v], f[v + 1]) || c.push(l[v], l[v + 1]);
    }
    l = c;
  }
  for (v = 0; v < l.length - 2; v += 2)
    switch (h[0] = l[v + 2], h[1] = l[v + 3], u[0] = l[v], u[1] = l[v + 1], s.push(u[0], u[1]), e) {
      case "end":
        n[i] = h[i], n[1 - i] = u[1 - i], s.push(n[0], n[1]);
        break;
      case "middle":
        var p = (u[i] + h[i]) / 2, g = [];
        n[i] = g[i] = p, n[1 - i] = u[1 - i], g[1 - i] = h[1 - i], s.push(n[0], n[1]), s.push(g[0], g[1]);
        break;
      default:
        n[i] = u[i], n[1 - i] = h[1 - i], s.push(n[0], n[1]);
    }
  return s.push(l[v++], l[v++]), s;
}
function ua(l, a) {
  var t = [], e = l.length, o, r;
  function i(u, h, c) {
    var f = u.coord, p = (c - f) / (h.coord - f), g = Mt(p, [u.color, h.color]);
    return {
      coord: c,
      color: g
    };
  }
  for (var s = 0; s < e; s++) {
    var v = l[s], n = v.coord;
    if (n < 0)
      o = v;
    else if (n > a) {
      r ? t.push(i(r, v, a)) : o && t.push(i(o, v, 0), i(o, v, a));
      break;
    } else
      o && (t.push(i(o, v, 0)), o = null), t.push(v), r = v;
  }
  return t;
}
function ha(l, a, t) {
  var e = l.getVisual("visualMeta");
  if (!(!e || !e.length || !l.count()) && a.type === "cartesian2d") {
    for (var o, r, i = e.length - 1; i >= 0; i--) {
      var s = l.getDimensionInfo(e[i].dimension);
      if (o = s && s.coordDim, o === "x" || o === "y") {
        r = e[i];
        break;
      }
    }
    if (r) {
      var v = a.getAxis(o), n = Dt(r.stops, function(b) {
        return {
          coord: v.toGlobalCoord(v.dataToCoord(b.value)),
          color: b.color
        };
      }), u = n.length, h = r.outerColors.slice();
      u && n[0].coord > n[u - 1].coord && (n.reverse(), h.reverse());
      var c = ua(n, o === "x" ? t.getWidth() : t.getHeight()), f = c.length;
      if (!f && u)
        return n[0].coord < 0 ? h[1] ? h[1] : n[u - 1].color : h[0] ? h[0] : n[0].color;
      var p = 10, g = c[0].coord - p, D = c[f - 1].coord + p, y = D - g;
      if (y < 1e-3)
        return "transparent";
      Lt(c, function(b) {
        b.offset = (b.coord - g) / y;
      }), c.push({
        // NOTE: inRangeStopLen may still be 0 if stoplen is zero.
        offset: f ? c[f - 1].offset : 0.5,
        color: h[1] || "transparent"
      }), c.unshift({
        offset: f ? c[0].offset : 0.5,
        color: h[0] || "transparent"
      });
      var m = new qt(0, 0, 0, 0, c, !0);
      return m[o] = g, m[o + "2"] = D, m;
    }
  }
}
function fa(l, a, t) {
  var e = l.get("showAllSymbol"), o = e === "auto";
  if (!(e && !o)) {
    var r = t.getAxesByScale("ordinal")[0];
    if (r && !(o && ga(r, a))) {
      var i = a.mapDimension(r.dim), s = {};
      return Lt(r.getViewLabels(), function(v) {
        v.tick.offInterval || (s[ta(r.scale, v.tick)] = 1);
      }), function(v) {
        return !s.hasOwnProperty(a.get(i, v));
      };
    }
  }
}
function ga(l, a) {
  var t = l.getExtent(), e = Math.abs(t[1] - t[0]) / l.scale.count();
  isNaN(e) && (e = 0);
  for (var o = a.count(), r = Math.max(1, Math.round(o / 5)), i = 0; i < o; i += r)
    if (Et.getSymbolSize(
      a,
      i
      // Only for cartesian, where `isHorizontal` exists.
    )[l.isHorizontal() ? 1 : 0] * 1.5 > e)
      return !1;
  return !0;
}
function ca(l) {
  for (var a = l.length / 2; a > 0 && F(l[a * 2 - 2], l[a * 2 - 1]); a--)
    ;
  return a - 1;
}
function dt(l, a) {
  return [l[a * 2], l[a * 2 + 1]];
}
function pa(l, a, t) {
  for (var e = l.length / 2, o = t === "x" ? 0 : 1, r, i, s = 0, v = -1, n = 0; n < e; n++)
    if (i = l[n * 2 + o], !F(i, l[n * 2 + 1 - o])) {
      if (n === 0) {
        r = i;
        continue;
      }
      if (r <= a && i >= a || r >= a && i <= a) {
        v = n;
        break;
      }
      s = n, r = i;
    }
  return {
    range: [s, v],
    t: (a - r) / (i - r)
  };
}
function Ct(l) {
  if (l.get(["endLabel", "show"]))
    return !0;
  for (var a = 0; a < ht.length; a++)
    if (l.get([ht[a], "endLabel", "show"]))
      return !0;
  return !1;
}
function x(l, a, t, e) {
  if (xt(a, "cartesian2d")) {
    var o = e.getModel("endLabel"), r = o.get("valueAnimation"), i = e.getData(), s = {
      lastFrameIndex: 0
    }, v = Ct(e) ? function(f, p) {
      l._endLabelOnDuring(f, p, i, s, r, o, a);
    } : null, n = a.getBaseAxis().isHorizontal(), u = Xt(a, t, e, function() {
      var f = l._endLabel;
      f && t && s.originalX != null && f.attr({
        x: s.originalX,
        y: s.originalY
      });
    }, v);
    if (!e.get("clip", !0)) {
      var h = u.shape, c = Math.max(h.width, h.height);
      n ? (h.y -= c, h.height += c * 2) : (h.x -= c, h.width += c * 2);
    }
    return v && v(1, u), u;
  } else
    return Yt(a, t, e);
}
function ma(l, a) {
  var t = a.getBaseAxis(), e = t.isHorizontal(), o = t.inverse, r = e ? o ? "right" : "left" : "center", i = e ? "middle" : o ? "top" : "bottom";
  return {
    normal: {
      align: l.get("align") || r,
      verticalAlign: l.get("verticalAlign") || i
    }
  };
}
var ya = (
  /** @class */
  (function(l) {
    $(a, l);
    function a() {
      return l !== null && l.apply(this, arguments) || this;
    }
    return a.prototype.init = function() {
      var t = new St(), e = new jt();
      this.group.add(e.group), this._symbolDraw = e, this._lineGroup = t, this._changePolyState = Rt(this._changePolyState, this);
    }, a.prototype.render = function(t, e, o) {
      var r = t.coordinateSystem, i = this.group, s = t.getData(), v = t.getModel("lineStyle"), n = t.getModel("areaStyle"), u = s.getLayout("points") || [], h = r.type === "polar", c = this._coordSys, f = this._symbolDraw, p = this._polyline, g = this._polygon, D = this._lineGroup, y = !e.ssr && t.get("animation"), m = !n.isEmpty(), b = n.get("origin"), P = At(r, s, b), _ = m && va(r, s, P), S = t.get("showSymbol"), d = t.get("connectNulls"), w = S && !h && fa(t, s, r), A = this._data;
      A && A.eachItemGraphicEl(function(N, Gt) {
        N.__temp && (i.remove(N), A.setItemGraphicEl(Gt, null));
      }), S || f.remove(), i.add(D);
      var L = h ? !1 : t.get("step"), E;
      r && r.getArea && t.get("clip", !0) && (E = r.getArea(), E.width != null ? (E.x -= 0.1, E.y -= 0.1, E.width += 0.2, E.height += 0.2) : E.r0 && (E.r0 -= 0.5, E.r += 0.5)), this._clipShapeForSymbol = E;
      var k = ha(s, r, o) || s.getVisual("style")[s.getVisual("drawType")];
      if (!(p && c.type === r.type && L === this._step))
        S && f.updateData(s, {
          isIgnore: w,
          clipShape: E,
          disableAnimation: !0,
          getSymbolPoint: function(N) {
            return [u[N * 2], u[N * 2 + 1]];
          }
        }), y && this._initSymbolLabelAnimation(s, r, E), L && (_ && (_ = M(_, u, r, L, d)), u = M(u, null, r, L, d)), p = this._newPolyline(u), m ? g = this._newPolygon(u, _) : g && (D.remove(g), g = this._polygon = null), h || this._initOrUpdateEndLabel(t, r, it(k)), D.setClipPath(x(this, r, !0, t));
      else {
        m && !g ? g = this._newPolygon(u, _) : g && !m && (D.remove(g), g = this._polygon = null), h || this._initOrUpdateEndLabel(t, r, it(k));
        var T = D.getClipPath();
        if (T) {
          var H = x(this, r, !1, t);
          Nt(T, {
            shape: H.shape
          }, t);
        } else
          D.setClipPath(x(this, r, !0, t));
        S && f.updateData(s, {
          isIgnore: w,
          clipShape: E,
          disableAnimation: !0,
          getSymbolPoint: function(N) {
            return [u[N * 2], u[N * 2 + 1]];
          }
        }), (!pt(this._stackedOnPoints, _) || !pt(this._points, u)) && (y ? this._doUpdateAnimation(s, _, r, o, L, b, d) : (L && (_ && (_ = M(_, u, r, L, d)), u = M(u, null, r, L, d)), p.setShape({
          points: u
        }), g && g.setShape({
          points: u,
          stackedOnPoints: _
        })));
      }
      var G = t.getModel("emphasis"), O = G.get("focus"), z = G.get("blurScope"), C = G.get("disabled");
      if (p.useStyle(nt(
        // Use color in lineStyle first
        v.getLineStyle(),
        {
          fill: "none",
          stroke: k,
          lineJoin: "bevel"
        }
      )), ot(p, t, "lineStyle"), p.style.lineWidth > 0 && t.get(["emphasis", "lineStyle", "width"]) === "bolder") {
        var I = p.getState("emphasis").style;
        I.lineWidth = +p.style.lineWidth + 1;
      }
      K(p).seriesIndex = t.seriesIndex, lt(p, O, z, C);
      var B = bt(t.get("smooth")), W = t.get("smoothMonotone");
      if (p.setShape({
        smooth: B,
        smoothMonotone: W,
        connectNulls: d
      }), g) {
        var J = s.getCalculationInfo("stackedOnSeries"), V = 0;
        g.useStyle(nt(n.getAreaStyle(), {
          fill: k,
          opacity: 0.7,
          lineJoin: "bevel",
          decal: s.getVisual("style").decal
        })), J && (V = bt(J.get("smooth"))), g.setShape({
          smooth: B,
          stackedOnSmooth: V,
          smoothMonotone: W,
          connectNulls: d
        }), ot(g, t, "areaStyle"), K(g).seriesIndex = t.seriesIndex, lt(g, O, z, C);
      }
      var R = this._changePolyState;
      s.eachItemGraphicEl(function(N) {
        N && (N.onHoverStateChange = R);
      }), this._polyline.onHoverStateChange = R, this._data = s, this._coordSys = r, this._stackedOnPoints = _, this._points = u, this._step = L, this._valueOrigin = b;
      var Z = t.get("triggerEvent"), Q = t.get("triggerLineEvent"), It = Q === !0 || Z === !0 || Z === "line", Ot = Q === !0 || Z === !0 || Z === "area";
      this.packEventData(t, p, It), g && this.packEventData(t, g, Ot);
    }, a.prototype.packEventData = function(t, e, o) {
      K(e).eventData = o ? {
        componentType: "series",
        componentSubType: "line",
        componentIndex: t.componentIndex,
        seriesIndex: t.seriesIndex,
        seriesName: t.name,
        seriesType: "line",
        // for determining this event is triggered by area or line
        selfType: e === this._polygon ? "area" : "line"
      } : null;
    }, a.prototype.highlight = function(t, e, o, r) {
      var i = t.getData(), s = st(i, r);
      if (this._changePolyState("emphasis"), !(s instanceof Array) && s != null && s >= 0) {
        var v = i.getLayout("points"), n = i.getItemGraphicEl(s);
        if (!n) {
          var u = v[s * 2], h = v[s * 2 + 1];
          if (F(u, h) || this._clipShapeForSymbol && !this._clipShapeForSymbol.contain(u, h))
            return;
          var c = t.get("zlevel") || 0, f = t.get("z") || 0;
          n = new Et(i, s), n.x = u, n.y = h, n.setZ(c, f);
          var p = n.getSymbolPath().getTextContent();
          p && (p.zlevel = c, p.z = f, p.z2 = this._polyline.z2 + 1), n.__temp = !0, i.setItemGraphicEl(s, n), n.stopSymbolAnimation(!0), this.group.add(n);
        }
        n.highlight();
      } else
        X.prototype.highlight.call(this, t, e, o, r);
    }, a.prototype.downplay = function(t, e, o, r) {
      var i = t.getData(), s = st(i, r);
      if (this._changePolyState("normal"), s != null && s >= 0) {
        var v = i.getItemGraphicEl(s);
        v && (v.__temp ? (i.setItemGraphicEl(s, null), this.group.remove(v)) : v.downplay());
      } else
        X.prototype.downplay.call(this, t, e, o, r);
    }, a.prototype._changePolyState = function(t) {
      var e = this._polygon;
      vt(this._polyline, t), e && vt(e, t);
    }, a.prototype._newPolyline = function(t) {
      var e = this._polyline;
      return e && this._lineGroup.remove(e), e = new oa({
        shape: {
          points: t
        },
        segmentIgnoreThreshold: 2,
        z2: 10
      }), this._lineGroup.add(e), this._polyline = e, e;
    }, a.prototype._newPolygon = function(t, e) {
      var o = this._polygon;
      return o && this._lineGroup.remove(o), o = new sa({
        shape: {
          points: t,
          stackedOnPoints: e
        },
        segmentIgnoreThreshold: 2
      }), this._lineGroup.add(o), this._polygon = o, o;
    }, a.prototype._initSymbolLabelAnimation = function(t, e, o) {
      var r, i, s = e.getBaseAxis(), v = s.inverse;
      e.type === "cartesian2d" ? (r = s.isHorizontal(), i = !1) : e.type === "polar" && (r = s.dim === "angle", i = !0);
      var n = t.hostModel, u = n.get("animationDuration");
      Y(u) && (u = u(null));
      var h = n.get("animationDelay") || 0, c = Y(h) ? h(null) : h;
      t.eachItemGraphicEl(function(f, p) {
        var g = f;
        if (g) {
          var D = [f.x, f.y], y = void 0, m = void 0, b = void 0;
          if (o)
            if (i) {
              var P = o, _ = e.pointToCoord(D);
              r ? (y = P.startAngle, m = P.endAngle, b = -_[1] / 180 * Math.PI) : (y = P.r0, m = P.r, b = _[0]);
            } else {
              var S = o;
              r ? (y = S.x, m = S.x + S.width, b = f.x) : (y = S.y + S.height, m = S.y, b = f.y);
            }
          var d = m === y ? 0 : (b - y) / (m - y);
          v && (d = 1 - d);
          var w = Y(h) ? h(p) : u * d + c, A = g.getSymbolPath(), L = A.getTextContent();
          g.attr({
            scaleX: 0,
            scaleY: 0
          }), g.animateTo({
            scaleX: 1,
            scaleY: 1
          }, {
            duration: 200,
            setToFinal: !0,
            delay: w
          }), L && L.animateFrom({
            style: {
              opacity: 0
            }
          }, {
            duration: 300,
            delay: w
          }), A.disableLabelAnimation = !0;
        }
      });
    }, a.prototype._initOrUpdateEndLabel = function(t, e, o) {
      var r = t.getModel("endLabel");
      if (Ct(t)) {
        var i = t.getData(), s = this._polyline, v = i.getLayout("points");
        if (!v) {
          s.removeTextContent(), this._endLabel = null;
          return;
        }
        var n = this._endLabel;
        n || (n = this._endLabel = new Ht({
          z2: 200
          // should be higher than item symbol
        }), n.ignoreClip = !0, s.setTextContent(this._endLabel), s.disableLabelAnimation = !0);
        var u = ca(v);
        u >= 0 && (zt(s, Bt(t, "endLabel"), {
          inheritColor: o,
          labelFetcher: t,
          labelDataIndex: u,
          defaultText: function(h, c, f) {
            return f != null ? Qt(i, f) : Kt(i, h);
          },
          enableTextSetter: !0
        }, ma(r, e)), s.textConfig.position = null);
      } else this._endLabel && (this._polyline.removeTextContent(), this._endLabel = null);
    }, a.prototype._endLabelOnDuring = function(t, e, o, r, i, s, v) {
      var n = this._endLabel, u = this._polyline;
      if (n) {
        t < 1 && r.originalX == null && (r.originalX = n.x, r.originalY = n.y);
        var h = o.getLayout("points"), c = o.hostModel, f = c.get("connectNulls"), p = s.get("precision"), g = s.get("distance") || 0, D = v.getBaseAxis(), y = D.isHorizontal(), m = D.inverse, b = e.shape, P = m ? y ? b.x : b.y + b.height : y ? b.x + b.width : b.y, _ = (y ? g : 0) * (m ? -1 : 1), S = (y ? 0 : -g) * (m ? -1 : 1), d = y ? "x" : "y", w = pa(h, P, d), A = w.range, L = A[1] - A[0], E = void 0;
        if (L >= 1) {
          if (L > 1 && !f) {
            var k = dt(h, A[0]);
            n.attr({
              x: k[0] + _,
              y: k[1] + S
            }), i && (E = c.getRawValue(A[0]));
          } else {
            var k = u.getPointOn(P, d);
            k && n.attr({
              x: k[0] + _,
              y: k[1] + S
            });
            var T = c.getRawValue(A[0]), H = c.getRawValue(A[1]);
            i && (E = Wt(o, p, T, H, w.t));
          }
          r.lastFrameIndex = A[0];
        } else {
          var G = t === 1 || r.lastFrameIndex > 0 ? A[0] : 0, k = dt(h, G);
          i && (E = c.getRawValue(G)), n.attr({
            x: k[0] + _,
            y: k[1] + S
          });
        }
        if (i) {
          var O = Ut(n);
          typeof O.setLabelText == "function" && O.setLabelText(E);
        }
      }
    }, a.prototype._doUpdateAnimation = function(t, e, o, r, i, s, v) {
      var n = this._polyline, u = this._polygon, h = t.hostModel, c = na(this._data, t, this._stackedOnPoints, e, this._coordSys, o, this._valueOrigin), f = c.current, p = c.stackedOnCurrent, g = c.next, D = c.stackedOnNext;
      if (i && (p = M(c.stackedOnCurrent, c.current, o, i, v), f = M(c.current, null, o, i, v), D = M(c.stackedOnNext, c.next, o, i, v), g = M(c.next, null, o, i, v)), yt(f, g) > 3e3 || u && yt(p, D) > 3e3) {
        n.stopAnimation(), n.setShape({
          points: g
        }), u && (u.stopAnimation(), u.setShape({
          points: g,
          stackedOnPoints: D
        }));
        return;
      }
      n.shape.__points = c.current, n.shape.points = f;
      var y = {
        shape: {
          points: g
        }
      };
      c.current !== f && (y.shape.__points = c.next), n.stopAnimation(), ut(n, y, h), u && (u.setShape({
        // Reuse the points with polyline.
        points: f,
        stackedOnPoints: p
      }), u.stopAnimation(), ut(u, {
        shape: {
          stackedOnPoints: D
        }
      }, h), n.shape.points !== u.shape.points && (u.shape.points = n.shape.points));
      for (var m = [], b = c.status, P = 0; P < b.length; P++) {
        var _ = b[P].cmd;
        if (_ === "=") {
          var S = t.getItemGraphicEl(b[P].idx1);
          S && m.push({
            el: S,
            ptIdx: P
            // Index of points
          });
        }
      }
      n.animators && n.animators.length && n.animators[0].during(function() {
        u && u.dirtyShape();
        for (var d = n.shape.__points, w = 0; w < m.length; w++) {
          var A = m[w].el, L = m[w].ptIdx * 2;
          A.x = d[L], A.y = d[L + 1], A.markRedraw();
        }
      });
    }, a.prototype.remove = function(t) {
      var e = this.group, o = this._data;
      this._lineGroup.removeAll(), this._symbolDraw.remove(!0), o && o.eachItemGraphicEl(function(r, i) {
        r.__temp && (e.remove(r), o.setItemGraphicEl(i, null));
      }), this._polyline = this._polygon = this._coordSys = this._points = this._stackedOnPoints = this._endLabel = this._data = null;
    }, a.type = "line", a;
  })(X)
);
function ba(l) {
  l.registerChartView(ya), l.registerSeriesModel(ea), l.registerLayout($t("line", !0)), l.registerVisual({
    seriesType: "line",
    reset: function(a) {
      var t = a.getData(), e = a.getModel("lineStyle").getLineStyle();
      e && !e.stroke && (e.stroke = t.getVisual("style").fill), t.setVisual("legendLineStyle", e);
    }
  }), l.registerProcessor(l.PRIORITY.PROCESSOR.STATISTIC, aa("line"));
}
Zt([ba]);
