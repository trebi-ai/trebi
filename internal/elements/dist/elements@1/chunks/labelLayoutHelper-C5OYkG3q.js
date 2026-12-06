import { dJ as y, dK as O, dL as G, dM as J, dN as T, cK as U, cL as N, cM as Q } from "./extension-D_WX6s5S.js";
var q = ["label", "labelLine", "layoutOption", "priority", "defaultAttr", "marginForce", "minMarginForce", "marginDefault", "suggestIgnore"], V = 1, L = 2, H = V | L;
function S(r, n, e) {
  e = e || H, n ? r.dirty |= e : r.dirty &= ~e;
}
function K(r, n) {
  return n = n || H, r.dirty == null || !!(r.dirty & n);
}
function W(r) {
  if (r)
    return K(r) && Z(r, r.label, r), r;
}
function Z(r, n, e) {
  var a = n.getComputedTransform();
  r.transform = y(r.transform, a);
  var u = r.localRect = O(r.localRect, n.getBoundingRect()), s = n.style, c = s.margin, m = e && e.marginForce, h = e && e.minMarginForce, t = e && e.marginDefault, v = s.__marginType;
  v == null && t && (c = t, v = T.textMargin);
  for (var o = 0; o < 4; o++)
    B[o] = v === T.minMargin && h && h[o] != null ? h[o] : m && m[o] != null ? m[o] : c ? c[o] : 0;
  v === T.textMargin && U(u, B, !1, !1);
  var M = r.rect = O(r.rect, u);
  return a && M.applyTransform(a), v === T.minMargin && U(M, B, !1, !1), r.axisAligned = G(a), (r.label = r.label || {}).ignore = n.ignore, S(r, !1), S(r, !0, L), r;
}
var B = [0, 0, 0, 0];
function w(r, n, e) {
  return r.transform = y(r.transform, e), r.localRect = O(r.localRect, n), r.rect = O(r.rect, n), e && r.rect.applyTransform(e), r.axisAligned = G(e), r.obb = void 0, (r.label = r.label || {}).ignore = !1, r;
}
function I(r, n) {
  if (r) {
    r.label.x += n.x, r.label.y += n.y, r.label.markRedraw();
    var e = r.transform;
    e && (e[4] += n.x, e[5] += n.y);
    var a = r.rect;
    a && (a.x += n.x, a.y += n.y);
    var u = r.obb;
    u && u.fromBoundingRect(r.localRect, e);
  }
}
function rr(r, n) {
  for (var e = 0; e < q.length; e++) {
    var a = q[e];
    r[a] == null && (r[a] = n[a]);
  }
  return W(r);
}
function C(r) {
  var n = r.obb;
  return (!n || K(r, L)) && (r.obb = n = n || new J(), n.fromBoundingRect(r.localRect, r.transform), S(r, !1, L)), n;
}
function nr(r, n, e, a, u) {
  var s = r.length, c = N[n], m = Q[n];
  if (s < 2)
    return !1;
  r.sort(function(i, R) {
    return i.rect[c] - R.rect[c];
  });
  for (var h = 0, t, v = !1, o = 0; o < s; o++) {
    var M = r[o], b = M.rect;
    t = b[c] - h, t < 0 && (b[c] -= t, M.label[c] -= t, v = !0), h = b[c] + b[m];
  }
  var X = r[0], D = r[s - 1], d, A;
  E(), d < 0 && p(-d, 0.8), A < 0 && p(A, 0.8), E(), F(d, A, 1), F(A, d, -1), E(), d < 0 && k(-d), A < 0 && k(A);
  function E() {
    d = X.rect[c] - e, A = a - D.rect[c] - D.rect[m];
  }
  function F(i, R, g) {
    if (i < 0) {
      var l = Math.min(R, -i);
      if (l > 0) {
        _(l * g, 0, s);
        var f = l + i;
        f < 0 && p(-f * g, 1);
      } else
        p(-i * g, 1);
    }
  }
  function _(i, R, g) {
    i !== 0 && (v = !0);
    for (var l = R; l < g; l++) {
      var f = r[l], x = f.rect;
      x[c] += i, f.label[c] += i;
    }
  }
  function p(i, R) {
    for (var g = [], l = 0, f = 1; f < s; f++) {
      var x = r[f - 1].rect, z = Math.max(r[f].rect[c] - x[c] - x[m], 0);
      g.push(z), l += z;
    }
    if (l) {
      var P = Math.min(Math.abs(i) / l, R);
      if (i > 0)
        for (var f = 0; f < s - 1; f++) {
          var Y = g[f] * P;
          _(Y, 0, f + 1);
        }
      else
        for (var f = s - 1; f > 0; f--) {
          var Y = g[f - 1] * P;
          _(-Y, f, s);
        }
    }
  }
  function k(i) {
    var R = i < 0 ? -1 : 1;
    i = Math.abs(i);
    for (var g = Math.ceil(i / (s - 1)), l = 0; l < s - 1; l++)
      if (R > 0 ? _(g, 0, l + 1) : _(-g, s - l - 1, s), i -= g, i <= 0)
        return;
  }
  return v;
}
function er(r) {
  var n = [];
  r.sort(function(t, v) {
    return (v.suggestIgnore ? 1 : 0) - (t.suggestIgnore ? 1 : 0) || v.priority - t.priority;
  });
  function e(t) {
    if (!t.ignore) {
      var v = t.ensureState("emphasis");
      v.ignore == null && (v.ignore = !1);
    }
    t.ignore = !0;
  }
  for (var a = 0; a < r.length; a++) {
    var u = W(r[a]);
    if (!u.label.ignore) {
      for (var s = u.label, c = u.labelLine, m = !1, h = 0; h < n.length; h++)
        if ($(u, n[h], null, {
          touchThreshold: 0.05
        })) {
          m = !0;
          break;
        }
      m ? (e(s), c && e(c)) : n.push(u);
    }
  }
}
function $(r, n, e, a) {
  return !r || !n || r.label && r.label.ignore || n.label && n.label.ignore || !r.rect.intersect(n.rect, e, a) ? !1 : r.axisAligned && n.axisAligned ? !0 : C(r).intersect(C(n), e, a);
}
export {
  w as a,
  I as b,
  Z as c,
  S as d,
  W as e,
  er as h,
  $ as l,
  rr as n,
  nr as s
};
