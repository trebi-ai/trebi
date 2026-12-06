import { d2 as Xe, m as W, a6 as ue, D as qe, ag as we, _ as j, W as ze, cH as re, Q as Be, ak as U, cU as O, d3 as Ae, ao as ge, d4 as Z, c0 as Ye, d5 as Ze, bU as Qe, d6 as be, d7 as We, d8 as q, d9 as je, w as Le, bc as z, da as M, db as R, i as Je, dc as $e, dd as et, de as tt, c5 as _e, bq as rt, df as at, dg as ae, dh as y, di as xe, dj as Ue, dk as Y, dl as ke, R as nt, cD as it, dm as st, dn as ut, dp as ot, dq as lt, dr as ct, ds as vt, dt as ft, du as ht, dv as dt, dw as pt, dx as mt, dy as gt, dz as bt, dA as _t, dB as ne, H as kt, O as St, b3 as yt, dC as Ot, n as Tt, A as Et, al as Nt } from "./extension-D_WX6s5S.js";
import { p as De, q as oe, r as Ce, o as Mt, s as Q, f as Fe, m as Ie, l as wt, t as te, u as ie, v as K, w as se, a as le, c as Bt, x as At, g as Lt } from "./helper-CzJ_M5_D.js";
var T = (
  /** @class */
  (function() {
    function a() {
    }
    return a.prototype.isBlank = function() {
      return this._isBlank;
    }, a.prototype.setBlank = function(r) {
      this._isBlank = r;
    }, a;
  })()
);
Xe(T);
var xt = 0, Se = (
  /** @class */
  (function() {
    function a(r) {
      this.categories = r.categories || [], this._needCollect = r.needCollect, this._deduplication = r.deduplication, this.uid = ++xt, this._onCollect = r.onCollect;
    }
    return a.createByAxisModel = function(r) {
      var e = r.option, t = e.data, n = t && W(t, Ut);
      return new a({
        categories: n,
        needCollect: !n,
        // deduplication is default in axis.
        deduplication: e.dedplication !== !1
      });
    }, a.prototype.getOrdinal = function(r) {
      return this._getOrCreateMap().get(r);
    }, a.prototype.parseAndCollect = function(r) {
      var e, t = this._needCollect;
      if (!ue(r) && !t)
        return r;
      if (t && !this._deduplication)
        return e = this.categories.length, this.categories[e] = r, this._onCollect && this._onCollect(r, e), e;
      var n = this._getOrCreateMap();
      return e = n.get(r), e == null && (t ? (e = this.categories.length, this.categories[e] = r, n.set(r, e), this._onCollect && this._onCollect(r, e)) : e = NaN), e;
    }, a.prototype._getOrCreateMap = function() {
      return this._map || (this._map = qe(this.categories));
    }, a;
  })()
);
function Ut(a) {
  return we(a) && a.value != null ? a.value : a + "";
}
var Pe = (
  /** @class */
  (function(a) {
    j(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "ordinal", t.parse = r.parse, De(t, r.decoratedMethods);
      var n = e.ordinalMeta;
      n || (n = new Se({})), ze(n) && (n = new Se({
        categories: W(n, function(s) {
          return we(s) ? s.value : s;
        })
      })), t._ordinalMeta = n;
      var i = oe(
        null,
        null,
        // Do not support break in OrdinalScale yet.
        e.extent || [0, n.categories.length - 1]
      );
      return t._mapper = i.mapper, Ce(t), t;
    }
    return r.parse = function(e) {
      return e == null ? e = NaN : ue(e) ? (e = this._ordinalMeta.getOrdinal(e), e == null && (e = NaN)) : e = re(e), e;
    }, r.prototype.getTicks = function() {
      var e = [];
      return Mt(this, 0, function(t) {
        e.push(t);
      }), e;
    }, r.prototype.getMinorTicks = function(e) {
    }, r.prototype.setSortInfo = function(e) {
      if (e == null) {
        this._ordinalNumbersByTick = this._ticksByOrdinalNumber = null;
        return;
      }
      for (var t = e.ordinalNumbers, n = this._ordinalNumbersByTick = [], i = this._ticksByOrdinalNumber = [], s = 0, u = this._ordinalMeta.categories.length, c = Be(u, t.length); s < c; ++s) {
        var v = n[s] = t[s];
        i[v] = s;
      }
      for (var h = 0; s < u; ++s) {
        for (; i[h] != null; )
          h++;
        n[s] = h, i[h] = s;
      }
    }, r.prototype._getTickNumber = function(e) {
      var t = this._ticksByOrdinalNumber;
      return t && e >= 0 && e < t.length ? t[e] : e;
    }, r.prototype.getRawOrdinalNumber = function(e) {
      var t = this._ordinalNumbersByTick;
      return t && e >= 0 && e < t.length ? t[e] : e;
    }, r.prototype.getLabel = function(e) {
      if (!this.isBlank()) {
        var t = this.getRawOrdinalNumber(e.value), n = this._ordinalMeta.categories[t];
        return n == null ? "" : n + "";
      }
    }, r.prototype.count = function() {
      var e = Q(this._mapper);
      return e[1] - e[0] + 1;
    }, r.prototype.getOrdinalMeta = function() {
      return this._ordinalMeta;
    }, r.type = "ordinal", r.decoratedMethods = {
      needTransform: function() {
        return this._mapper.needTransform();
      },
      contain: function(e) {
        return this._mapper.contain(this._getTickNumber(e)) && e >= 0 && e < this._ordinalMeta.categories.length;
      },
      normalize: function(e) {
        return this._mapper.normalize(this._getTickNumber(e));
      },
      scale: function(e) {
        return this.getRawOrdinalNumber(re(this._mapper.scale(e)));
      },
      transformIn: function(e, t) {
        return this._mapper.transformIn(this._getTickNumber(e), t);
      },
      transformOut: function(e, t) {
        return this.getRawOrdinalNumber(this._mapper.transformOut(e, t));
      },
      getExtent: function() {
        return this._mapper.getExtent();
      },
      getExtentUnsafe: function(e, t) {
        return this._mapper.getExtentUnsafe(e, t);
      },
      /**
       * NOTICE: OrdinalScale extent should always originates from
       * `[0, ordinalMeta.categories.length - 1]`, regardless of min/max of `series.data`.
       * But settings like `xxxAxis.min/max` can still modify the extent.
       * It is handled by constructor of `ScaleRawExtentInfo`.
       */
      setExtent: function(e, t) {
        return this._mapper.setExtent(e, t);
      },
      setExtent2: function(e, t, n) {
        return this._mapper.setExtent2(e, t, n);
      }
    }, r;
  })(T)
);
T.registerClass(Pe);
function ce(a, r, e, t) {
  for (var n = a.getTicks({
    expandToNicedExtent: !0
  }), i = [], s = a.getExtent(), u = 1; u < n.length; u++) {
    var c = n[u], v = n[u - 1];
    if (!(v.break || c.break)) {
      for (var h = 0, o = [], f = c.value - v.value, _ = f / r, m = Fe(_); h < r - 1; ) {
        var l = U(v.value + (h + 1) * _, m);
        l > s[0] && l < s[1] && o.push(l), h++;
      }
      var k = O();
      k && k.pruneTicksByBreak("auto", o, e, function(B) {
        return B;
      }, t, s), i.push(o);
    }
  }
  return i;
}
var D = (
  /** @class */
  (function(a) {
    j(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "interval", t.parse = r.parse, e = e || {};
      var n = Ae(t, e), i = oe(t, n, null);
      return t.brk = i.brk, t._cfg = {
        interval: 0,
        intervalPrecision: 2,
        intervalCount: void 0,
        niceExtent: void 0
      }, t;
    }
    return r.parse = function(e) {
      return e == null || e === "" ? NaN : Number(e);
    }, r.prototype.getConfig = function() {
      return ge(this._cfg);
    }, r.prototype.setConfig = function(e) {
      var t = Q(this);
      this._cfg = e = ge(e), e.niceExtent == null && (e.niceExtent = t.slice()), e.intervalPrecision == null && (e.intervalPrecision = Fe(e.interval));
    }, r.prototype.getTicks = function(e) {
      e = e || {};
      var t = this._cfg, n = t.interval, i = Q(this), s = t.niceExtent, u = t.intervalPrecision, c = O(), v = this.brk, h = c && v, o = [];
      if (!n)
        return o;
      if (e.breakTicks === "only_break" && h)
        return c.addBreaksToTicks(o, v.breaks, i), o;
      var f = 3e3;
      i[0] < s[0] && o.push({
        value: e.expandToNicedExtent ? U(s[0] - n, u) : i[0]
      });
      for (var _ = function(E, F) {
        return re((F - E) / n);
      }, m = t.intervalCount, l = s[0], k = 0; ; k++) {
        if (m == null) {
          if (l > s[1] || !isFinite(l) || !isFinite(s[1]))
            break;
        } else {
          if (k > m)
            break;
          l = Be(l, s[1]), k === m && (l = s[1]);
        }
        if (o.push({
          value: l
        }), l = U(l + n, u), v) {
          var B = v.calcNiceTickMultiple(l, _);
          B >= 0 && (l = U(l + B * n, u));
        }
        if (o.length > 0 && l === o[o.length - 1].value)
          break;
        if (o.length > f)
          return [];
      }
      var C = o.length ? o[o.length - 1].value : s[1];
      return i[1] > C && o.push({
        value: e.expandToNicedExtent ? U(C + n, u) : i[1]
      }), h && c.pruneTicksByBreak(e.pruneByBreak, o, v.breaks, function(E) {
        return E.value;
      }, t.interval, i), h && e.breakTicks !== "none" && c.addBreaksToTicks(o, v.breaks, i), o;
    }, r.prototype.getMinorTicks = function(e) {
      return ce(this, e, Z(this), this._cfg.interval);
    }, r.prototype.getLabel = function(e, t) {
      if (e == null)
        return "";
      var n = t && t.precision;
      n == null ? n = Ye(e.value) || 0 : n === "auto" && (n = this._cfg.intervalPrecision);
      var i = U(e.value, n, !0);
      return Ze(i);
    }, r.type = "interval", r;
  })(T)
);
T.registerClass(D);
var Dt = function(a, r, e, t) {
  for (; e < t; ) {
    var n = e + t >>> 1;
    a[n][1] < r ? e = n + 1 : t = n;
  }
  return e;
}, Re = (
  /** @class */
  (function(a) {
    j(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "time", t.parse = r.parse, t._locale = e.locale, t._useUTC = e.useUTC, t._interval = 0;
      var n = Ae(t, e), i = oe(t, n, null);
      return t.brk = i.brk, t;
    }
    return r.prototype.getLabel = function(e) {
      return Qe(e.value, be[We(q(this._minLevelUnit))] || be.second, this._useUTC, this._locale);
    }, r.prototype.getFormattedLabel = function(e, t, n) {
      return je(e, t, n, this._locale, this._useUTC);
    }, r.prototype.getTicks = function(e) {
      e = e || {};
      var t = this._interval, n = Q(this), i = O(), s = this.brk, u = i && s, c = [];
      if (!t)
        return c;
      var v = this._useUTC;
      if (u && e.breakTicks === "only_break")
        return O().addBreaksToTicks(c, s.breaks, n), c;
      c = Kt(this._minLevelUnit, this._approxInterval, v, n, Ie(this), s);
      var h = M.length - 1, o = 0;
      return Le(c, function(f) {
        f.time && (h = Math.min(h, z(M, f.time.upperTimeUnit)), o = Math.max(o, f.time.level));
      }), u && O().pruneTicksByBreak(e.pruneByBreak, c, s.breaks, function(f) {
        return f.value;
      }, this._approxInterval, n), u && e.breakTicks !== "none" && O().addBreaksToTicks(c, s.breaks, n, function(f) {
        for (var _ = Math.max(z(M, R(f.vmin, v)), z(M, R(f.vmax, v))), m = 0, l = 0; l < M.length; l++)
          if (!He(M[l], f.vmin, f.vmax, v)) {
            m = l;
            break;
          }
        var k = Math.min(m, h), B = Math.max(k, _);
        return {
          level: o,
          lowerTimeUnit: M[B],
          upperTimeUnit: M[k]
        };
      }), c;
    }, r.prototype.getMinorTicks = function(e) {
      return ce(this, e, Z(this), this._interval);
    }, r.prototype.setTimeInterval = function(e) {
      this._interval = e.interval, this._approxInterval = e.approxInterval, this._minLevelUnit = e.minLevelUnit;
    }, r.parse = function(e) {
      return Je(e) ? Math.round(e) : +$e(e);
    }, r.type = "time", r;
  })(T)
), V = [
  // Format                           interval
  ["second", xe],
  ["minute", Ue],
  ["hour", Y],
  ["quarter-day", Y * 6],
  ["half-day", Y * 12],
  ["day", y * 1.2],
  ["half-week", y * 3.5],
  ["week", y * 7],
  ["month", y * 31],
  ["quarter", y * 95],
  ["half-year", ke / 2],
  ["year", ke]
  // 1Y
];
function He(a, r, e, t) {
  return ae(new Date(r), a, t).getTime() === ae(new Date(e), a, t).getTime();
}
function Ct(a, r) {
  return a /= y, a > 16 ? 16 : a > 7.5 ? 7 : a > 3.5 ? 4 : a > 1.5 ? 2 : 1;
}
function Ft(a) {
  var r = 30 * y;
  return a /= r, a > 6 ? 6 : a > 3 ? 3 : a > 2 ? 2 : 1;
}
function It(a) {
  return a /= Y, a > 12 ? 12 : a > 6 ? 6 : a > 3.5 ? 4 : a > 2 ? 2 : 1;
}
function ye(a, r) {
  return a /= r ? Ue : xe, a > 30 ? 30 : a > 20 ? 20 : a > 15 ? 15 : a > 10 ? 10 : a > 5 ? 5 : a > 2 ? 2 : 1;
}
function Pt(a) {
  return nt(it(a, !0), 1);
}
function Rt(a, r, e) {
  var t = Math.max(0, z(M, r) - 1);
  return ae(new Date(a), M[t], e).getTime();
}
function Ht(a, r) {
  var e = /* @__PURE__ */ new Date(0);
  e[a](1);
  var t = e.getTime();
  e[a](1 + r);
  var n = e.getTime() - t;
  return function(i, s) {
    return Math.max(0, Math.round((s - i) / n));
  };
}
function Kt(a, r, e, t, n, i) {
  var s = 3e3, u = et, c = 0;
  function v(p, g, A, L, I, N, x) {
    for (var P = Ht(I, p), d = g, b = new Date(d); d < A && d <= t[1] && (x.push({
      value: d
    }), !(c++ > s)); )
      if (b[I](b[L]() + p), d = b.getTime(), i) {
        var S = i.calcNiceTickMultiple(d, P);
        S > 0 && (b[I](b[L]() + S * p), d = b.getTime());
      }
    x.push({
      value: d,
      // extent[1] should be added; deduplication will be performed later.
      notAdd: d > t[1]
    });
  }
  function h(p, g, A) {
    var L = [], I = !g.length;
    if (!He(q(p), t[0], t[1], e)) {
      I && (g = [{
        value: Rt(t[0], p, e)
      }, {
        value: t[1]
      }]);
      for (var N = 0; N < g.length - 1; N++) {
        var x = g[N].value, P = g[N + 1].value;
        if (x !== P) {
          var d = void 0, b = void 0, S = void 0, me = !1;
          switch (p) {
            case "year":
              d = Math.max(1, Math.round(r / y / 365)), b = bt(e), S = _t(e);
              break;
            case "half-year":
            case "quarter":
            case "month":
              d = Ft(r), b = mt(e), S = gt(e);
              break;
            case "week":
            // PENDING If week is added. Ignore day.
            case "half-week":
            case "day":
              d = Ct(r), b = dt(e), S = pt(e), me = !0;
              break;
            case "half-day":
            case "quarter-day":
            case "hour":
              d = It(r), b = ft(e), S = ht(e);
              break;
            case "minute":
              d = ye(r, !0), b = ct(e), S = vt(e);
              break;
            case "second":
              d = ye(r, !1), b = ot(e), S = lt(e);
              break;
            case "millisecond":
              d = Pt(r), b = st(e), S = ut(e);
              break;
          }
          P >= t[0] && x <= t[1] && v(d, x, P, b, S, me, L), p === "year" && A.length > 1 && N === 0 && A.unshift({
            value: A[0].value - d
          });
        }
      }
      for (var N = 0; N < L.length; N++)
        A.push(L[N]);
    }
  }
  for (var o = [], f = [], _ = 0, m = 0, l = 0; l < u.length; ++l) {
    var k = q(u[l]);
    if (tt(u[l])) {
      h(u[l], o[o.length - 1] || [], f);
      var B = u[l + 1] ? q(u[l + 1]) : null;
      if (k !== B) {
        if (f.length) {
          m = _, f.sort(function(p, g) {
            return p.value - g.value;
          });
          for (var C = [], E = 0; E < f.length; ++E) {
            var F = f[E].value;
            (E === 0 || f[E - 1].value !== F) && (C.push(f[E]), F >= t[0] && F <= t[1] && _++);
          }
          var J = n / r;
          if (_ > J * 1.5 && m > J / 1.5 || (o.push(C), _ > J || a === u[l]))
            break;
        }
        f = [];
      }
    }
  }
  for (var $ = _e(W(o, function(p) {
    return _e(p, function(g) {
      return g.value >= t[0] && g.value <= t[1] && !g.notAdd;
    });
  }), function(p) {
    return p.length > 0;
  }), Ge = $.length - 1, w = [], l = 0; l < $.length; ++l)
    for (var ee = $[l], H = 0; H < ee.length; ++H) {
      var ve = R(ee[H].value, e);
      w.push({
        value: ee[H].value,
        time: {
          level: Ge - l,
          upperTimeUnit: ve,
          lowerTimeUnit: ve
        }
      });
    }
  rt(w, at, null), w.sort(function(p, g) {
    return p.value - g.value;
  });
  var fe = w[0], he = w[w.length - 1], de = R(t[0], e), pe = R(t[1], e);
  return (!fe || fe.value > t[0]) && w.unshift({
    value: t[0],
    time: {
      level: 0,
      upperTimeUnit: de,
      lowerTimeUnit: de
    },
    notNice: !0
  }), (!he || he.value < t[1]) && w.push({
    value: t[1],
    time: {
      level: 0,
      upperTimeUnit: pe,
      lowerTimeUnit: pe
    },
    notNice: !0
  }), w;
}
var jt = function(a, r) {
  var e = a.getExtent();
  if (e[0] === e[1] && (e[0] -= y, e[1] += y), e[1] === -1 / 0 && e[0] === 1 / 0) {
    var t = /* @__PURE__ */ new Date();
    e[1] = +new Date(t.getFullYear(), t.getMonth(), t.getDate()), e[0] = e[1] - y;
  }
  a.setExtent(e[0], e[1]);
  var n = wt(r.splitNumber, 10), i = Ie(a) / n, s = r.minInterval, u = r.maxInterval;
  s != null && i < s && (i = s), u != null && i > u && (i = u);
  var c = V.length, v = Math.min(Dt(V, i, 0, c), c - 1), h = V[v][1], o = V[Math.max(v - 1, 0)][0];
  a.setTimeInterval({
    approxInterval: i,
    interval: h,
    minLevelUnit: o
  });
};
T.registerClass(Re);
var G = 0, X = 1, Vt = 2, Ke = (
  /** @class */
  (function(a) {
    j(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "log", t.parse = D.parse, t.base = e.logBase || 10;
      var n = [], i = [], s = t._lookup = {
        from: n,
        to: i
      };
      n[G] = n[X] = i[G] = i[X] = NaN, De(t, r.mapperMethods);
      var u = O(), c = e.breakOption, v = {
        lookup: s
      };
      return u && u.parseAxisBreakOptionInwardTransform(c, t, {
        noNegative: !0
      }, Vt, v), t.powStub = new D({
        breakParsed: v.original
      }), t.intervalStub = new D({
        breakParsed: v.transformed
      }), Ce(t, t.intervalStub), t;
    }
    return r.prototype.getTicks = function(e) {
      var t = this.base, n = this.powStub, i = O(), s = this.intervalStub, u = s.getExtent(), c = n.getExtent(), v = {
        lookup: {
          from: u,
          to: c
        }
      };
      return W(s.getTicks(e || {}), function(h) {
        var o = h.value, f = te(o, t, v), _;
        if (i) {
          var m = i.getTicksBreakOutwardTransform(this, h, Z(n), this._lookup);
          m && (_ = m.vBreak, f = m.tickVal);
        }
        return {
          value: f,
          break: _
        };
      }, this);
    }, r.prototype.getMinorTicks = function(e) {
      return ce(
        this,
        e,
        Z(this.powStub),
        // NOTE: minor ticks are in the log scale value to visually hint users "logarithm".
        this.intervalStub.getConfig().interval
      );
    }, r.prototype.getLabel = function(e, t) {
      return this.intervalStub.getLabel(e, t);
    }, r.type = "log", r.mapperMethods = {
      needTransform: function() {
        return !0;
      },
      normalize: function(e) {
        return this.intervalStub.normalize(K(e, this.base));
      },
      scale: function(e) {
        return te(this.intervalStub.scale(e), this.base, null);
      },
      transformIn: function(e, t) {
        return e = K(e, this.base), t && t.depth === se ? e : this.intervalStub.transformIn(e, t);
      },
      transformOut: function(e, t) {
        var n = t ? t.depth : null;
        return Oe.depth = n, Te.lookup = this._lookup, te(n === se ? e : this.intervalStub.transformOut(e, Oe), this.base, Te);
      },
      contain: function(e) {
        return this.powStub.contain(e);
      },
      /**
       * NOTICE: The caller should ensure `start` and `end` are both non-negative.
       */
      setExtent: function(e, t) {
        this.setExtent2(ie, e, t);
      },
      setExtent2: function(e, t, n) {
        if (!(!ne(t, n) || t <= 0 || n <= 0)) {
          var i = Ee, s = Ee;
          if (e === ie) {
            var u = this._lookup;
            i = u.to, s = u.from;
          }
          this.powStub.setExtent2(e, i[G] = t, i[X] = n);
          var c = this.base;
          this.intervalStub.setExtent2(e, s[G] = K(t, c), s[X] = K(n, c));
        }
      },
      getFilter: function() {
        return {
          g: 0
        };
      },
      sanitize: function(e, t) {
        return ne(t[0], t[1]) && kt(e) && e <= 0 && (e = t[0]), e;
      },
      getDefaultStartValue: function() {
        return 1;
      },
      getExtent: function() {
        return this.powStub.getExtent();
      },
      getExtentUnsafe: function(e, t) {
        return t === null ? this.powStub.getExtentUnsafe(e, null) : this.intervalStub.getExtentUnsafe(e, t);
      }
    }, r;
  })(T)
);
T.registerClass(Ke);
var Oe = {}, Te = {}, Ee = [], Gt = {
  value: 1,
  category: 1,
  time: 1,
  log: 1
}, Ve = yt();
function Jt(a) {
  var r = a.get("type");
  return (
    // In ec option, `xxxAxis.type` may be undefined.
    (r == null || !St(Gt, r) && !T.getClass(r)) && (r = "value"), r
  );
}
function $t(a, r, e) {
  var t = O(), n;
  switch (t && (n = Yt(a, r)), r) {
    case "category":
      return new Pe({
        ordinalMeta: a.getOrdinalMeta ? a.getOrdinalMeta() : a.getCategories(),
        extent: Et()
      });
    case "time":
      return new Re({
        locale: a.ecModel.getLocaleModel(),
        useUTC: a.ecModel.get("useUTC"),
        breakOption: n
      });
    case "log":
      return new Ke({
        logBase: a.get("logBase"),
        breakOption: n
      });
    case "value":
      return new D({
        breakOption: n
      });
    default:
      return new (T.getClass(r) || D)({});
  }
}
function er(a, r, e) {
  var t = a.getExtentUnsafe(ie, null), n = t[0], i = t[1];
  return ne(n, i) ? n === r || i === r ? qt : n < r && i > r ? Xt : Ne : Ne;
}
var Xt = 1, qt = 2, Ne = 3;
function tr(a) {
  Ve(a).noOnMyZero = !0;
}
function rr(a) {
  return Ve(a).noOnMyZero;
}
function ar(a) {
  var r = a.getLabelModel().get("formatter");
  if (a.type === "time") {
    var e = Ot(r);
    return function(n, i) {
      return a.scale.getFormattedLabel(n, i, e);
    };
  } else {
    if (ue(r))
      return function(n) {
        var i = a.scale.getLabel(n), s = r.replace("{value}", i ?? "");
        return s;
      };
    if (Tt(r)) {
      if (a.type === "category")
        return function(n, i) {
          return r(
            Me(a, n),
            n.value - a.scale.getExtent()[0],
            null
            // Using `null` just for backward compat.
          );
        };
      var t = O();
      return function(n, i) {
        var s = null;
        return t && (s = t.makeAxisLabelFormatterParamBreak(s, n.break)), r(Me(a, n), i, s);
      };
    } else
      return function(n) {
        return a.scale.getLabel(n);
      };
  }
}
function Me(a, r) {
  var e = a.scale;
  return le(e) ? e.getLabel(r) : r.value;
}
function zt(a) {
  var r = a.get("interval");
  return r ?? "auto";
}
function nr(a) {
  return a.type === "category" && zt(a.getLabelModel()) === 0;
}
function ir(a, r) {
  var e = {};
  return Le(a.mapDimensionsAll(r), function(t) {
    e[Lt(a, t)] = !0;
  }), Nt(e);
}
function sr(a) {
  return a === "middle" || a === "center";
}
function ur(a) {
  return a.getShallow("show");
}
function Yt(a, r, e) {
  var t = a.get("breaks", !0);
  if (t != null)
    return !O() || !Zt(r) ? void 0 : t;
}
function Zt(a) {
  return a !== "category";
}
function or(a, r, e, t, n, i) {
  var s = Bt(a), u = s ? a.intervalStub : a;
  if (u.setExtent(t[0], t[1]), s) {
    var c = a.powStub, v = {
      depth: se
    }, h = a.transformOut(t[0], v), o = a.transformOut(t[1], v), f = At(e, t);
    r[0] && !f[0] && (h = n[0]), r[1] && !f[1] && (o = n[1]), c.setExtent(h, o);
  }
  u.setConfig(i);
}
function lr(a, r) {
  return le(a) ? a.getRawOrdinalNumber(r.value) : r.value;
}
function cr(a, r) {
  return le(a) && !!r.get("boundaryGap");
}
export {
  Gt as A,
  Se as O,
  Ne as S,
  Me as a,
  $t as b,
  jt as c,
  Jt as d,
  sr as e,
  er as f,
  lr as g,
  rr as h,
  cr as i,
  zt as j,
  nr as k,
  tr as l,
  ar as m,
  ir as n,
  Yt as r,
  ur as s,
  or as u
};
