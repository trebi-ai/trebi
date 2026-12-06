import { d6 as Ze, m as Q, a8 as oe, D as je, aj as Ae, _ as W, X as Je, cK as ae, R as Le, ao as w, cY as S, d7 as De, as as be, J as U, cE as Qe, c4 as _e, Y as Ue, d8 as j, d9 as We, bY as $e, da as ke, db as et, dc as z, dd as tt, w as Ce, bg as q, de as M, df as R, i as rt, dg as at, dh as nt, di as it, c9 as Ee, bu as st, dj as ut, dk as ne, dl as O, dm as Ie, dn as Fe, dp as Z, dq as Oe, T as ot, cG as lt, dr as ct, ds as vt, dt as ft, du as ht, dv as pt, dw as dt, dx as mt, dy as gt, dz as bt, dA as _t, dB as kt, dC as Et, dD as Ot, dE as St, dF as ie, H as Tt, Q as yt, am as Se, aH as Nt, b7 as Mt, dG as xt, n as Bt, A as wt, ap as At } from "./extension-BzMhdOlg.js";
import { p as Pe, q as le, r as Ve, o as Lt, s as J, f as Re, m as Ke, l as Dt, t as re, u as se, v as G, w as ue, a as ce, c as Ut, x as Ct, g as It } from "./helper-DIIpxYC1.js";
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
Ze(T);
var Ft = 0, Te = (
  /** @class */
  (function() {
    function a(r) {
      this.categories = r.categories || [], this._needCollect = r.needCollect, this._deduplication = r.deduplication, this.uid = ++Ft, this._onCollect = r.onCollect;
    }
    return a.createByAxisModel = function(r) {
      var e = r.option, t = e.data, n = t && Q(t, Pt);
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
      if (!oe(r) && !t)
        return r;
      if (t && !this._deduplication)
        return e = this.categories.length, this.categories[e] = r, this._onCollect && this._onCollect(r, e), e;
      var n = this._getOrCreateMap();
      return e = n.get(r), e == null && (t ? (e = this.categories.length, this.categories[e] = r, n.set(r, e), this._onCollect && this._onCollect(r, e)) : e = NaN), e;
    }, a.prototype._getOrCreateMap = function() {
      return this._map || (this._map = je(this.categories));
    }, a;
  })()
);
function Pt(a) {
  return Ae(a) && a.value != null ? a.value : a + "";
}
var Ge = (
  /** @class */
  (function(a) {
    W(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "ordinal", t.parse = r.parse, Pe(t, r.decoratedMethods);
      var n = e.ordinalMeta;
      n || (n = new Te({})), Je(n) && (n = new Te({
        categories: Q(n, function(s) {
          return Ae(s) ? s.value : s;
        })
      })), t._ordinalMeta = n;
      var i = le(
        null,
        null,
        // Do not support break in OrdinalScale yet.
        e.extent || [0, n.categories.length - 1]
      );
      return t._mapper = i.mapper, Ve(t, i.mapper), t;
    }
    return r.parse = function(e) {
      return e == null ? e = NaN : oe(e) ? (e = this._ordinalMeta.getOrdinal(e), e == null && (e = NaN)) : e = ae(e), e;
    }, r.prototype.getTicks = function() {
      var e = [];
      return Lt(this, 0, function(t) {
        e.push(t);
      }), e;
    }, r.prototype.getMinorTicks = function(e) {
    }, r.prototype.setSortInfo = function(e) {
      if (e == null) {
        this._ordinalNumbersByTick = this._ticksByOrdinalNumber = null;
        return;
      }
      for (var t = e.ordinalNumbers, n = this._ordinalNumbersByTick = [], i = this._ticksByOrdinalNumber = [], s = 0, u = this._ordinalMeta.categories.length, c = Le(u, t.length); s < c; ++s) {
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
      var e = J(this._mapper);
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
        return this.getRawOrdinalNumber(ae(this._mapper.scale(e)));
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
T.registerClass(Ge);
function ve(a, r, e, t) {
  for (var n = a.getTicks({
    expandToNicedExtent: !0
  }), i = [], s = a.getExtent(), u = 1; u < n.length; u++) {
    var c = n[u], v = n[u - 1];
    if (!(v.break || c.break)) {
      for (var h = 0, o = [], f = c.value - v.value, _ = f / r, m = Re(_); h < r - 1; ) {
        var l = w(v.value + (h + 1) * _, m);
        l > s[0] && l < s[1] && o.push(l), h++;
      }
      var k = S();
      k && k.pruneTicksByBreak("auto", o, e, function(B) {
        return B;
      }, t, s), i.push(o);
    }
  }
  return i;
}
var C = (
  /** @class */
  (function(a) {
    W(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "interval", t.parse = r.parse, e = e || {};
      var n = De(t, e), i = le(t, n, null);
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
      return be(this._cfg);
    }, r.prototype.setConfig = function(e) {
      var t = J(this);
      process.env.NODE_ENV !== "production" && (U(e.interval != null), e.intervalCount != null && U(e.intervalCount >= -1 && e.intervalPrecision != null && !Qe(this)), e.niceExtent != null && (U(isFinite(e.niceExtent[0]) && isFinite(e.niceExtent[1])), U(t[0] <= e.niceExtent[0] && e.niceExtent[1] <= t[1]), U(w(e.niceExtent[0] - e.niceExtent[1], _e(e.interval)) <= e.interval))), this._cfg = e = be(e), e.niceExtent == null && (e.niceExtent = t.slice()), e.intervalPrecision == null && (e.intervalPrecision = Re(e.interval));
    }, r.prototype.getTicks = function(e) {
      e = e || {};
      var t = this._cfg, n = t.interval, i = J(this), s = t.niceExtent, u = t.intervalPrecision, c = S(), v = this.brk, h = c && v, o = [];
      if (!n)
        return o;
      if (e.breakTicks === "only_break" && h)
        return c.addBreaksToTicks(o, v.breaks, i), o;
      process.env.NODE_ENV !== "production" && U(s != null);
      var f = 3e3;
      i[0] < s[0] && o.push({
        value: e.expandToNicedExtent ? w(s[0] - n, u) : i[0]
      });
      for (var _ = function(y, F) {
        return ae((F - y) / n);
      }, m = t.intervalCount, l = s[0], k = 0; ; k++) {
        if (m == null) {
          if (l > s[1] || !isFinite(l) || !isFinite(s[1]))
            break;
        } else {
          if (k > m)
            break;
          l = Le(l, s[1]), k === m && (l = s[1]);
        }
        if (o.push({
          value: l
        }), l = w(l + n, u), v) {
          var B = v.calcNiceTickMultiple(l, _);
          B >= 0 && (l = w(l + B * n, u));
        }
        if (o.length > 0 && l === o[o.length - 1].value)
          break;
        if (o.length > f)
          return process.env.NODE_ENV !== "production" && Ue('Exceed safe limit in IntervalScale["getTicks"].'), [];
      }
      var I = o.length ? o[o.length - 1].value : s[1];
      return i[1] > I && o.push({
        value: e.expandToNicedExtent ? w(I + n, u) : i[1]
      }), h && c.pruneTicksByBreak(e.pruneByBreak, o, v.breaks, function(y) {
        return y.value;
      }, t.interval, i), h && e.breakTicks !== "none" && c.addBreaksToTicks(o, v.breaks, i), o;
    }, r.prototype.getMinorTicks = function(e) {
      return ve(this, e, j(this), this._cfg.interval);
    }, r.prototype.getLabel = function(e, t) {
      if (e == null)
        return "";
      var n = t && t.precision;
      n == null ? n = _e(e.value) || 0 : n === "auto" && (n = this._cfg.intervalPrecision);
      var i = w(e.value, n, !0);
      return We(i);
    }, r.type = "interval", r;
  })(T)
);
T.registerClass(C);
var Vt = function(a, r, e, t) {
  for (; e < t; ) {
    var n = e + t >>> 1;
    a[n][1] < r ? e = n + 1 : t = n;
  }
  return e;
}, He = (
  /** @class */
  (function(a) {
    W(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "time", t.parse = r.parse, t._locale = e.locale, t._useUTC = e.useUTC, t._interval = 0;
      var n = De(t, e), i = le(t, n, null);
      return t.brk = i.brk, t;
    }
    return r.prototype.getLabel = function(e) {
      return $e(e.value, ke[et(z(this._minLevelUnit))] || ke.second, this._useUTC, this._locale);
    }, r.prototype.getFormattedLabel = function(e, t, n) {
      return tt(e, t, n, this._locale, this._useUTC);
    }, r.prototype.getTicks = function(e) {
      e = e || {};
      var t = this._interval, n = J(this), i = S(), s = this.brk, u = i && s, c = [];
      if (!t)
        return c;
      var v = this._useUTC;
      if (u && e.breakTicks === "only_break")
        return S().addBreaksToTicks(c, s.breaks, n), c;
      c = zt(this._minLevelUnit, this._approxInterval, v, n, Ke(this), s);
      var h = M.length - 1, o = 0;
      return Ce(c, function(f) {
        f.time && (h = Math.min(h, q(M, f.time.upperTimeUnit)), o = Math.max(o, f.time.level));
      }), u && S().pruneTicksByBreak(e.pruneByBreak, c, s.breaks, function(f) {
        return f.value;
      }, this._approxInterval, n), u && e.breakTicks !== "none" && S().addBreaksToTicks(c, s.breaks, n, function(f) {
        for (var _ = Math.max(q(M, R(f.vmin, v)), q(M, R(f.vmax, v))), m = 0, l = 0; l < M.length; l++)
          if (!Xe(M[l], f.vmin, f.vmax, v)) {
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
      return ve(this, e, j(this), this._interval);
    }, r.prototype.setTimeInterval = function(e) {
      this._interval = e.interval, this._approxInterval = e.approxInterval, this._minLevelUnit = e.minLevelUnit;
    }, r.parse = function(e) {
      return rt(e) ? Math.round(e) : +at(e);
    }, r.type = "time", r;
  })(T)
), H = [
  // Format                           interval
  ["second", Ie],
  ["minute", Fe],
  ["hour", Z],
  ["quarter-day", Z * 6],
  ["half-day", Z * 12],
  ["day", O * 1.2],
  ["half-week", O * 3.5],
  ["week", O * 7],
  ["month", O * 31],
  ["quarter", O * 95],
  ["half-year", Oe / 2],
  ["year", Oe]
  // 1Y
];
function Xe(a, r, e, t) {
  return ne(new Date(r), a, t).getTime() === ne(new Date(e), a, t).getTime();
}
function Rt(a, r) {
  return a /= O, a > 16 ? 16 : a > 7.5 ? 7 : a > 3.5 ? 4 : a > 1.5 ? 2 : 1;
}
function Kt(a) {
  var r = 30 * O;
  return a /= r, a > 6 ? 6 : a > 3 ? 3 : a > 2 ? 2 : 1;
}
function Gt(a) {
  return a /= Z, a > 12 ? 12 : a > 6 ? 6 : a > 3.5 ? 4 : a > 2 ? 2 : 1;
}
function ye(a, r) {
  return a /= r ? Fe : Ie, a > 30 ? 30 : a > 20 ? 20 : a > 15 ? 15 : a > 10 ? 10 : a > 5 ? 5 : a > 2 ? 2 : 1;
}
function Ht(a) {
  return ot(lt(a, !0), 1);
}
function Xt(a, r, e) {
  var t = Math.max(0, q(M, r) - 1);
  return ne(new Date(a), M[t], e).getTime();
}
function Yt(a, r) {
  var e = /* @__PURE__ */ new Date(0);
  e[a](1);
  var t = e.getTime();
  e[a](1 + r);
  var n = e.getTime() - t;
  return function(i, s) {
    return Math.max(0, Math.round((s - i) / n));
  };
}
function zt(a, r, e, t, n, i) {
  var s = 3e3, u = nt, c = 0;
  function v(d, g, A, L, P, N, D) {
    for (var V = Yt(P, d), p = g, b = new Date(p); p < A && p <= t[1]; ) {
      if (D.push({
        value: p
      }), c++ > s) {
        process.env.NODE_ENV !== "production" && Ue('Exceed safe limit in TimeScale["getTicks"].');
        break;
      }
      if (b[P](b[L]() + d), p = b.getTime(), i) {
        var E = i.calcNiceTickMultiple(p, V);
        E > 0 && (b[P](b[L]() + E * d), p = b.getTime());
      }
    }
    D.push({
      value: p,
      // extent[1] should be added; deduplication will be performed later.
      notAdd: p > t[1]
    });
  }
  function h(d, g, A) {
    var L = [], P = !g.length;
    if (!Xe(z(d), t[0], t[1], e)) {
      P && (g = [{
        value: Xt(t[0], d, e)
      }, {
        value: t[1]
      }]);
      for (var N = 0; N < g.length - 1; N++) {
        var D = g[N].value, V = g[N + 1].value;
        if (D !== V) {
          var p = void 0, b = void 0, E = void 0, ge = !1;
          switch (d) {
            case "year":
              p = Math.max(1, Math.round(r / O / 365)), b = Ot(e), E = St(e);
              break;
            case "half-year":
            case "quarter":
            case "month":
              p = Kt(r), b = kt(e), E = Et(e);
              break;
            case "week":
            // PENDING If week is added. Ignore day.
            case "half-week":
            case "day":
              p = Rt(r), b = bt(e), E = _t(e), ge = !0;
              break;
            case "half-day":
            case "quarter-day":
            case "hour":
              p = Gt(r), b = mt(e), E = gt(e);
              break;
            case "minute":
              p = ye(r, !0), b = pt(e), E = dt(e);
              break;
            case "second":
              p = ye(r, !1), b = ft(e), E = ht(e);
              break;
            case "millisecond":
              p = Ht(r), b = ct(e), E = vt(e);
              break;
          }
          V >= t[0] && D <= t[1] && v(p, D, V, b, E, ge, L), d === "year" && A.length > 1 && N === 0 && A.unshift({
            value: A[0].value - p
          });
        }
      }
      for (var N = 0; N < L.length; N++)
        A.push(L[N]);
    }
  }
  for (var o = [], f = [], _ = 0, m = 0, l = 0; l < u.length; ++l) {
    var k = z(u[l]);
    if (it(u[l])) {
      h(u[l], o[o.length - 1] || [], f);
      var B = u[l + 1] ? z(u[l + 1]) : null;
      if (k !== B) {
        if (f.length) {
          m = _, f.sort(function(d, g) {
            return d.value - g.value;
          });
          for (var I = [], y = 0; y < f.length; ++y) {
            var F = f[y].value;
            (y === 0 || f[y - 1].value !== F) && (I.push(f[y]), F >= t[0] && F <= t[1] && _++);
          }
          var $ = n / r;
          if (_ > $ * 1.5 && m > $ / 1.5 || (o.push(I), _ > $ || a === u[l]))
            break;
        }
        f = [];
      }
    }
  }
  for (var ee = Ee(Q(o, function(d) {
    return Ee(d, function(g) {
      return g.value >= t[0] && g.value <= t[1] && !g.notAdd;
    });
  }), function(d) {
    return d.length > 0;
  }), qe = ee.length - 1, x = [], l = 0; l < ee.length; ++l)
    for (var te = ee[l], K = 0; K < te.length; ++K) {
      var fe = R(te[K].value, e);
      x.push({
        value: te[K].value,
        time: {
          level: qe - l,
          upperTimeUnit: fe,
          lowerTimeUnit: fe
        }
      });
    }
  st(x, ut, null), x.sort(function(d, g) {
    return d.value - g.value;
  });
  var he = x[0], pe = x[x.length - 1], de = R(t[0], e), me = R(t[1], e);
  return (!he || he.value > t[0]) && x.unshift({
    value: t[0],
    time: {
      level: 0,
      upperTimeUnit: de,
      lowerTimeUnit: de
    },
    notNice: !0
  }), (!pe || pe.value < t[1]) && x.push({
    value: t[1],
    time: {
      level: 0,
      upperTimeUnit: me,
      lowerTimeUnit: me
    },
    notNice: !0
  }), x;
}
var rr = function(a, r) {
  var e = a.getExtent();
  if (e[0] === e[1] && (e[0] -= O, e[1] += O), e[1] === -1 / 0 && e[0] === 1 / 0) {
    var t = /* @__PURE__ */ new Date();
    e[1] = +new Date(t.getFullYear(), t.getMonth(), t.getDate()), e[0] = e[1] - O;
  }
  a.setExtent(e[0], e[1]);
  var n = Dt(r.splitNumber, 10), i = Ke(a) / n, s = r.minInterval, u = r.maxInterval;
  s != null && i < s && (i = s), u != null && i > u && (i = u);
  var c = H.length, v = Math.min(Vt(H, i, 0, c), c - 1), h = H[v][1], o = H[Math.max(v - 1, 0)][0];
  a.setTimeInterval({
    approxInterval: i,
    interval: h,
    minLevelUnit: o
  });
};
T.registerClass(He);
var X = 0, Y = 1, qt = 2, Ye = (
  /** @class */
  (function(a) {
    W(r, a);
    function r(e) {
      var t = a.call(this) || this;
      t.type = "log", t.parse = C.parse, t.base = e.logBase || 10;
      var n = [], i = [], s = t._lookup = {
        from: n,
        to: i
      };
      n[X] = n[Y] = i[X] = i[Y] = NaN, Pe(t, r.mapperMethods);
      var u = S(), c = e.breakOption, v = {
        lookup: s
      };
      return u && u.parseAxisBreakOptionInwardTransform(c, t, {
        noNegative: !0
      }, qt, v), t.powStub = new C({
        breakParsed: v.original
      }), t.intervalStub = new C({
        breakParsed: v.transformed
      }), Ve(t, t.intervalStub), t;
    }
    return r.prototype.getTicks = function(e) {
      var t = this.base, n = this.powStub, i = S(), s = this.intervalStub, u = s.getExtent(), c = n.getExtent(), v = {
        lookup: {
          from: u,
          to: c
        }
      };
      return Q(s.getTicks(e || {}), function(h) {
        var o = h.value, f = re(o, t, v), _;
        if (i) {
          var m = i.getTicksBreakOutwardTransform(this, h, j(n), this._lookup);
          m && (_ = m.vBreak, f = m.tickVal);
        }
        return {
          value: f,
          break: _
        };
      }, this);
    }, r.prototype.getMinorTicks = function(e) {
      return ve(
        this,
        e,
        j(this.powStub),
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
        return this.intervalStub.normalize(G(e, this.base));
      },
      scale: function(e) {
        return re(this.intervalStub.scale(e), this.base, null);
      },
      transformIn: function(e, t) {
        return e = G(e, this.base), t && t.depth === ue ? e : this.intervalStub.transformIn(e, t);
      },
      transformOut: function(e, t) {
        var n = t ? t.depth : null;
        return Ne.depth = n, Me.lookup = this._lookup, re(n === ue ? e : this.intervalStub.transformOut(e, Ne), this.base, Me);
      },
      contain: function(e) {
        return this.powStub.contain(e);
      },
      /**
       * NOTICE: The caller should ensure `start` and `end` are both non-negative.
       */
      setExtent: function(e, t) {
        this.setExtent2(se, e, t);
      },
      setExtent2: function(e, t, n) {
        if (!(!ie(t, n) || t <= 0 || n <= 0)) {
          var i = xe, s = xe;
          if (e === se) {
            var u = this._lookup;
            i = u.to, s = u.from;
          }
          this.powStub.setExtent2(e, i[X] = t, i[Y] = n);
          var c = this.base;
          this.intervalStub.setExtent2(e, s[X] = G(t, c), s[Y] = G(n, c));
        }
      },
      getFilter: function() {
        return {
          g: 0
        };
      },
      sanitize: function(e, t) {
        return ie(t[0], t[1]) && Tt(e) && e <= 0 && (e = t[0]), e;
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
T.registerClass(Ye);
var Ne = {}, Me = {}, xe = [], Zt = {
  value: 1,
  category: 1,
  time: 1,
  log: 1
}, ze = Mt();
function ar(a) {
  var r = a.get("type");
  return (
    // In ec option, `xxxAxis.type` may be undefined.
    (r == null || !yt(Zt, r) && !T.getClass(r)) && (r = "value"), r
  );
}
function nr(a, r, e) {
  var t = S(), n;
  switch (t && (n = Wt(a, r)), r) {
    case "category":
      return new Ge({
        ordinalMeta: a.getOrdinalMeta ? a.getOrdinalMeta() : a.getCategories(),
        extent: wt()
      });
    case "time":
      return new He({
        locale: a.ecModel.getLocaleModel(),
        useUTC: a.ecModel.get("useUTC"),
        breakOption: n
      });
    case "log":
      return new Ye({
        logBase: a.get("logBase"),
        breakOption: n
      });
    case "value":
      return new C({
        breakOption: n
      });
    default:
      return new (T.getClass(r) || C)({});
  }
}
function ir(a, r, e) {
  var t = a.getExtentUnsafe(se, null), n = t[0], i = t[1];
  return ie(n, i) ? n === r || i === r ? Jt : n < r && i > r ? jt : Be : Be;
}
var jt = 1, Jt = 2, Be = 3;
function sr(a) {
  ze(a).noOnMyZero = !0;
}
function ur(a) {
  return ze(a).noOnMyZero;
}
function or(a) {
  var r = a.getLabelModel().get("formatter");
  if (a.type === "time") {
    var e = xt(r);
    return function(n, i) {
      return a.scale.getFormattedLabel(n, i, e);
    };
  } else {
    if (oe(r))
      return function(n) {
        var i = a.scale.getLabel(n), s = r.replace("{value}", i ?? "");
        return s;
      };
    if (Bt(r)) {
      if (a.type === "category")
        return function(n, i) {
          return r(
            we(a, n),
            n.value - a.scale.getExtent()[0],
            null
            // Using `null` just for backward compat.
          );
        };
      var t = S();
      return function(n, i) {
        var s = null;
        return t && (s = t.makeAxisLabelFormatterParamBreak(s, n.break)), r(we(a, n), i, s);
      };
    } else
      return function(n) {
        return a.scale.getLabel(n);
      };
  }
}
function we(a, r) {
  var e = a.scale;
  return ce(e) ? e.getLabel(r) : r.value;
}
function Qt(a) {
  var r = a.get("interval");
  return r ?? "auto";
}
function lr(a) {
  return a.type === "category" && Qt(a.getLabelModel()) === 0;
}
function cr(a, r) {
  var e = {};
  return Ce(a.mapDimensionsAll(r), function(t) {
    e[It(a, t)] = !0;
  }), At(e);
}
function vr(a) {
  return a === "middle" || a === "center";
}
function fr(a) {
  return a.getShallow("show");
}
function Wt(a, r, e) {
  var t = a.get("breaks", !0);
  if (t != null) {
    if (!S()) {
      process.env.NODE_ENV !== "production" && Se('Must `import {AxisBreak} from "echarts/features.js"; use(AxisBreak);` first if using breaks option.');
      return;
    }
    if (!$t(r)) {
      if (process.env.NODE_ENV !== "production") {
        var n = a instanceof Nt ? " " + a.type + "[" + a.componentIndex + "]" : "";
        Se("Axis" + n + " does not support break.");
      }
      return;
    }
    return t;
  }
}
function $t(a) {
  return a !== "category";
}
function hr(a, r, e, t, n, i) {
  var s = Ut(a), u = s ? a.intervalStub : a;
  if (u.setExtent(t[0], t[1]), s) {
    var c = a.powStub, v = {
      depth: ue
    }, h = a.transformOut(t[0], v), o = a.transformOut(t[1], v), f = Ct(e, t);
    r[0] && !f[0] && (h = n[0]), r[1] && !f[1] && (o = n[1]), c.setExtent(h, o);
  }
  u.setConfig(i);
}
function pr(a, r) {
  return ce(a) ? a.getRawOrdinalNumber(r.value) : r.value;
}
function dr(a, r) {
  return ce(a) && !!r.get("boundaryGap");
}
export {
  Zt as A,
  C as I,
  Ye as L,
  Te as O,
  Be as S,
  we as a,
  nr as b,
  rr as c,
  ar as d,
  vr as e,
  ir as f,
  pr as g,
  ur as h,
  dr as i,
  Qt as j,
  lr as k,
  sr as l,
  or as m,
  cr as n,
  Wt as r,
  fr as s,
  hr as u
};
