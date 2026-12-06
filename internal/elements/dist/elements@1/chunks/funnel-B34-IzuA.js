import { _ as V, e as B, a$ as $, b4 as j, b6 as q, t as G, S as K, a0 as Q, C as x, bd as ee, Z as te, a1 as ae, g as re, v as H, s as ie, k as oe, o as ne, p as le, b9 as se, aW as ue, ba as ve, aJ as ce, aM as pe, O as P, n as ge, au as W, a8 as fe, bg as U, B as me } from "./extension-BzMhdOlg.js";
import { L as de, c as he, s as be, g as ye, d as Se } from "./labelGuideHelper-DxQckbXs.js";
var w = "funnel", De = (
  /** @class */
  (function(n) {
    V(l, n);
    function l() {
      var t = n !== null && n.apply(this, arguments) || this;
      return t.type = l.type, t;
    }
    return l.prototype.init = function(t) {
      n.prototype.init.apply(this, arguments), this.legendVisualProvider = new de(B(this.getData, this), B(this.getRawData, this)), this._defaultLabelLine(t);
    }, l.prototype.getInitialData = function(t, a) {
      return he(this, {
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
    }, l.type = "series." + w, l.defaultOption = {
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
        borderColor: G.color.neutral00,
        borderWidth: 1
      },
      emphasis: {
        label: {
          show: !0
        }
      },
      select: {
        itemStyle: {
          borderColor: G.color.primary
        }
      }
    }, l;
  })(K)
), Pe = ["itemStyle", "opacity"], we = (
  /** @class */
  (function(n) {
    V(l, n);
    function l(t, a) {
      var i = n.call(this) || this, o = i, r = new ee(), b = new te();
      return o.setTextContent(b), i.setTextGuideLine(r), i.updateData(t, a, !0), i;
    }
    return l.prototype.updateData = function(t, a, i) {
      var o = this, r = t.hostModel, b = t.getItemModel(a), u = t.getItemLayout(a), e = b.getModel("emphasis"), s = b.get(Pe);
      s = s ?? 1, i || ae(o), o.useStyle(t.getItemVisual(a, "style")), o.style.lineJoin = "round", i ? (o.setShape({
        points: u.points
      }), o.style.opacity = 0, re(o, {
        style: {
          opacity: s
        }
      }, r, a)) : H(o, {
        style: {
          opacity: s
        },
        shape: {
          points: u.points
        }
      }, r, a), ie(o, b), this._updateLabel(t, a), oe(this, e.get("focus"), e.get("blurScope"), e.get("disabled"));
    }, l.prototype._updateLabel = function(t, a) {
      var i = this, o = this.getTextGuideLine(), r = i.getTextContent(), b = t.hostModel, u = t.getItemModel(a), e = t.getItemLayout(a), s = e.label, c = t.getItemVisual(a, "style"), p = c.fill;
      ne(
        // position will not be used in setLabelStyle
        r,
        le(u),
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
      var g = u.getModel("label"), y = g.get("color"), f = y === "inherit" ? p : null;
      i.setTextConfig({
        local: !0,
        inside: !!s.inside,
        insideStroke: f,
        outsideFill: f
      });
      var v = s.linePoints;
      o.setShape({
        points: v
      }), i.textGuideLineConfig = {
        anchor: v ? new se(v[0][0], v[0][1]) : null
      }, H(r, {
        style: {
          x: s.x,
          y: s.y
        }
      }, b, a), r.attr({
        rotation: s.rotation,
        originX: s.x,
        originY: s.y,
        z2: 10
      }), be(i, ye(u), {
        // Default use item visual color
        stroke: p
      });
    }, l;
  })(ue)
), Le = (
  /** @class */
  (function(n) {
    V(l, n);
    function l() {
      var t = n !== null && n.apply(this, arguments) || this;
      return t.type = w, t.ignoreLabelLineUpdate = !0, t;
    }
    return l.prototype.render = function(t, a, i) {
      var o = t.getData(), r = this._data, b = this.group;
      o.diff(r).add(function(u) {
        var e = new we(o, u);
        o.setItemGraphicEl(u, e), b.add(e);
      }).update(function(u, e) {
        var s = r.getItemGraphicEl(e);
        s.updateData(o, u), b.add(s), o.setItemGraphicEl(u, s);
      }).remove(function(u) {
        var e = r.getItemGraphicEl(u);
        Q(e, t, u);
      }).execute(), this._data = o;
    }, l.prototype.remove = function() {
      this.group.removeAll(), this._data = null;
    }, l.prototype.dispose = function() {
    }, l.type = w, l;
  })(x)
);
function Ee(n, l) {
  for (var t = n.mapDimension("value"), a = n.mapArray(t, function(u) {
    return u;
  }), i = [], o = l === "ascending", r = 0, b = n.count(); r < b; r++)
    i[r] = r;
  return ge(l) ? i.sort(l) : l !== "none" && i.sort(function(u, e) {
    return o ? a[u] - a[e] : a[e] - a[u];
  }), i;
}
function Me(n) {
  var l = n.hostModel, t = Y(l);
  n.each(function(a) {
    var i = n.getItemModel(a), o = i.getModel("label"), r = o.get("position"), b = i.getModel("labelLine"), u = n.getItemLayout(a), e = u.points, s = r === "inner" || r === "inside" || r === "center" || r === "insideLeft" || r === "insideRight", c, p, g, y;
    if (s)
      r === "insideLeft" ? (p = (e[0][0] + e[3][0]) / 2 + 5, g = (e[0][1] + e[3][1]) / 2, c = "left") : r === "insideRight" ? (p = (e[1][0] + e[2][0]) / 2 - 5, g = (e[1][1] + e[2][1]) / 2, c = "right") : (p = (e[0][0] + e[1][0] + e[2][0] + e[3][0]) / 4, g = (e[0][1] + e[1][1] + e[2][1] + e[3][1]) / 4, c = "center"), y = [[p, g], [p, g]];
    else {
      var f = void 0, v = void 0, m = void 0, d = void 0, h = b.get("length");
      fe(r) && (!t && U(["top", "bottom"], r) > -1 && (r = "left", process.env.NODE_ENV !== "production" && console.warn("Position error: Funnel chart on vertical orient dose not support top and bottom.")), t && U(["left", "right"], r) > -1 && (r = "bottom", process.env.NODE_ENV !== "production" && console.warn("Position error: Funnel chart on horizontal orient dose not support left and right."))), r === "left" ? (f = (e[3][0] + e[0][0]) / 2, v = (e[3][1] + e[0][1]) / 2, m = f - h, p = m - 5, c = "right") : r === "right" ? (f = (e[1][0] + e[2][0]) / 2, v = (e[1][1] + e[2][1]) / 2, m = f + h, p = m + 5, c = "left") : r === "top" ? (f = (e[3][0] + e[0][0]) / 2, v = (e[3][1] + e[0][1]) / 2, d = v - h, g = d - 5, c = "center") : r === "bottom" ? (f = (e[1][0] + e[2][0]) / 2, v = (e[1][1] + e[2][1]) / 2, d = v + h, g = d + 5, c = "center") : r === "rightTop" ? (f = t ? e[3][0] : e[1][0], v = t ? e[3][1] : e[1][1], t ? (d = v - h, g = d - 5, c = "center") : (m = f + h, p = m + 5, c = "top")) : r === "rightBottom" ? (f = e[2][0], v = e[2][1], t ? (d = v + h, g = d + 5, c = "center") : (m = f + h, p = m + 5, c = "bottom")) : r === "leftTop" ? (f = e[0][0], v = t ? e[0][1] : e[1][1], t ? (d = v - h, g = d - 5, c = "center") : (m = f - h, p = m - 5, c = "right")) : r === "leftBottom" ? (f = t ? e[1][0] : e[3][0], v = t ? e[1][1] : e[2][1], t ? (d = v + h, g = d + 5, c = "center") : (m = f - h, p = m - 5, c = "right")) : (f = (e[1][0] + e[2][0]) / 2, v = (e[1][1] + e[2][1]) / 2, t ? (d = v + h, g = d + 5, c = "center") : (m = f + h, p = m + 5, c = "left")), t ? (m = f, p = m) : (d = v, g = d), y = [[f, v], [m, d]];
    }
    u.label = {
      linePoints: y,
      x: p,
      y: g,
      verticalAlign: "middle",
      textAlign: c,
      inside: s
    };
  });
}
var Fe = ve(w, Ie);
function Ie(n, l) {
  n.eachSeriesByType(w, function(t) {
    var a = t.getData(), i = a.mapDimension("value"), o = t.get("sort"), r = ce(t, l), b = pe(t.getBoxLayoutParams(), r.refContainer), u = Y(t), e = b.width, s = b.height, c = Ee(a, o), p = b.x, g = b.y, y = u ? [P(t.get("minSize"), s), P(t.get("maxSize"), s)] : [P(t.get("minSize"), e), P(t.get("maxSize"), e)], f = a.getDataExtent(i), v = t.get("min"), m = t.get("max");
    v == null && (v = Math.min(f[0], 0)), m == null && (m = f[1]);
    var d = t.get("funnelAlign"), h = t.get("gap"), J = u ? e : s, F = (J - h * (a.count() - 1)) / a.count(), I = function(R, A) {
      if (u) {
        var X = a.get(i, R) || 0, O = W(X, [v, m], y, !0), E = void 0;
        switch (d) {
          case "top":
            E = g;
            break;
          case "center":
            E = g + (s - O) / 2;
            break;
          case "bottom":
            E = g + (s - O);
            break;
        }
        return [[A, E], [A, E + O]];
      }
      var Z = a.get(i, R) || 0, T = W(Z, [v, m], y, !0), M;
      switch (d) {
        case "left":
          M = p;
          break;
        case "center":
          M = p + (e - T) / 2;
          break;
        case "right":
          M = p + e - T;
          break;
      }
      return [[M, A], [M + T, A]];
    };
    o === "ascending" && (F = -F, h = -h, u ? p += e : g += s, c = c.reverse());
    for (var z = 0; z < c.length; z++) {
      var L = c[z], _ = c[z + 1], N = a.getItemModel(L);
      if (u) {
        var S = N.get(["itemStyle", "width"]);
        S == null ? S = F : (S = P(S, e), o === "ascending" && (S = -S));
        var k = I(L, p), C = I(_, p + S);
        p += S + h, a.setItemLayout(L, {
          points: k.concat(C.slice().reverse())
        });
      } else {
        var D = N.get(["itemStyle", "height"]);
        D == null ? D = F : (D = P(D, s), o === "ascending" && (D = -D));
        var k = I(L, g), C = I(_, g + D);
        g += D + h, a.setItemLayout(L, {
          points: k.concat(C.slice().reverse())
        });
      }
    }
    Me(a);
  });
}
function Y(n) {
  return n.get("orient") === "horizontal";
}
function ze(n) {
  n.registerChartView(Le), n.registerSeriesModel(De), n.registerLayout(Fe), n.registerProcessor(Se(w));
}
me([ze]);
