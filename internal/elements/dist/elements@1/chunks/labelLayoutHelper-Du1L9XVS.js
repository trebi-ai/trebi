import { dN as y, dO as T, dP as G, dQ as N, dR as O, cO as U, cP as J, cQ as K } from "./extension-BzMhdOlg.js";
var q = ["label", "labelLine", "layoutOption", "priority", "defaultAttr", "marginForce", "minMarginForce", "marginDefault", "suggestIgnore"], V = 1, E = 2, H = V | E;
function P(r, n, e) {
  e = e || H, n ? r.dirty |= e : r.dirty &= ~e;
}
function Q(r, n) {
  return n = n || H, r.dirty == null || !!(r.dirty & n);
}
function W(r) {
  if (r)
    return Q(r) && Z(r, r.label, r), r;
}
function Z(r, n, e) {
  var a = n.getComputedTransform();
  r.transform = y(r.transform, a);
  var u = r.localRect = T(r.localRect, n.getBoundingRect()), s = n.style, c = s.margin, m = e && e.marginForce, h = e && e.minMarginForce, t = e && e.marginDefault, v = s.__marginType;
  v == null && t && (c = t, v = O.textMargin);
  for (var o = 0; o < 4; o++)
    L[o] = v === O.minMargin && h && h[o] != null ? h[o] : m && m[o] != null ? m[o] : c ? c[o] : 0;
  v === O.textMargin && U(u, L, !1, !1);
  var _ = r.rect = T(r.rect, u);
  return a && _.applyTransform(a), v === O.minMargin && U(_, L, !1, !1), r.axisAligned = G(a), (r.label = r.label || {}).ignore = n.ignore, P(r, !1), P(r, !0, E), r;
}
var L = [0, 0, 0, 0];
function w(r, n, e) {
  return r.transform = y(r.transform, e), r.localRect = T(r.localRect, n), r.rect = T(r.rect, n), e && r.rect.applyTransform(e), r.axisAligned = G(e), r.obb = void 0, (r.label = r.label || {}).ignore = !1, r;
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
  return (!n || Q(r, E)) && (r.obb = n = n || new N(), n.fromBoundingRect(r.localRect, r.transform), P(r, !1, E)), n;
}
function nr(r, n, e, a, u) {
  var s = r.length, c = J[n], m = K[n];
  if (s < 2)
    return !1;
  r.sort(function(i, R) {
    return i.rect[c] - R.rect[c];
  });
  for (var h = 0, t, v = !1, o = 0; o < s; o++) {
    var _ = r[o], p = _.rect;
    t = p[c] - h, t < 0 && (p[c] -= t, _.label[c] -= t, v = !0), h = p[c] + p[m];
  }
  var X = r[0], S = r[s - 1], d, A;
  Y(), d < 0 && x(-d, 0.8), A < 0 && x(A, 0.8), Y(), D(d, A, 1), D(A, d, -1), Y(), d < 0 && F(-d), A < 0 && F(A);
  function Y() {
    d = X.rect[c] - e, A = a - S.rect[c] - S.rect[m];
  }
  function D(i, R, g) {
    if (i < 0) {
      var l = Math.min(R, -i);
      if (l > 0) {
        b(l * g, 0, s);
        var f = l + i;
        f < 0 && x(-f * g, 1);
      } else
        x(-i * g, 1);
    }
  }
  function b(i, R, g) {
    i !== 0 && (v = !0);
    for (var l = R; l < g; l++) {
      var f = r[l], M = f.rect;
      M[c] += i, f.label[c] += i;
    }
  }
  function x(i, R) {
    for (var g = [], l = 0, f = 1; f < s; f++) {
      var M = r[f - 1].rect, k = Math.max(r[f].rect[c] - M[c] - M[m], 0);
      g.push(k), l += k;
    }
    if (l) {
      var z = Math.min(Math.abs(i) / l, R);
      if (i > 0)
        for (var f = 0; f < s - 1; f++) {
          var B = g[f] * z;
          b(B, 0, f + 1);
        }
      else
        for (var f = s - 1; f > 0; f--) {
          var B = g[f - 1] * z;
          b(-B, f, s);
        }
    }
  }
  function F(i) {
    var R = i < 0 ? -1 : 1;
    i = Math.abs(i);
    for (var g = Math.ceil(i / (s - 1)), l = 0; l < s - 1; l++)
      if (R > 0 ? b(g, 0, l + 1) : b(-g, s - l - 1, s), i -= g, i <= 0)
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
  P as d,
  W as e,
  er as h,
  $ as l,
  rr as n,
  nr as s
};
