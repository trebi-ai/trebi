import { _ as v, t as _, S as D, G as w, a7 as C, b as I, c as b, j as x, a4 as L, C as P, B as g } from "./extension-D_WX6s5S.js";
import { c as A } from "./createSeriesData-BKqGgsHs.js";
import { p as m, S as z } from "./points-CbKlRiE9.js";
import { f as R } from "./createClipPathFromCoordSys-ykKZmHbK.js";
import { i as T } from "./installSimple-Ba51iKHG.js";
var M = (
  /** @class */
  (function(n) {
    v(e, n);
    function e() {
      var t = n !== null && n.apply(this, arguments) || this;
      return t.type = e.type, t.hasSymbolVisual = !0, t;
    }
    return e.prototype.getInitialData = function(t, r) {
      return A(null, this, {
        useEncodeDefaulter: !0
      });
    }, e.prototype.getProgressive = function() {
      var t = this.option.progressive;
      return t ?? (this.option.large ? 5e3 : this.get("progressive"));
    }, e.prototype.getProgressiveThreshold = function() {
      var t = this.option.progressiveThreshold;
      return t ?? (this.option.large ? 1e4 : this.get("progressiveThreshold"));
    }, e.prototype.brushSelector = function(t, r, a) {
      return a.point(r.getItemLayout(t));
    }, e.prototype.getZLevelKey = function() {
      return this.getData().count() > this.getProgressiveThreshold() ? this.id : "";
    }, e.type = "series.scatter", e.dependencies = ["grid", "polar", "geo", "singleAxis", "calendar", "matrix"], e.defaultOption = {
      coordinateSystem: "cartesian2d",
      // zlevel: 0,
      z: 2,
      legendHoverLink: !0,
      symbolSize: 10,
      // symbolRotate: null,
      large: !1,
      // Available when large is true
      largeThreshold: 2e3,
      // cursor: null,
      itemStyle: {
        opacity: 0.8
      },
      emphasis: {
        scale: !0
      },
      clip: !0,
      select: {
        itemStyle: {
          borderColor: _.color.primary
        }
      },
      universalTransition: {
        divideShape: "clone"
      }
      // progressive: null
    }, e;
  })(D)
), S = 4, B = (
  /** @class */
  /* @__PURE__ */ (function() {
    function n() {
    }
    return n;
  })()
), N = (
  /** @class */
  (function(n) {
    v(e, n);
    function e(t) {
      var r = n.call(this, t) || this;
      return r._off = 0, r.hoverDataIdx = -1, r;
    }
    return e.prototype.getDefaultShape = function() {
      return new B();
    }, e.prototype.reset = function() {
      this.notClear = !1, this._off = 0;
    }, e.prototype.beforeBrush = function(t) {
      t && !t.contentRetained && this.reset();
    }, e.prototype.buildPath = function(t, r) {
      var a = r.points, o = r.size, i = this.symbolProxy, s = i.shape, h = t.getContext ? t.getContext() : t, p = h && o[0] < S, u = this.softClipShape, l;
      if (p) {
        this._ctx = h;
        return;
      }
      for (this._ctx = null, l = this._off; l < a.length; ) {
        var c = a[l++], f = a[l++];
        isNaN(c) || isNaN(f) || u && !u.contain(c, f) || (s.x = c - o[0] / 2, s.y = f - o[1] / 2, s.width = o[0], s.height = o[1], i.buildPath(t, s, !0));
      }
      this.incremental && (this._off = l, this.notClear = !0);
    }, e.prototype.afterBrush = function() {
      var t = this.shape, r = t.points, a = t.size, o = this._ctx, i = this.softClipShape, s;
      if (o) {
        for (s = this._off; s < r.length; ) {
          var h = r[s++], p = r[s++];
          isNaN(h) || isNaN(p) || i && !i.contain(h, p) || o.fillRect(h - a[0] / 2, p - a[1] / 2, a[0], a[1]);
        }
        this.incremental && (this._off = s, this.notClear = !0);
      }
    }, e.prototype.findDataIndex = function(t, r) {
      for (var a = this.shape, o = a.points, i = a.size, s = Math.max(i[0], 4), h = Math.max(i[1], 4), p = o.length / 2 - 1; p >= 0; p--) {
        var u = p * 2, l = o[u] - s / 2, c = o[u + 1] - h / 2;
        if (t >= l && r >= c && t <= l + s && r <= c + h)
          return p;
      }
      return -1;
    }, e.prototype.contain = function(t, r) {
      var a = this.transformCoordToLocal(t, r), o = this.getBoundingRect();
      if (t = a[0], r = a[1], o.contain(t, r)) {
        var i = this.hoverDataIdx = this.findDataIndex(t, r);
        return i >= 0;
      }
      return this.hoverDataIdx = -1, !1;
    }, e.prototype.getBoundingRect = function() {
      var t = this._rect;
      if (!t) {
        for (var r = this.shape, a = r.points, o = r.size, i = o[0], s = o[1], h = 1 / 0, p = 1 / 0, u = -1 / 0, l = -1 / 0, c = 0; c < a.length; ) {
          var f = a[c++], y = a[c++];
          h = Math.min(f, h), u = Math.max(f, u), p = Math.min(y, p), l = Math.max(y, l);
        }
        t = this._rect = new C(h - i / 2, p - s / 2, u - h + i, l - p + s);
      }
      return t;
    }, e;
  })(I)
), V = (
  /** @class */
  (function() {
    function n() {
      this.group = new w();
    }
    return n.prototype.updateData = function(e, t) {
      this._clear(), this._data = e;
      var r = this._create();
      r.setShape({
        points: e.getLayout("points")
      }), this._setCommon(r, e, t);
    }, n.prototype.updateLayout = function(e) {
      var t = this._data;
      if (t) {
        var r = t.getLayout("points");
        this.group.eachChild(function(a) {
          if (a.startIndex != null) {
            var o = (a.endIndex - a.startIndex) * 2, i = a.startIndex * 4 * 2;
            r = new Float32Array(r.buffer, i, o);
          }
          a.setShape("points", r), a.reset(), a.stopAnimation();
        });
      }
    }, n.prototype.incrementalPrepareUpdate = function(e) {
      this._clear();
    }, n.prototype.incrementalUpdate = function(e, t, r, a) {
      var o = this._newAdded[0], i = t.getLayout("points"), s = o && o.shape.points;
      if (s && s.length < 2e4) {
        var h = s.length, p = new Float32Array(h + i.length);
        p.set(s), p.set(i, h), o.endIndex = e.end, o.setShape({
          points: p
        });
      } else {
        this._newAdded = [];
        var u = this._create();
        u.startIndex = e.start, u.endIndex = e.end, u.incremental = r, u.setShape({
          points: i
        }), this._setCommon(u, t, a);
      }
    }, n.prototype.eachRendered = function(e) {
      this._newAdded[0] && e(this._newAdded[0]);
    }, n.prototype._create = function() {
      var e = new N({
        cursor: "default"
      });
      return e.ignoreCoarsePointer = !0, this.group.add(e), this._newAdded.push(e), e;
    }, n.prototype._setCommon = function(e, t, r) {
      var a = t.hostModel;
      r = r || {};
      var o = t.getVisual("symbolSize");
      e.setShape("size", o instanceof Array ? o : [o, o]), e.softClipShape = r.clipShape || null, e.symbolProxy = b(t.getVisual("symbol"), 0, 0, 0, 0), e.setColor = e.symbolProxy.setColor;
      var i = e.shape.size[0] < S;
      e.useStyle(
        // Draw shadow when doing fillRect is extremely slow.
        a.getModel("itemStyle").getItemStyle(i ? ["color", "shadowBlur", "shadowColor"] : ["color"])
      );
      var s = t.getVisual("style"), h = s && s.fill;
      h && e.setColor(h);
      var p = x(e);
      p.seriesIndex = a.seriesIndex, e.on("mousemove", function(u) {
        p.dataIndex = null;
        var l = e.hoverDataIdx;
        l >= 0 && (p.dataIndex = l + (e.startIndex || 0));
      });
    }, n.prototype.remove = function() {
      this._clear();
    }, n.prototype._clear = function() {
      this._newAdded = [], this.group.removeAll();
    }, n;
  })()
), O = (
  /** @class */
  (function(n) {
    v(e, n);
    function e() {
      var t = n !== null && n.apply(this, arguments) || this;
      return t.type = e.type, t;
    }
    return e.prototype.render = function(t, r, a) {
      var o = t.getData(), i = this._updateSymbolDraw(o, t);
      i.updateData(o, d(t)), this._finished = !0;
    }, e.prototype.incrementalPrepareRender = function(t, r, a) {
      var o = t.getData(), i = this._updateSymbolDraw(o, t);
      i.incrementalPrepareUpdate(o), this._finished = !1;
    }, e.prototype.incrementalRender = function(t, r, a) {
      this._symbolDraw.incrementalUpdate(t, r.getData(), L(r), d(r)), this._finished = t.end === r.getData().count();
    }, e.prototype.updateTransform = function(t, r, a) {
      var o = t.getData();
      if (this.group.dirty(), this._finished) {
        var i = m("").reset(t, r, a);
        i.progress && i.progress({
          start: 0,
          end: o.count(),
          count: o.count()
        }, o), this._symbolDraw.updateLayout(d(t));
      } else
        return {
          update: !0
        };
    }, e.prototype.eachRendered = function(t) {
      this._symbolDraw && this._symbolDraw.eachRendered(t);
    }, e.prototype._updateSymbolDraw = function(t, r) {
      var a = this._symbolDraw, o = r.pipelineContext, i = o.large;
      return (!a || i !== this._isLargeDraw) && (a && a.remove(), a = this._symbolDraw = i ? new V() : new z(), this._isLargeDraw = i, this.group.removeAll()), this.group.add(a.group), a;
    }, e.prototype.remove = function(t, r) {
      this._symbolDraw && this._symbolDraw.remove(!0), this._symbolDraw = null;
    }, e.prototype.dispose = function() {
    }, e.type = "scatter", e;
  })(P)
);
function d(n) {
  return {
    // TODO
    // If this parameter should be a shape or a bounding volume
    // shape will be more general.
    // But bounding volume like bounding rect will be much faster in the contain calculation
    clipShape: R(n)
  };
}
function U(n) {
  g(T), n.registerSeriesModel(M), n.registerChartView(O), n.registerLayout(m("scatter"));
}
g([U]);
