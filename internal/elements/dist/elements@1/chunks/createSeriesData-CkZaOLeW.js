import { D as p, aY as f, w as C, aZ as S, a_ as A, n as M, a$ as w, b0 as O, b1 as R, aB as _, m as b, b2 as V, X as F, b3 as G } from "./extension-BzMhdOlg.js";
import { p as k } from "./createDimensions-Bv0CD-5Y.js";
import { e as B } from "./helper-DIIpxYC1.js";
var T = (
  /** @class */
  /* @__PURE__ */ (function() {
    function r(e) {
      this.coordSysDims = [], this.axisMap = p(), this.categoryAxisMap = p(), this.coordSysName = e;
    }
    return r;
  })()
);
function U(r) {
  var e = r.get("coordinateSystem"), o = new T(e), a = j[e];
  if (a)
    return a(r, o, o.axisMap, o.categoryAxisMap), o;
}
var j = {
  cartesian2d: function(r, e, o, a) {
    var i = r.getReferringComponents("xAxis", f).models[0], t = r.getReferringComponents("yAxis", f).models[0];
    if (process.env.NODE_ENV !== "production") {
      if (!i)
        throw new Error('xAxis "' + S(r.get("xAxisIndex"), r.get("xAxisId"), 0) + '" not found');
      if (!t)
        throw new Error('yAxis "' + S(r.get("xAxisIndex"), r.get("yAxisId"), 0) + '" not found');
    }
    e.coordSysDims = ["x", "y"], o.set("x", i), o.set("y", t), l(i) && (a.set("x", i), e.firstCategoryDimIndex = 0), l(t) && (a.set("y", t), e.firstCategoryDimIndex == null && (e.firstCategoryDimIndex = 1));
  },
  singleAxis: function(r, e, o, a) {
    var i = r.getReferringComponents("singleAxis", f).models[0];
    if (process.env.NODE_ENV !== "production" && !i)
      throw new Error("singleAxis should be specified.");
    e.coordSysDims = ["single"], o.set("single", i), l(i) && (a.set("single", i), e.firstCategoryDimIndex = 0);
  },
  polar: function(r, e, o, a) {
    var i = r.getReferringComponents("polar", f).models[0], t = i.findAxisModel("radiusAxis"), n = i.findAxisModel("angleAxis");
    if (process.env.NODE_ENV !== "production") {
      if (!n)
        throw new Error("angleAxis option not found");
      if (!t)
        throw new Error("radiusAxis option not found");
    }
    e.coordSysDims = ["radius", "angle"], o.set("radius", t), o.set("angle", n), l(t) && (a.set("radius", t), e.firstCategoryDimIndex = 0), l(n) && (a.set("angle", n), e.firstCategoryDimIndex == null && (e.firstCategoryDimIndex = 1));
  },
  geo: function(r, e, o, a) {
    e.coordSysDims = ["lng", "lat"];
  },
  parallel: function(r, e, o, a) {
    var i = r.ecModel, t = i.getComponent("parallel", r.get("parallelIndex")), n = e.coordSysDims = t.dimensions.slice();
    C(t.parallelAxisIndex, function(d, s) {
      var c = i.getComponent("parallelAxis", d), m = n[s];
      o.set(m, c), l(c) && (a.set(m, c), e.firstCategoryDimIndex == null && (e.firstCategoryDimIndex = s));
    });
  },
  matrix: function(r, e, o, a) {
    var i = r.getReferringComponents("matrix", f).models[0];
    if (process.env.NODE_ENV !== "production" && !i)
      throw new Error("matrix coordinate system should be specified.");
    e.coordSysDims = ["x", "y"];
    var t = i.getDimensionModel("x"), n = i.getDimensionModel("y");
    o.set("x", t), o.set("y", n), a.set("x", t), a.set("y", n);
  }
};
function l(r) {
  return r.get("type") === "category";
}
function H(r, e) {
  var o = r.get("coordinateSystem"), a = _.get(o), i;
  return e && e.coordSysDims && (i = b(e.coordSysDims, function(t) {
    var n = {
      name: t
    }, d = e.axisMap.get(t);
    if (d) {
      var s = d.get("type");
      n.type = V(s);
    }
    return n;
  })), i || (i = a && (a.getDimensionsInfo ? a.getDimensionsInfo() : a.dimensions.slice()) || ["x", "y"]), i;
}
function L(r, e, o) {
  var a, i;
  return o && C(r, function(t, n) {
    var d = t.coordDim, s = o.categoryAxisMap.get(d);
    s && (a == null && (a = n), t.ordinalMeta = s.getOrdinalMeta(), e && (t.createInvertedIndices = !0)), t.otherDims.itemName != null && (i = !0);
  }), !i && a != null && (r[a].otherDims.itemName = 0), a;
}
function z(r, e, o) {
  o = o || {};
  var a = e.getSourceManager(), i, t = !1;
  i = a.getSource(), t = i.sourceFormat === A;
  var n = U(e), d = H(e, n), s = o.useEncodeDefaulter, c = M(s) ? s : s ? w(O, d, e) : null, m = {
    coordDimensions: d,
    generateCoord: o.generateCoord,
    encodeDefine: e.getEncode(),
    encodeDefaulter: c,
    canOmitUnusedDimensions: !t
  }, g = k(i, m), x = L(g.dimensions, o.createInvertedIndices, n), D = t ? null : a.getSharedDataStore(g), h = B(e, {
    schema: g,
    store: D
  }), u = new R(g, e);
  u.setCalculationInfo(h);
  var I = x != null && X(i) ? function(E, N, y, v) {
    return v === x ? y : this.defaultDimValueGetter(E, N, y, v);
  } : null;
  return u.hasItemOption = !1, u.initData(
    // Try to reuse the data store in sourceManager if using dataset.
    t ? i : D,
    null,
    I
  ), u;
}
function X(r) {
  if (r.sourceFormat === A) {
    var e = Y(r.data || []);
    return !F(G(e));
  }
}
function Y(r) {
  for (var e = 0; e < r.length && r[e] == null; )
    e++;
  return r[e];
}
export {
  z as c
};
