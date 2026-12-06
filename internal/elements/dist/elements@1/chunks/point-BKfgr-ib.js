import { _ as v, t as _, S as D, G as w, a9 as C, b as I, aa as b, c as x, j as L, a6 as A, C as P, B as y } from "./extension-BzMhdOlg.js";
import { c as R } from "./createSeriesData-CkZaOLeW.js";
import { p as m, S as z } from "./points-D2yrYdxc.js";
import { f as T } from "./createClipPathFromCoordSys-C6-pA0ry.js";
import { i as M } from "./installSimple-BbXOD7Pu.js";
var N = (
  /** @class */
  (function(i) {
    v(e, i);
    function e() {
      var t = i !== null && i.apply(this, arguments) || this;
      return t.type = e.type, t.hasSymbolVisual = !0, t;
    }
    return e.prototype.getInitialData = function(t, r) {
      return R(null, this, {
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
    function i() {
    }
    return i;
  })()
), V = (
  /** @class */
  (function(i) {
    v(e, i);
    function e(t) {
      var r = i.call(this, t) || this;
      return r._off = 0, r.hoverDataIdx = -1, r;
    }
    return e.prototype.getDefaultShape = function() {
      return new B();
    }, e.prototype.reset = function() {
      this.notClear = !1, this._off = 0;
    }, e.prototype.beforeBrush = function(t) {
      t && !t.contentRetained && this.reset();
    }, e.prototype.buildPath = function(t, r) {
      var a = r.points, o = r.size, n = this.symbolProxy, s = n.shape, h = t.getContext ? t.getContext() : t, p = h && o[0] < S, u = this.softClipShape, l;
      if (p) {
        this._ctx = h;
        return;
      }
      for (this._ctx = null, l = this._off; l < a.length; ) {
        var c = a[l++], f = a[l++];
        isNaN(c) || isNaN(f) || u && !u.contain(c, f) || (s.x = c - o[0] / 2, s.y = f - o[1] / 2, s.width = o[0], s.height = o[1], n.buildPath(t, s, !0));
      }
      this.incremental && (this._off = l, this.notClear = !0);
    }, e.prototype.afterBrush = function() {
      var t = this.shape, r = t.points, a = t.size, o = this._ctx, n = this.softClipShape, s;
      if (o) {
        for (s = this._off; s < r.length; ) {
          var h = r[s++], p = r[s++];
          isNaN(h) || isNaN(p) || n && !n.contain(h, p) || o.fillRect(h - a[0] / 2, p - a[1] / 2, a[0], a[1]);
        }
        this.incremental && (this._off = s, this.notClear = !0);
      }
    }, e.prototype.findDataIndex = function(t, r) {
      for (var a = this.shape, o = a.points, n = a.size, s = Math.max(n[0], 4), h = Math.max(n[1], 4), p = o.length / 2 - 1; p >= 0; p--) {
        var u = p * 2, l = o[u] - s / 2, c = o[u + 1] - h / 2;
        if (t >= l && r >= c && t <= l + s && r <= c + h)
          return p;
      }
      return -1;
    }, e.prototype.contain = function(t, r) {
      var a = this.transformCoordToLocal(t, r), o = this.getBoundingRect();
      if (t = a[0], r = a[1], o.contain(t, r)) {
        var n = this.hoverDataIdx = this.findDataIndex(t, r);
        return n >= 0;
      }
      return this.hoverDataIdx = -1, !1;
    }, e.prototype.getBoundingRect = function() {
      var t = this._rect;
      if (!t) {
        for (var r = this.shape, a = r.points, o = r.size, n = o[0], s = o[1], h = 1 / 0, p = 1 / 0, u = -1 / 0, l = -1 / 0, c = 0; c < a.length; ) {
          var f = a[c++], g = a[c++];
          h = Math.min(f, h), u = Math.max(f, u), p = Math.min(g, p), l = Math.max(g, l);
        }
        t = this._rect = new C(h - n / 2, p - s / 2, u - h + n, l - p + s);
      }
      return t;
    }, e;
  })(I)
), O = (
  /** @class */
  (function() {
    function i() {
      this.group = new w();
    }
    return i.prototype.updateData = function(e, t) {
      this._clear(), this._data = e;
      var r = this._create();
      r.setShape({
        points: e.getLayout("points")
      }), this._setCommon(r, e, t);
    }, i.prototype.updateLayout = function(e) {
      var t = this._data;
      if (t) {
        var r = t.getLayout("points");
        this.group.eachChild(function(a) {
          if (a.startIndex != null) {
            var o = (a.endIndex - a.startIndex) * 2, n = a.startIndex * 4 * 2;
            r = new Float32Array(r.buffer, n, o);
          }
          a.setShape("points", r), a.reset(), a.stopAnimation();
        });
      }
    }, i.prototype.incrementalPrepareUpdate = function(e) {
      this._clear();
    }, i.prototype.incrementalUpdate = function(e, t, r, a) {
      var o = this._newAdded[0], n = t.getLayout("points"), s = o && o.shape.points;
      if (process.env.NODE_ENV !== "production" && b(t.getLayout("pointsRange"), e), s && s.length < 2e4) {
        var h = s.length, p = new Float32Array(h + n.length);
        p.set(s), p.set(n, h), o.endIndex = e.end, o.setShape({
          points: p
        });
      } else {
        this._newAdded = [];
        var u = this._create();
        u.startIndex = e.start, u.endIndex = e.end, u.incremental = r, u.setShape({
          points: n
        }), this._setCommon(u, t, a);
      }
    }, i.prototype.eachRendered = function(e) {
      this._newAdded[0] && e(this._newAdded[0]);
    }, i.prototype._create = function() {
      var e = new V({
        cursor: "default"
      });
      return e.ignoreCoarsePointer = !0, this.group.add(e), this._newAdded.push(e), e;
    }, i.prototype._setCommon = function(e, t, r) {
      var a = t.hostModel;
      r = r || {};
      var o = t.getVisual("symbolSize");
      e.setShape("size", o instanceof Array ? o : [o, o]), e.softClipShape = r.clipShape || null, e.symbolProxy = x(t.getVisual("symbol"), 0, 0, 0, 0), e.setColor = e.symbolProxy.setColor;
      var n = e.shape.size[0] < S;
      e.useStyle(
        // Draw shadow when doing fillRect is extremely slow.
        a.getModel("itemStyle").getItemStyle(n ? ["color", "shadowBlur", "shadowColor"] : ["color"])
      );
      var s = t.getVisual("style"), h = s && s.fill;
      h && e.setColor(h);
      var p = L(e);
      p.seriesIndex = a.seriesIndex, e.on("mousemove", function(u) {
        p.dataIndex = null;
        var l = e.hoverDataIdx;
        l >= 0 && (p.dataIndex = l + (e.startIndex || 0));
      });
    }, i.prototype.remove = function() {
      this._clear();
    }, i.prototype._clear = function() {
      this._newAdded = [], this.group.removeAll();
    }, i;
  })()
), U = (
  /** @class */
  (function(i) {
    v(e, i);
    function e() {
      var t = i !== null && i.apply(this, arguments) || this;
      return t.type = e.type, t;
    }
    return e.prototype.render = function(t, r, a) {
      var o = t.getData(), n = this._updateSymbolDraw(o, t);
      n.updateData(o, d(t)), this._finished = !0;
    }, e.prototype.incrementalPrepareRender = function(t, r, a) {
      var o = t.getData(), n = this._updateSymbolDraw(o, t);
      n.incrementalPrepareUpdate(o), this._finished = !1;
    }, e.prototype.incrementalRender = function(t, r, a) {
      this._symbolDraw.incrementalUpdate(t, r.getData(), A(r), d(r)), this._finished = t.end === r.getData().count();
    }, e.prototype.updateTransform = function(t, r, a) {
      var o = t.getData();
      if (this.group.dirty(), this._finished) {
        var n = m("").reset(t, r, a);
        n.progress && n.progress({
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
      var a = this._symbolDraw, o = r.pipelineContext, n = o.large;
      return (!a || n !== this._isLargeDraw) && (a && a.remove(), a = this._symbolDraw = n ? new O() : new z(), this._isLargeDraw = n, this.group.removeAll()), this.group.add(a.group), a;
    }, e.prototype.remove = function(t, r) {
      this._symbolDraw && this._symbolDraw.remove(!0), this._symbolDraw = null;
    }, e.prototype.dispose = function() {
    }, e.type = "scatter", e;
  })(P)
);
function d(i) {
  return {
    // TODO
    // If this parameter should be a shape or a bounding volume
    // shape will be more general.
    // But bounding volume like bounding rect will be much faster in the contain calculation
    clipShape: T(i)
  };
}
function H(i) {
  y(M), i.registerSeriesModel(N), i.registerChartView(U), i.registerLayout(m("scatter"));
}
y([H]);
