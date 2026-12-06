import { _ as le, e as ue, a$ as xe, b4 as Te, b5 as Ne, b6 as Ie, S as Ce, b7 as be, b8 as Oe, O as re, w as J, a9 as Ee, b9 as fe, i as ye, ba as ke, bb as Re, bc as Ge, au as Ve, a2 as Se, as as _e, a0 as Be, C as Fe, Z as Ue, a4 as H, g as ne, v as he, a1 as Ye, s as Xe, k as ze, o as He, p as Ze, bd as qe, be as $e, bf as je, B as Je } from "./extension-BzMhdOlg.js";
import { L as Ke, c as Qe, l as We, a as ea, s as aa, g as ta, d as ra } from "./labelGuideHelper-DxQckbXs.js";
import { c as na, s as ia } from "./labelLayoutHelper-Du1L9XVS.js";
import { g as K } from "./sectorHelper-DG5cbASr.js";
var _ = "pie", la = be(), Ae = (
  /** @class */
  (function(r) {
    le(n, r);
    function n() {
      var a = r !== null && r.apply(this, arguments) || this;
      return a.type = n.type, a;
    }
    return n.prototype.init = function(a) {
      r.prototype.init.apply(this, arguments), this.legendVisualProvider = new Ke(ue(this.getData, this), ue(this.getRawData, this)), this._defaultLabelLine(a);
    }, n.prototype.mergeOption = function() {
      r.prototype.mergeOption.apply(this, arguments);
    }, n.prototype.getInitialData = function() {
      return Qe(this, {
        coordDimensions: ["value"],
        encodeDefaulter: xe(Te, this)
      });
    }, n.prototype.getDataParams = function(a) {
      var t = this.getData(), l = la(t), v = l.seats;
      if (!v) {
        var e = [];
        t.each(t.mapDimension("value"), function(g) {
          e.push(g);
        }), v = l.seats = Ne(e, t.hostModel.get("percentPrecision"));
      }
      var c = r.prototype.getDataParams.call(this, a);
      return c.percent = v[a] || 0, c.$vars.push("percent"), c;
    }, n.prototype._defaultLabelLine = function(a) {
      Ie(a, "labelLine", ["show"]);
      var t = a.labelLine, l = a.emphasis.labelLine;
      t.show = t.show && a.label.show, l.show = l.show && a.emphasis.label.show;
    }, n.type = "series." + _, n.defaultOption = {
      // zlevel: 0,
      z: 2,
      legendHoverLink: !0,
      colorBy: "data",
      // 默认全局居中
      center: ["50%", "50%"],
      radius: [0, "50%"],
      // 默认顺时针
      clockwise: !0,
      startAngle: 90,
      endAngle: "auto",
      padAngle: 0,
      // 最小角度改为0
      minAngle: 0,
      // If the angle of a sector less than `minShowLabelAngle`,
      // the label will not be displayed.
      minShowLabelAngle: 0,
      // 选中时扇区偏移量
      selectedOffset: 10,
      // 选择模式，默认关闭，可选single，multiple
      // selectedMode: false,
      // 南丁格尔玫瑰图模式，'radius'（半径） | 'area'（面积）
      // roseType: null,
      percentPrecision: 2,
      // If still show when all data zero.
      stillShowZeroSum: !0,
      // cursor: null,
      coordinateSystemUsage: "box",
      left: 0,
      top: 0,
      right: 0,
      bottom: 0,
      width: null,
      height: null,
      label: {
        // color: 'inherit',
        // If rotate around circle
        rotate: 0,
        show: !0,
        overflow: "truncate",
        // 'outer', 'inside', 'center'
        position: "outer",
        // 'none', 'labelLine', 'edge'. Works only when position is 'outer'
        alignTo: "none",
        // Closest distance between label and chart edge.
        // Works only position is 'outer' and alignTo is 'edge'.
        edgeDistance: "25%",
        // Works only position is 'outer' and alignTo is not 'edge'.
        // The default `bleedMargin` is auto determined according to view rect size.
        // bleedMargin: 10,
        // Distance between text and label line.
        distanceToLabelLine: 5
        // formatter: 标签文本格式器，同 tooltip.formatter，不支持异步回调
        // 默认使用全局文本样式，详见 textStyle
        // distance: 当position为inner时有效，为label位置到圆心的距离与圆半径(环状图为内外半径和)的比例系数
      },
      // Enabled when label.normal.position is 'outer'
      labelLine: {
        show: !0,
        // 引导线两段中的第一段长度
        length: 15,
        // 引导线两段中的第二段长度
        length2: 30,
        smooth: !1,
        minTurnAngle: 90,
        maxSurfaceAngle: 90,
        lineStyle: {
          // color: 各异,
          width: 1,
          type: "solid"
        }
      },
      itemStyle: {
        borderWidth: 1,
        borderJoin: "round"
      },
      showEmptyCircle: !0,
      emptyCircleStyle: {
        color: "lightgray",
        opacity: 1
      },
      labelLayout: {
        // Hide the overlapped label.
        hideOverlap: !0
      },
      emphasis: {
        scale: !0,
        scaleSize: 5
      },
      // If use strategy to avoid label overlapping
      avoidLabelOverlap: !0,
      // Animation type. Valid values: expansion, scale
      animationType: "expansion",
      animationDuration: 1e3,
      // Animation type when update. Valid values: transition, expansion
      animationTypeUpdate: "transition",
      animationEasingUpdate: "cubicInOut",
      animationDurationUpdate: 500,
      animationEasing: "cubicInOut"
    }, n;
  })(Ce)
);
Oe({
  fullType: Ae.type,
  getCoord2: function(r) {
    return r.getShallow("center");
  }
});
var sa = Math.PI / 180;
function pe(r, n, a, t, l, v, e, c, g, p) {
  if (r.length < 2)
    return;
  function u(o) {
    for (var h = o.rB, S = h * h, b = 0; b < o.list.length; b++) {
      var m = o.list[b], T = Math.abs(m.label.y - a), M = t + m.len, w = M * M, A = Math.sqrt(Math.abs((1 - T * T / S) * w)), y = n + (A + m.len2) * l, L = y - m.label.x, I = m.targetTextWidth - L * l;
      Le(m, I, !0), m.label.x = y;
    }
  }
  function d(o) {
    for (var h = {
      list: [],
      maxY: 0
    }, S = {
      list: [],
      maxY: 0
    }, b = 0; b < o.length; b++)
      if (o[b].labelAlignTo === "none") {
        var m = o[b], T = m.label.y > a ? S : h, M = Math.abs(m.label.y - a);
        if (M >= T.maxY) {
          var w = m.label.x - n - m.len2 * l, A = t + m.len, y = Math.abs(w) < A ? Math.sqrt(M * M / (1 - w * w / A / A)) : A;
          T.rB = y, T.maxY = M;
        }
        T.list.push(m);
      }
    u(h), u(S);
  }
  for (var f = r.length, i = 0; i < f; i++)
    if (r[i].position === "outer" && r[i].labelAlignTo === "labelLine") {
      var s = r[i].label.x - p;
      r[i].linePoints[1][0] += s, r[i].label.x = p;
    }
  ia(r, 1, g, g + e) && d(r);
}
function oa(r, n, a, t, l, v, e, c) {
  for (var g = [], p = [], u = Number.MAX_VALUE, d = -Number.MAX_VALUE, f = 0; f < r.length; f++) {
    var i = r[f].label;
    ie(r[f]) || (i.x < n ? (u = Math.min(u, i.x), g.push(r[f])) : (d = Math.max(d, i.x), p.push(r[f])));
  }
  for (var f = 0; f < r.length; f++) {
    var s = r[f];
    if (!ie(s) && s.linePoints) {
      if (s.labelStyleWidth != null)
        continue;
      var i = s.label, o = s.linePoints, h = void 0;
      s.labelAlignTo === "edge" ? i.x < n ? h = o[2][0] - s.labelDistance - e - s.edgeDistance : h = e + l - s.edgeDistance - o[2][0] - s.labelDistance : s.labelAlignTo === "labelLine" ? i.x < n ? h = u - e - s.bleedMargin : h = e + l - d - s.bleedMargin : i.x < n ? h = i.x - e - s.bleedMargin : h = e + l - i.x - s.bleedMargin, s.targetTextWidth = h, Le(s, h, !1);
    }
  }
  pe(p, n, a, t, 1, l, v, e, c, d), pe(g, n, a, t, -1, l, v, e, c, u);
  for (var f = 0; f < r.length; f++) {
    var s = r[f];
    if (!ie(s) && s.linePoints) {
      var i = s.label, o = s.linePoints, S = s.labelAlignTo === "edge", b = i.style.padding, m = b ? b[1] + b[3] : 0, T = i.style.backgroundColor ? 0 : m, M = s.rect.width + T, w = o[1][0] - o[2][0];
      S ? i.x < n ? o[2][0] = e + s.edgeDistance + M + s.labelDistance : o[2][0] = e + l - s.edgeDistance - M - s.labelDistance : (i.x < n ? o[2][0] = i.x + s.labelDistance : o[2][0] = i.x - s.labelDistance, o[1][0] = o[2][0] + w), o[1][1] = o[2][1] = i.y;
    }
  }
}
function Le(r, n, a) {
  if (r.labelStyleWidth == null) {
    var t = r.label, l = t.style, v = r.rect, e = l.backgroundColor, c = l.padding, g = c ? c[1] + c[3] : 0, p = l.overflow, u = v.width + (e ? 0 : g);
    if (n < u || a) {
      if (p && p.match("break")) {
        t.setStyle("backgroundColor", null), t.setStyle("width", n - g);
        var d = t.getBoundingRect();
        t.setStyle("width", Math.ceil(d.width)), t.setStyle("backgroundColor", e);
      } else {
        var f = n - g, i = n < u ? f : (
          // Current available width is enough, but the text may have
          // already been wrapped with a smaller available width.
          a ? f > r.unconstrainedWidth ? null : f : null
        );
        t.setStyle("width", i);
      }
      De(v, t);
    }
  }
}
function De(r, n) {
  de.rect = r, na(de, n, ga);
}
var ga = {
  minMarginForce: [null, 0, null, 0],
  marginDefault: [1, 0, 1, 0]
}, de = {};
function ie(r) {
  return r.position === "center";
}
function va(r) {
  var n = r.getData(), a = [], t, l, v = !1, e = (r.get("minShowLabelAngle") || 0) * sa, c = n.getLayout("viewRect"), g = n.getLayout("r"), p = c.width, u = c.x, d = c.y, f = c.height;
  function i(w) {
    w.ignore = !0;
  }
  function s(w) {
    if (!w.ignore)
      return !0;
    for (var A in w.states)
      if (w.states[A].ignore === !1)
        return !0;
    return !1;
  }
  n.each(function(w) {
    var A = n.getItemGraphicEl(w), y = A.shape, L = A.getTextContent(), I = A.getTextGuideLine(), B = n.getItemModel(w), R = B.getModel("label"), G = R.get("position") || B.get(["emphasis", "label", "position"]), C = R.get("distanceToLabelLine"), V = R.get("alignTo"), N = re(R.get("edgeDistance"), p), O = R.get("bleedMargin");
    O == null && (O = Math.min(p, f) > 200 ? 10 : 2);
    var D = B.getModel("labelLine"), P = D.get("length");
    P = re(P, p);
    var x = D.get("length2");
    if (x = re(x, p), Math.abs(y.endAngle - y.startAngle) < e) {
      J(L.states, i), L.ignore = !0, I && (J(I.states, i), I.ignore = !0);
      return;
    }
    if (s(L)) {
      var E = (y.startAngle + y.endAngle) / 2, k = Math.cos(E), F = Math.sin(E), Z, $, se, j;
      t = y.cx, l = y.cy;
      var Y = G === "inside" || G === "inner";
      if (G === "center")
        Z = y.cx, $ = y.cy, j = "center";
      else {
        var W = (Y ? (y.r + y.r0) / 2 * k : y.r * k) + t, ee = (Y ? (y.r + y.r0) / 2 * F : y.r * F) + l;
        if (Z = W + k * 3, $ = ee + F * 3, !Y) {
          var oe = W + k * (P + g - y.r), ge = ee + F * (P + g - y.r), ve = oe + (k < 0 ? -1 : 1) * x, ce = ge;
          V === "edge" ? Z = k < 0 ? u + N : u + p - N : Z = ve + (k < 0 ? -C : C), $ = ce, se = [[W, ee], [oe, ge], [ve, ce]];
        }
        j = Y ? "center" : V === "edge" ? k > 0 ? "right" : "left" : k > 0 ? "left" : "right";
      }
      var q = Math.PI, X = 0, U = R.get("rotate");
      if (ye(U))
        X = U * (q / 180);
      else if (G === "center")
        X = 0;
      else if (U === "radial" || U === !0) {
        var we = k < 0 ? -E + q : -E;
        X = we;
      } else if (U === "tangential" || U === "tangential-noflip" && G !== "outside" && G !== "outer") {
        var z = Math.atan2(k, F);
        z < 0 && (z = q * 2 + z);
        var Pe = F > 0;
        Pe && U !== "tangential-noflip" && (z = q + z), X = z - q;
      }
      if (v = !!X, L.x = Z, L.y = $, L.rotation = X, L.setStyle({
        verticalAlign: "middle"
      }), Y) {
        L.setStyle({
          align: j
        });
        var te = L.states.select;
        te && (te.x += L.x, te.y += L.y);
      } else {
        var ae = new Ee(0, 0, 0, 0);
        De(ae, L), a.push({
          label: L,
          labelLine: I,
          position: G,
          len: P,
          len2: x,
          minTurnAngle: D.get("minTurnAngle"),
          maxSurfaceAngle: D.get("maxSurfaceAngle"),
          surfaceNormal: new fe(k, F),
          linePoints: se,
          textAlign: j,
          labelDistance: C,
          labelAlignTo: V,
          edgeDistance: N,
          bleedMargin: O,
          rect: ae,
          unconstrainedWidth: ae.width,
          labelStyleWidth: L.style.width
        });
      }
      A.setTextConfig({
        inside: Y
      });
    }
  }), !v && r.get("avoidLabelOverlap") && oa(a, t, l, g, p, f, u, d);
  for (var o = 0; o < a.length; o++) {
    var h = a[o], S = h.label, b = h.labelLine, m = isNaN(S.x) || isNaN(S.y);
    if (S) {
      S.setStyle({
        align: h.textAlign
      }), m && (J(S.states, i), S.ignore = !0);
      var T = S.states.select;
      T && (T.x += S.x, T.y += S.y);
    }
    if (b) {
      var M = h.linePoints;
      m || !M ? (J(b.states, i), b.ignore = !0) : (We(M, h.minTurnAngle), ea(M, h.surfaceNormal, h.maxSurfaceAngle), b.setShape({
        points: M
      }), S.__hostTarget.textGuideLineConfig = {
        anchor: new fe(M[0][0], M[0][1])
      });
    }
  }
}
var me = Math.PI * 2, Q = Math.PI / 180, ca = ke(_, ua);
function ua(r, n) {
  r.eachSeriesByType(_, function(a) {
    var t = a.getData(), l = t.mapDimension("value"), v = Re(a, n), e = v.cx, c = v.cy, g = v.r, p = v.r0, u = v.viewRect, d = -a.get("startAngle") * Q, f = a.get("endAngle"), i = a.get("padAngle") * Q;
    f = f === "auto" ? d - me : -f * Q;
    var s = a.get("minAngle") * Q, o = s + i, h = 0;
    t.each(l, function(N) {
      !isNaN(N) && h++;
    });
    var S = t.getSum(l), b = Math.PI / (S || h) * 2, m = a.get("clockwise"), T = a.get("roseType"), M = a.get("stillShowZeroSum"), w = t.getDataExtent(l);
    w[0] = 0;
    var A = m ? 1 : -1, y = [d, f], L = A * i / 2;
    Ge(y, !m), d = y[0], f = y[1];
    var I = Me(a);
    I.startAngle = d, I.endAngle = f, I.clockwise = m, I.cx = e, I.cy = c, I.r = g, I.r0 = p;
    var B = Math.abs(f - d), R = B, G = 0, C = d;
    if (t.setLayout({
      viewRect: u,
      r: g
    }), t.each(l, function(N, O) {
      var D;
      if (isNaN(N)) {
        t.setItemLayout(O, {
          angle: NaN,
          startAngle: NaN,
          endAngle: NaN,
          clockwise: m,
          cx: e,
          cy: c,
          r0: p,
          r: T ? NaN : g
        });
        return;
      }
      T !== "area" ? D = S === 0 && M ? b : N * b : D = B / h, D < o ? (D = o, R -= o) : G += N;
      var P = C + A * D, x = 0, E = 0;
      i > D ? (x = C + A * D / 2, E = x) : (x = C + L, E = P - L), t.setItemLayout(O, {
        angle: D,
        startAngle: x,
        endAngle: E,
        clockwise: m,
        cx: e,
        cy: c,
        r0: p,
        r: T ? Ve(N, w, [p, g]) : g
      }), C = P;
    }), R < me && h)
      if (R <= 1e-3) {
        var V = B / h;
        t.each(l, function(N, O) {
          if (!isNaN(N)) {
            var D = t.getItemLayout(O);
            D.angle = V;
            var P = 0, x = 0;
            V < i ? (P = d + A * (O + 1 / 2) * V, x = P) : (P = d + A * O * V + L, x = d + A * (O + 1) * V - L), D.startAngle = P, D.endAngle = x;
          }
        });
      } else
        b = R / G, C = d, t.each(l, function(N, O) {
          if (!isNaN(N)) {
            var D = t.getItemLayout(O), P = D.angle === o ? o : N * b, x = 0, E = 0;
            P < i ? (x = C + A * P / 2, E = x) : (x = C + L, E = C + A * P - L), D.startAngle = x, D.endAngle = E, C += A * P;
          }
        });
  });
}
var Me = be(), fa = (
  /** @class */
  (function(r) {
    le(n, r);
    function n(a, t, l) {
      var v = r.call(this) || this;
      v.z2 = 2;
      var e = new Ue();
      return v.setTextContent(e), v.updateData(a, t, l, !0), v;
    }
    return n.prototype.updateData = function(a, t, l, v) {
      var e = this, c = a.hostModel, g = a.getItemModel(t), p = g.getModel("emphasis"), u = a.getItemLayout(t), d = H(K(g.getModel("itemStyle"), u, !0), u);
      if (isNaN(d.startAngle)) {
        e.setShape(d);
        return;
      }
      if (v) {
        e.setShape(d);
        var f = c.getShallow("animationType");
        c.ecModel.ssr ? (ne(e, {
          scaleX: 0,
          scaleY: 0
        }, c, {
          dataIndex: t,
          isFrom: !0
        }), e.originX = d.cx, e.originY = d.cy) : f === "scale" ? (e.shape.r = u.r0, ne(e, {
          shape: {
            r: u.r
          }
        }, c, t)) : l != null ? (e.setShape({
          startAngle: l,
          endAngle: l
        }), ne(e, {
          shape: {
            startAngle: u.startAngle,
            endAngle: u.endAngle
          }
        }, c, t)) : (e.shape.endAngle = u.startAngle, he(e, {
          shape: {
            endAngle: u.endAngle
          }
        }, c, t));
      } else
        Ye(e), he(e, {
          shape: d
        }, c, t);
      e.useStyle(a.getItemVisual(t, "style")), Xe(e, g);
      var i = (u.startAngle + u.endAngle) / 2, s = c.get("selectedOffset"), o = Math.cos(i) * s, h = Math.sin(i) * s, S = g.getShallow("cursor");
      S && e.attr("cursor", S), this._updateLabel(c, a, t), e.ensureState("emphasis").shape = H({
        r: u.r + (p.get("scale") && p.get("scaleSize") || 0)
      }, K(p.getModel("itemStyle"), u)), H(e.ensureState("select"), {
        x: o,
        y: h,
        shape: K(g.getModel(["select", "itemStyle"]), u)
      }), H(e.ensureState("blur"), {
        shape: K(g.getModel(["blur", "itemStyle"]), u)
      });
      var b = e.getTextGuideLine(), m = e.getTextContent();
      b && H(b.ensureState("select"), {
        x: o,
        y: h
      }), H(m.ensureState("select"), {
        x: o,
        y: h
      }), ze(this, p.get("focus"), p.get("blurScope"), p.get("disabled"));
    }, n.prototype._updateLabel = function(a, t, l) {
      var v = this, e = t.getItemModel(l), c = e.getModel("labelLine"), g = t.getItemVisual(l, "style"), p = g && g.fill, u = g && g.opacity;
      He(v, Ze(e), {
        labelFetcher: t.hostModel,
        labelDataIndex: l,
        inheritColor: p,
        defaultOpacity: u,
        defaultText: a.getFormattedLabel(l, "normal") || t.getName(l)
      });
      var d = v.getTextContent();
      v.setTextConfig({
        // reset position, rotation
        position: null,
        rotation: null
      }), d.attr({
        z2: 10
      });
      var f = e.get(["label", "position"]);
      if (f !== "outside" && f !== "outer")
        v.removeTextGuideLine();
      else {
        var i = this.getTextGuideLine();
        i || (i = new qe(), this.setTextGuideLine(i)), aa(this, ta(e), {
          stroke: p,
          opacity: $e(c.get(["lineStyle", "opacity"]), u, 1)
        });
      }
    }, n;
  })(Se)
), ha = (
  /** @class */
  (function(r) {
    le(n, r);
    function n() {
      var a = r !== null && r.apply(this, arguments) || this;
      return a.type = _, a.ignoreLabelLineUpdate = !0, a;
    }
    return n.prototype.render = function(a, t, l, v) {
      var e = a.getData(), c = this._data, g = this.group, p;
      if (!c && e.count() > 0) {
        for (var u = e.getItemLayout(0), d = 1; isNaN(u && u.startAngle) && d < e.count(); ++d)
          u = e.getItemLayout(d);
        u && (p = u.startAngle);
      }
      if (this._emptyCircleSector && g.remove(this._emptyCircleSector), e.count() === 0 && a.get("showEmptyCircle")) {
        var f = Me(a), i = new Se({
          shape: _e(f)
        });
        i.useStyle(a.getModel("emptyCircleStyle").getItemStyle()), this._emptyCircleSector = i, g.add(i);
      }
      e.diff(c).add(function(s) {
        var o = new fa(e, s, p);
        e.setItemGraphicEl(s, o), g.add(o);
      }).update(function(s, o) {
        var h = c.getItemGraphicEl(o);
        h.updateData(e, s, p), h.off("click"), g.add(h), e.setItemGraphicEl(s, h);
      }).remove(function(s) {
        var o = c.getItemGraphicEl(s);
        Be(o, a, s);
      }).execute(), va(a), a.get("animationTypeUpdate") !== "expansion" && (this._data = e);
    }, n.prototype.dispose = function() {
    }, n.prototype.containPoint = function(a, t) {
      var l = t.getData(), v = l.getItemLayout(0);
      if (v) {
        var e = a[0] - v.cx, c = a[1] - v.cy, g = Math.sqrt(e * e + c * c);
        return g <= v.r && g >= v.r0;
      }
    }, n.type = _, n;
  })(Fe)
);
function pa(r) {
  return {
    seriesType: r,
    reset: function(n, a) {
      var t = n.getData();
      t.filterSelf(function(l) {
        var v = t.mapDimension("value"), e = t.get(v, l);
        return !(ye(e) && !isNaN(e) && e < 0);
      });
    }
  };
}
function da(r) {
  r.registerChartView(ha), r.registerSeriesModel(Ae), je(_, r.registerAction), r.registerLayout(ca), r.registerProcessor(ra(_)), r.registerProcessor(pa(_));
}
Je([da]);
