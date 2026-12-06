import { D as S, aV as c, w as C, aW as p, n as N, aX as R, aY as O, aZ as E, ay as F, m as w, a_ as G, W as V, a$ as _ } from "./extension-D_WX6s5S.js";
import { p as k } from "./createDimensions-DueECXEA.js";
import { e as B } from "./helper-CzJ_M5_D.js";
var T = (
  /** @class */
  /* @__PURE__ */ (function() {
    function a(e) {
      this.coordSysDims = [], this.axisMap = S(), this.categoryAxisMap = S(), this.coordSysName = e;
    }
    return a;
  })()
);
function U(a) {
  var e = a.get("coordinateSystem"), t = new T(e), r = W[e];
  if (r)
    return r(a, t, t.axisMap, t.categoryAxisMap), t;
}
var W = {
  cartesian2d: function(a, e, t, r) {
    var i = a.getReferringComponents("xAxis", c).models[0], n = a.getReferringComponents("yAxis", c).models[0];
    e.coordSysDims = ["x", "y"], t.set("x", i), t.set("y", n), d(i) && (r.set("x", i), e.firstCategoryDimIndex = 0), d(n) && (r.set("y", n), e.firstCategoryDimIndex == null && (e.firstCategoryDimIndex = 1));
  },
  singleAxis: function(a, e, t, r) {
    var i = a.getReferringComponents("singleAxis", c).models[0];
    e.coordSysDims = ["single"], t.set("single", i), d(i) && (r.set("single", i), e.firstCategoryDimIndex = 0);
  },
  polar: function(a, e, t, r) {
    var i = a.getReferringComponents("polar", c).models[0], n = i.findAxisModel("radiusAxis"), o = i.findAxisModel("angleAxis");
    e.coordSysDims = ["radius", "angle"], t.set("radius", n), t.set("angle", o), d(n) && (r.set("radius", n), e.firstCategoryDimIndex = 0), d(o) && (r.set("angle", o), e.firstCategoryDimIndex == null && (e.firstCategoryDimIndex = 1));
  },
  geo: function(a, e, t, r) {
    e.coordSysDims = ["lng", "lat"];
  },
  parallel: function(a, e, t, r) {
    var i = a.ecModel, n = i.getComponent("parallel", a.get("parallelIndex")), o = e.coordSysDims = n.dimensions.slice();
    C(n.parallelAxisIndex, function(l, s) {
      var m = i.getComponent("parallelAxis", l), f = o[s];
      t.set(f, m), d(m) && (r.set(f, m), e.firstCategoryDimIndex == null && (e.firstCategoryDimIndex = s));
    });
  },
  matrix: function(a, e, t, r) {
    var i = a.getReferringComponents("matrix", c).models[0];
    e.coordSysDims = ["x", "y"];
    var n = i.getDimensionModel("x"), o = i.getDimensionModel("y");
    t.set("x", n), t.set("y", o), r.set("x", n), r.set("y", o);
  }
};
function d(a) {
  return a.get("type") === "category";
}
function b(a, e) {
  var t = a.get("coordinateSystem"), r = F.get(t), i;
  return e && e.coordSysDims && (i = w(e.coordSysDims, function(n) {
    var o = {
      name: n
    }, l = e.axisMap.get(n);
    if (l) {
      var s = l.get("type");
      o.type = G(s);
    }
    return o;
  })), i || (i = r && (r.getDimensionsInfo ? r.getDimensionsInfo() : r.dimensions.slice()) || ["x", "y"]), i;
}
function j(a, e, t) {
  var r, i;
  return t && C(a, function(n, o) {
    var l = n.coordDim, s = t.categoryAxisMap.get(l);
    s && (r == null && (r = o), n.ordinalMeta = s.getOrdinalMeta(), e && (n.createInvertedIndices = !0)), n.otherDims.itemName != null && (i = !0);
  }), !i && r != null && (a[r].otherDims.itemName = 0), r;
}
function $(a, e, t) {
  t = t || {};
  var r = e.getSourceManager(), i, n = !1;
  i = r.getSource(), n = i.sourceFormat === p;
  var o = U(e), l = b(e, o), s = t.useEncodeDefaulter, m = N(s) ? s : s ? R(O, l, e) : null, f = {
    coordDimensions: l,
    generateCoord: t.generateCoord,
    encodeDefine: e.getEncode(),
    encodeDefaulter: m,
    canOmitUnusedDimensions: !n
  }, g = k(i, f), y = j(g.dimensions, t.createInvertedIndices, o), D = n ? null : r.getSharedDataStore(g), M = B(e, {
    schema: g,
    store: D
  }), u = new E(g, e);
  u.setCalculationInfo(M);
  var A = y != null && H(i) ? function(I, h, x, v) {
    return v === y ? x : this.defaultDimValueGetter(I, h, x, v);
  } : null;
  return u.hasItemOption = !1, u.initData(
    // Try to reuse the data store in sourceManager if using dataset.
    n ? i : D,
    null,
    A
  ), u;
}
function H(a) {
  if (a.sourceFormat === p) {
    var e = L(a.data || []);
    return !V(_(e));
  }
}
function L(a) {
  for (var e = 0; e < a.length && a[e] == null; )
    e++;
  return a[e];
}
export {
  $ as c
};
