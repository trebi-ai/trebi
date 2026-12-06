import { _ as R, e as _, aX as $, b0 as j, b2 as q, t as H, S as K, Y as Q, C as x, b9 as ee, Z as te, $ as ae, g as re, v as N, s as ie, k as oe, o as ne, p as le, b5 as se, aT as ve, b6 as ue, aG as ce, aJ as ge, N as L, n as pe, ar as W, a6 as fe, bc as Y, B as me } from "./extension-D_WX6s5S.js";
import { L as he, c as de, s as be, g as ye, d as Se } from "./labelGuideHelper-C8cwIjlk.js";
var P = "funnel", De = (
  /** @class */
  (function(n) {
    R(l, n);
    function l() {
      var t = n !== null && n.apply(this, arguments) || this;
      return t.type = l.type, t;
    }
    return l.prototype.init = function(t) {
      n.prototype.init.apply(this, arguments), this.legendVisualProvider = new he(_(this.getData, this), _(this.getRawData, this)), this._defaultLabelLine(t);
    }, l.prototype.getInitialData = function(t, a) {
      return de(this, {
        coordDimensions: ["value"],
        encodeDefaulter: $(j, this)
      });
    }, l.prototype._defaultLabelLine = function(t) {
      q(t, "labelLine", ["show"]);
      var a = t.labelLine, i = t.emphasis.labelLine;
      a.show = a.show && t.label.show, i.show = i.show && t.emphasis.label.show;
    }, l.prototype.getDataParams = function(t) {
      var a = this.getData(), i = n.prototype.getDataParams.call(this, t), o = a.mapDimension("value"), r = a.getSum(o);
      return i.percent = r ? +(a.get(o, t) / r * 100).toFixed(2) : 0, i.$vars.push("percent"), i;
    }, l.type = "series." + P, l.defaultOption = {
      coordinateSystemUsage: "box",
      // zlevel: 0,                  // 一级层叠
      z: 2,
      legendHoverLink: !0,
      colorBy: "data",
      left: 80,
      top: 60,
      right: 80,
      bottom: 65,
      // width: {totalWidth} - left - right,
      // height: {totalHeight} - top - bottom,
      // 默认取数据最小最大值
      // min: 0,
      // max: 100,
      minSize: "0%",
      maxSize: "100%",
      sort: "descending",
      orient: "vertical",
      gap: 0,
      funnelAlign: "center",
      label: {
        show: !0,
        position: "outer"
        // formatter: 标签文本格式器，同Tooltip.formatter，不支持异步回调
      },
      labelLine: {
        show: !0,
        length: 20,
        lineStyle: {
          // color: 各异,
          width: 1
        }
      },
      itemStyle: {
        // color: 各异,
        borderColor: H.color.neutral00,
        borderWidth: 1
      },
      emphasis: {
        label: {
          show: !0
        }
      },
      select: {
        itemStyle: {
          borderColor: H.color.primary
        }
      }
    }, l;
  })(K)
), Le = ["itemStyle", "opacity"], Pe = (
  /** @class */
  (function(n) {
    R(l, n);
    function l(t, a) {
      var i = n.call(this) || this, o = i, r = new ee(), b = new te();
      return o.setTextContent(b), i.setTextGuideLine(r), i.updateData(t, a, !0), i;
    }
    return l.prototype.updateData = function(t, a, i) {
      var o = this, r = t.hostModel, b = t.getItemModel(a), v = t.getItemLayout(a), e = b.getModel("emphasis"), s = b.get(Le);
      s = s ?? 1, i || ae(o), o.useStyle(t.getItemVisual(a, "style")), o.style.lineJoin = "round", i ? (o.setShape({
        points: v.points
      }), o.style.opacity = 0, re(o, {
        style: {
          opacity: s
        }
      }, r, a)) : N(o, {
        style: {
          opacity: s
        },
        shape: {
          points: v.points
        }
      }, r, a), ie(o, b), this._updateLabel(t, a), oe(this, e.get("focus"), e.get("blurScope"), e.get("disabled"));
    }, l.prototype._updateLabel = function(t, a) {
      var i = this, o = this.getTextGuideLine(), r = i.getTextContent(), b = t.hostModel, v = t.getItemModel(a), e = t.getItemLayout(a), s = e.label, c = t.getItemVisual(a, "style"), g = c.fill;
      ne(
        // position will not be used in setLabelStyle
        r,
        le(v),
        {
          labelFetcher: t.hostModel,
          labelDataIndex: a,
          defaultOpacity: c.opacity,
          defaultText: t.getName(a)
        },
        {
          normal: {
            align: s.textAlign,
            verticalAlign: s.verticalAlign
          }
        }
      );
      var p = v.getModel("label"), y = p.get("color"), f = y === "inherit" ? g : null;
      i.setTextConfig({
        local: !0,
        inside: !!s.inside,
        insideStroke: f,
        outsideFill: f
      });
      var u = s.linePoints;
      o.setShape({
        points: u
      }), i.textGuideLineConfig = {
        anchor: u ? new se(u[0][0], u[0][1]) : null
      }, N(r, {
        style: {
          x: s.x,
          y: s.y
        }
      }, b, a), r.attr({
        rotation: s.rotation,
        originX: s.x,
        originY: s.y,
        z2: 10
      }), be(i, ye(v), {
        // Default use item visual color
        stroke: g
      });
    }, l;
  })(ve)
), we = (
  /** @class */
  (function(n) {
    R(l, n);
    function l() {
      var t = n !== null && n.apply(this, arguments) || this;
      return t.type = P, t.ignoreLabelLineUpdate = !0, t;
    }
    return l.prototype.render = function(t, a, i) {
      var o = t.getData(), r = this._data, b = this.group;
      o.diff(r).add(function(v) {
        var e = new Pe(o, v);
        o.setItemGraphicEl(v, e), b.add(e);
      }).update(function(v, e) {
        var s = r.getItemGraphicEl(e);
        s.updateData(o, v), b.add(s), o.setItemGraphicEl(v, s);
      }).remove(function(v) {
        var e = r.getItemGraphicEl(v);
        Q(e, t, v);
      }).execute(), this._data = o;
    }, l.prototype.remove = function() {
      this.group.removeAll(), this._data = null;
    }, l.prototype.dispose = function() {
    }, l.type = P, l;
  })(x)
);
function Me(n, l) {
  for (var t = n.mapDimension("value"), a = n.mapArray(t, function(v) {
    return v;
  }), i = [], o = l === "ascending", r = 0, b = n.count(); r < b; r++)
    i[r] = r;
  return pe(l) ? i.sort(l) : l !== "none" && i.sort(function(v, e) {
    return o ? a[v] - a[e] : a[e] - a[v];
  }), i;
}
function Ie(n) {
  var l = n.hostModel, t = U(l);
  n.each(function(a) {
    var i = n.getItemModel(a), o = i.getModel("label"), r = o.get("position"), b = i.getModel("labelLine"), v = n.getItemLayout(a), e = v.points, s = r === "inner" || r === "inside" || r === "center" || r === "insideLeft" || r === "insideRight", c, g, p, y;
    if (s)
      r === "insideLeft" ? (g = (e[0][0] + e[3][0]) / 2 + 5, p = (e[0][1] + e[3][1]) / 2, c = "left") : r === "insideRight" ? (g = (e[1][0] + e[2][0]) / 2 - 5, p = (e[1][1] + e[2][1]) / 2, c = "right") : (g = (e[0][0] + e[1][0] + e[2][0] + e[3][0]) / 4, p = (e[0][1] + e[1][1] + e[2][1] + e[3][1]) / 4, c = "center"), y = [[g, p], [g, p]];
    else {
      var f = void 0, u = void 0, m = void 0, h = void 0, d = b.get("length");
      fe(r) && (!t && Y(["top", "bottom"], r) > -1 && (r = "left"), t && Y(["left", "right"], r) > -1 && (r = "bottom")), r === "left" ? (f = (e[3][0] + e[0][0]) / 2, u = (e[3][1] + e[0][1]) / 2, m = f - d, g = m - 5, c = "right") : r === "right" ? (f = (e[1][0] + e[2][0]) / 2, u = (e[1][1] + e[2][1]) / 2, m = f + d, g = m + 5, c = "left") : r === "top" ? (f = (e[3][0] + e[0][0]) / 2, u = (e[3][1] + e[0][1]) / 2, h = u - d, p = h - 5, c = "center") : r === "bottom" ? (f = (e[1][0] + e[2][0]) / 2, u = (e[1][1] + e[2][1]) / 2, h = u + d, p = h + 5, c = "center") : r === "rightTop" ? (f = t ? e[3][0] : e[1][0], u = t ? e[3][1] : e[1][1], t ? (h = u - d, p = h - 5, c = "center") : (m = f + d, g = m + 5, c = "top")) : r === "rightBottom" ? (f = e[2][0], u = e[2][1], t ? (h = u + d, p = h + 5, c = "center") : (m = f + d, g = m + 5, c = "bottom")) : r === "leftTop" ? (f = e[0][0], u = t ? e[0][1] : e[1][1], t ? (h = u - d, p = h - 5, c = "center") : (m = f - d, g = m - 5, c = "right")) : r === "leftBottom" ? (f = t ? e[1][0] : e[3][0], u = t ? e[1][1] : e[2][1], t ? (h = u + d, p = h + 5, c = "center") : (m = f - d, g = m - 5, c = "right")) : (f = (e[1][0] + e[2][0]) / 2, u = (e[1][1] + e[2][1]) / 2, t ? (h = u + d, p = h + 5, c = "center") : (m = f + d, g = m + 5, c = "left")), t ? (m = f, g = m) : (h = u, p = h), y = [[f, u], [m, h]];
    }
    v.label = {
      linePoints: y,
      x: g,
      y: p,
      verticalAlign: "middle",
      textAlign: c,
      inside: s
    };
  });
}
var Ee = ue(P, ze);
function ze(n, l) {
  n.eachSeriesByType(P, function(t) {
    var a = t.getData(), i = a.mapDimension("value"), o = t.get("sort"), r = ce(t, l), b = ge(t.getBoxLayoutParams(), r.refContainer), v = U(t), e = b.width, s = b.height, c = Me(a, o), g = b.x, p = b.y, y = v ? [L(t.get("minSize"), s), L(t.get("maxSize"), s)] : [L(t.get("minSize"), e), L(t.get("maxSize"), e)], f = a.getDataExtent(i), u = t.get("min"), m = t.get("max");
    u == null && (u = Math.min(f[0], 0)), m == null && (m = f[1]);
    var h = t.get("funnelAlign"), d = t.get("gap"), X = v ? e : s, E = (X - d * (a.count() - 1)) / a.count(), z = function(V, A) {
      if (v) {
        var J = a.get(i, V) || 0, C = W(J, [u, m], y, !0), M = void 0;
        switch (h) {
          case "top":
            M = p;
            break;
          case "center":
            M = p + (s - C) / 2;
            break;
          case "bottom":
            M = p + (s - C);
            break;
        }
        return [[A, M], [A, M + C]];
      }
      var Z = a.get(i, V) || 0, O = W(Z, [u, m], y, !0), I;
      switch (h) {
        case "left":
          I = g;
          break;
        case "center":
          I = g + (e - O) / 2;
          break;
        case "right":
          I = g + e - O;
          break;
      }
      return [[I, A], [I + O, A]];
    };
    o === "ascending" && (E = -E, d = -d, v ? g += e : p += s, c = c.reverse());
    for (var F = 0; F < c.length; F++) {
      var w = c[F], B = c[F + 1], G = a.getItemModel(w);
      if (v) {
        var S = G.get(["itemStyle", "width"]);
        S == null ? S = E : (S = L(S, e), o === "ascending" && (S = -S));
        var T = z(w, g), k = z(B, g + S);
        g += S + d, a.setItemLayout(w, {
          points: T.concat(k.slice().reverse())
        });
      } else {
        var D = G.get(["itemStyle", "height"]);
        D == null ? D = E : (D = L(D, s), o === "ascending" && (D = -D));
        var T = z(w, p), k = z(B, p + D);
        p += D + d, a.setItemLayout(w, {
          points: T.concat(k.slice().reverse())
        });
      }
    }
    Ie(a);
  });
}
function U(n) {
  return n.get("orient") === "horizontal";
}
function Fe(n) {
  n.registerChartView(we), n.registerSeriesModel(De), n.registerLayout(Ee), n.registerProcessor(Se(P));
}
me([Fe]);
