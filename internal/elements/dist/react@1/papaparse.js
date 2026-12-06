import { g as ye } from "./chunks/_commonjsHelpers-ByX85dGu.js";
var re = { exports: {} };
var ke = re.exports, pe;
function Ee() {
  return pe || (pe = 1, (function(ge, ve) {
    ((oe, S) => {
      ge.exports = S();
    })(ke, function oe() {
      var S = typeof self < "u" ? self : typeof window < "u" ? window : S !== void 0 ? S : {}, H = !S.document && !!S.postMessage, ie = S.IS_PAPA_WORKER || !1, X = {}, _e = 0, u = {};
      function ue(t) {
        return t.charCodeAt(0) === 65279 ? t.slice(1) : t;
      }
      function N(t) {
        this._handle = null, this._finished = !1, this._completed = !1, this._halted = !1, this._input = null, this._baseIndex = 0, this._partialLine = "", this._rowCount = 0, this._start = 0, this._nextChunk = null, this.isFirstChunk = !0, this._completeResults = { data: [], errors: [], meta: {} }, function(e) {
          var r = se(e);
          r.chunkSize = parseInt(r.chunkSize), e.step || e.chunk || (r.chunkSize = null), this._handle = new he(r), (this._handle.streamer = this)._config = r;
        }.call(this, t), this.parseChunk = function(e, r) {
          var s = parseInt(this._config.skipFirstNLines) || 0;
          if (this.isFirstChunk && 0 < s) {
            let g = this._config.newline;
            g || (i = this._config.quoteChar || '"', g = this._handle.guessLineEndings(e, i)), e = [...e.split(g).slice(s)].join(g);
          }
          this.isFirstChunk && R(this._config.beforeFirstChunk) && (i = this._config.beforeFirstChunk(e)) !== void 0 && (e = i), this.isFirstChunk = !1, this._halted = !1;
          var s = this._partialLine + e, i = (this._partialLine = "", this._handle.parse(s, this._baseIndex, !this._finished));
          if (!this._handle.paused() && !this._handle.aborted()) {
            if (e = i.meta.cursor, s = (this._finished || (this._partialLine = s.substring(e - this._baseIndex), this._baseIndex = e), i && i.data && (this._rowCount += i.data.length), this._finished || this._config.preview && this._rowCount >= this._config.preview), ie) S.postMessage({ results: i, workerId: u.WORKER_ID, finished: s });
            else if (R(this._config.chunk) && !r) {
              if (this._config.chunk(i, this._handle), this._handle.paused() || this._handle.aborted()) return void (this._halted = !0);
              this._completeResults = i = void 0;
            }
            return this._config.step || this._config.chunk || (this._completeResults.data = this._completeResults.data.concat(i.data), this._completeResults.errors = this._completeResults.errors.concat(i.errors), this._completeResults.meta = i.meta), this._completed || !s || !R(this._config.complete) || i && i.meta.aborted || (this._config.complete(this._completeResults, this._input), this._completed = !0), s || i && i.meta.paused || this._nextChunk(), i;
          }
          this._halted = !0;
        }, this._sendError = function(e) {
          R(this._config.error) ? this._config.error(e) : ie && this._config.error && S.postMessage({ workerId: u.WORKER_ID, error: e, finished: !1 });
        };
      }
      function V(t) {
        var e;
        (t = t || {}).chunkSize || (t.chunkSize = u.RemoteChunkSize), N.call(this, t), this._nextChunk = H ? function() {
          this._readChunk(), this._chunkLoaded();
        } : function() {
          this._readChunk();
        }, this.stream = function(r) {
          this._input = r, this._nextChunk();
        }, this._readChunk = function() {
          if (this._finished) this._chunkLoaded();
          else {
            if (e = new XMLHttpRequest(), this._config.withCredentials && (e.withCredentials = this._config.withCredentials), H || (e.onload = B(this._chunkLoaded, this), e.onerror = B(this._chunkError, this)), e.ontimeout = B(this._chunkTimeout, this), e.open(this._config.downloadRequestBody ? "POST" : "GET", this._input, !H), this._config.downloadTimeout && !H && (e.timeout = this._config.downloadTimeout), this._config.downloadRequestHeaders) {
              var r, s = this._config.downloadRequestHeaders;
              for (r in s) e.setRequestHeader(r, s[r]);
            }
            var i;
            this._config.chunkSize && (i = this._start + this._config.chunkSize - 1, e.setRequestHeader("Range", "bytes=" + this._start + "-" + i));
            try {
              e.send(this._config.downloadRequestBody);
            } catch (g) {
              this._chunkError(g.message);
            }
            H && e.status === 0 && this._chunkError();
          }
        }, this._chunkLoaded = function() {
          e.readyState === 4 && (e.status < 200 || 400 <= e.status ? this._chunkError() : (this._start += this._config.chunkSize || e.responseText.length, this._finished = !this._config.chunkSize || this._start >= ((r) => (r = r.getResponseHeader("Content-Range")) !== null ? parseInt(r.substring(r.lastIndexOf("/") + 1)) : -1)(e), this.parseChunk(e.responseText)));
        }, this._chunkError = function(r) {
          r = e.statusText || r, this._sendError(new Error(r));
        }, this._chunkTimeout = function() {
          this._chunkError("Request timed out after " + this._config.downloadTimeout + "ms");
        };
      }
      function ee(t) {
        (t = t || {}).chunkSize || (t.chunkSize = u.LocalChunkSize), N.call(this, t);
        var e, r, s = typeof FileReader < "u";
        this.stream = function(i) {
          this._input = i, r = i.slice || i.webkitSlice || i.mozSlice, s ? ((e = new FileReader()).onload = B(this._chunkLoaded, this), e.onerror = B(this._chunkError, this)) : e = new FileReaderSync(), this._nextChunk();
        }, this._nextChunk = function() {
          this._finished || this._config.preview && !(this._rowCount < this._config.preview) || this._readChunk();
        }, this._readChunk = function() {
          var i = this._input, g = (this._config.chunkSize && (g = Math.min(this._start + this._config.chunkSize, this._input.size), i = r.call(i, this._start, g)), e.readAsText(i, this._config.encoding));
          s || this._chunkLoaded({ target: { result: g } });
        }, this._chunkLoaded = function(i) {
          this._start += this._config.chunkSize, this._finished = !this._config.chunkSize || this._start >= this._input.size, this.parseChunk(i.target.result);
        }, this._chunkError = function() {
          this._sendError(e.error);
        };
      }
      function J(t) {
        var e;
        N.call(this, t = t || {}), this.stream = function(r) {
          return e = r, this._nextChunk();
        }, this._nextChunk = function() {
          var r, s;
          if (!this._finished) return r = this._config.chunkSize, e = r ? (s = e.substring(0, r), e.substring(r)) : (s = e, ""), this._finished = !e, this.parseChunk(s);
        };
      }
      function te(t) {
        N.call(this, t = t || {});
        var e = [], r = !0, s = !1;
        this.pause = function() {
          N.prototype.pause.apply(this, arguments), this._input.pause();
        }, this.resume = function() {
          N.prototype.resume.apply(this, arguments), this._input.resume();
        }, this.stream = function(i) {
          this._input = i, this._input.on("data", this._streamData), this._input.on("end", this._streamEnd), this._input.on("error", this._streamError);
        }, this._checkIsFinished = function() {
          s && e.length === 1 && (this._finished = !0);
        }, this._nextChunk = function() {
          this._checkIsFinished(), e.length ? this.parseChunk(e.shift()) : r = !0;
        }, this._streamData = B(function(i) {
          try {
            e.push(typeof i == "string" ? i : i.toString(this._config.encoding)), r && (r = !1, this._checkIsFinished(), this.parseChunk(e.shift()));
          } catch (g) {
            this._streamError(g);
          }
        }, this), this._streamError = B(function(i) {
          this._streamCleanUp(), this._sendError(i);
        }, this), this._streamEnd = B(function() {
          this._streamCleanUp(), s = !0, this._streamData("");
        }, this), this._streamCleanUp = B(function() {
          this._input.removeListener("data", this._streamData), this._input.removeListener("end", this._streamEnd), this._input.removeListener("error", this._streamError);
        }, this);
      }
      function he(t) {
        var e, r, s, i, g = Math.pow(2, 53), I = -g, M = /^\s*-?(\d+\.?|\.\d+|\d+\.\d+)([eE][-+]?\d+)?\s*$/, z = /^((\d{4}-[01]\d-[0-3]\dT[0-2]\d:[0-5]\d:[0-5]\d\.\d+([+-][0-2]\d:[0-5]\d|Z))|(\d{4}-[01]\d-[0-3]\dT[0-2]\d:[0-5]\d:[0-5]\d([+-][0-2]\d:[0-5]\d|Z))|(\d{4}-[01]\d-[0-3]\dT[0-2]\d:[0-5]\d([+-][0-2]\d:[0-5]\d|Z)))$/, y = this, A = 0, a = 0, D = !1, d = !1, f = [], n = { data: [], errors: [], meta: {} };
        function x(p) {
          return t.skipEmptyLines === "greedy" ? p.join("").trim() === "" : p.length === 1 && p[0].length === 0;
        }
        function k() {
          if (n && s && (F("Delimiter", "UndetectableDelimiter", "Unable to auto-detect delimiting character; defaulted to '" + u.DefaultDelimiter + "'"), s = !1), t.skipEmptyLines && (n.data = n.data.filter(function(o) {
            return !x(o);
          })), v()) {
            let o = function(b) {
              f.push(b);
            };
            if (n) if (Array.isArray(n.data[0])) {
              for (var p = 0; v() && p < n.data.length; p++) n.data[p].forEach(o);
              n.data.splice(0, 1);
            } else n.data.forEach(o);
          }
          function c(o, b) {
            for (var C = t.header ? {} : [], m = 0; m < o.length; m++) {
              var _ = m, l = o[m], l = ((P, h) => ((E) => (t.dynamicTypingFunction && t.dynamicTyping[E] === void 0 && (t.dynamicTyping[E] = t.dynamicTypingFunction(E)), (t.dynamicTyping[E] || t.dynamicTyping) === !0))(P) ? h === "true" || h === "TRUE" || h !== "false" && h !== "FALSE" && (((E) => {
                if (M.test(E) && (E = parseFloat(E), I < E && E < g))
                  return 1;
              })(h) ? parseFloat(h) : z.test(h) ? new Date(h) : h === "" ? null : h) : h)(_ = t.header ? m >= f.length ? "__parsed_extra" : f[m] : _, l = t.transform ? t.transform(l, _) : l);
              _ === "__parsed_extra" ? (C[_] = C[_] || [], C[_].push(l)) : C[_] = l;
            }
            return t.header && (m > f.length ? F("FieldMismatch", "TooManyFields", "Too many fields: expected " + f.length + " fields but parsed " + m, a + b) : m < f.length && F("FieldMismatch", "TooFewFields", "Too few fields: expected " + f.length + " fields but parsed " + m, a + b)), C;
          }
          var w;
          n && (t.header || t.dynamicTyping || t.transform) && (w = 1, !n.data.length || Array.isArray(n.data[0]) ? (n.data = n.data.map(c), w = n.data.length) : n.data = c(n.data, 0), t.header && n.meta && (n.meta.fields = f), a += w);
        }
        function v() {
          return t.header && f.length === 0;
        }
        function F(p, c, w, o) {
          p = { type: p, code: c, message: w }, o !== void 0 && (p.row = o), n.errors.push(p);
        }
        R(t.step) && (i = t.step, t.step = function(p) {
          n = p, v() ? k() : (k(), n.data.length !== 0 && (A += p.data.length, t.preview && A > t.preview ? r.abort() : (n.data = n.data[0], i(n, y))));
        }), this.parse = function(p, c, w) {
          var o = t.quoteChar || '"', o = (t.newline || (t.newline = this.guessLineEndings(p, o)), s = !1, t.delimiter ? R(t.delimiter) && (t.delimiter = t.delimiter(p), n.meta.delimiter = t.delimiter) : ((o = ((b, C, m, _, l) => {
            var P, h, E, W;
            l = l || [",", "	", "|", ";", u.RECORD_SEP, u.UNIT_SEP];
            for (var $ = 0; $ < l.length; $++) {
              for (var j, Z = l[$], T = 0, q = 0, O = 0, L = (E = void 0, new ne({ comments: _, delimiter: Z, newline: C, preview: 10 }).parse(b)), K = 0; K < L.data.length; K++) m && x(L.data[K]) ? O++ : (j = L.data[K].length, q += j, E === void 0 ? E = j : 0 < j && (T += Math.abs(j - E), E = j));
              0 < L.data.length && (q /= L.data.length - O), 1.99 < q && (h === void 0 || T < h || T === h && W < q) && (h = T, P = Z, W = q);
            }
            return { successful: !!(t.delimiter = P), bestDelimiter: P };
          })(p, t.newline, t.skipEmptyLines, t.comments, t.delimitersToGuess)).successful ? t.delimiter = o.bestDelimiter : (s = !0, t.delimiter = u.DefaultDelimiter), n.meta.delimiter = t.delimiter), se(t));
          return o.header = v(), t.preview && t.header && o.preview++, e = p, r = new ne(o), n = r.parse(e, c, w), k(), D ? { meta: { paused: !0 } } : n || { meta: { paused: !1 } };
        }, this.paused = function() {
          return D;
        }, this.pause = function() {
          D = !0, r.abort(), e = R(t.chunk) ? "" : e.substring(r.getCharIndex());
        }, this.resume = function() {
          y.streamer._halted ? (D = !1, y.streamer.parseChunk(e, !0)) : setTimeout(y.resume, 3);
        }, this.aborted = function() {
          return d;
        }, this.abort = function() {
          d = !0, r.abort(), n.meta.aborted = !0, R(t.complete) && t.complete(n), e = "";
        }, this.guessLineEndings = function(b, o) {
          b = b.substring(0, 1048576);
          var o = new RegExp(Y(o) + "([^]*?)" + Y(o), "gm"), w = (b = b.replace(o, "")).split("\r"), o = b.split(`
`), b = 1 < o.length && o[0].length < w[0].length;
          if (w.length === 1 || b) return `
`;
          for (var C = 0, m = 0; m < w.length; m++) w[m][0] === `
` && C++;
          return C >= w.length / 2 ? `\r
` : "\r";
        };
      }
      function Y(t) {
        return t.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      }
      function ne(t) {
        var e = (t = t || {}).delimiter, r = t.newline, s = t.comments, i = t.step, g = t.preview, I = t.fastMode, M = null, z = !1, y = t.quoteChar == null ? '"' : t.quoteChar, A = y;
        if (t.escapeChar !== void 0 && (A = t.escapeChar), (typeof e != "string" || -1 < u.BAD_DELIMITERS.indexOf(e)) && (e = ","), s === e) throw new Error("Comment character same as delimiter");
        s === !0 ? s = "#" : (typeof s != "string" || -1 < u.BAD_DELIMITERS.indexOf(s)) && (s = !1), r !== `
` && r !== "\r" && r !== `\r
` && (r = `
`);
        var a = 0, D = !1;
        this.parse = function(d, f, n) {
          if (typeof d != "string") throw new Error("Input must be a string");
          var x = d.length, k = e.length, v = r.length, F = s.length, p = R(i), c = [], w = [], o = [], b = a = 0;
          if (!d) return T();
          if (I || I !== !1 && d.indexOf(y) === -1) {
            for (var C = d.split(r), m = 0; m < C.length; m++) {
              if (o = C[m], a += o.length, m !== C.length - 1) a += r.length;
              else if (n) return T();
              if (!s || o.substring(0, F) !== s) {
                if (p) {
                  if (c = [], W(o.split(e)), q(), D) return T();
                } else W(o.split(e));
                if (g && g <= m) return c = c.slice(0, g), T(!0);
              }
            }
            return T();
          }
          for (var _ = d.indexOf(e, a), l = d.indexOf(r, a), P = new RegExp(Y(A) + Y(y), "g"), h = d.indexOf(y, a); ; ) if (d[a] === y) for (h = a, a++; ; ) {
            if ((h = d.indexOf(y, h + 1)) === -1) return n || w.push({ type: "Quotes", code: "MissingQuotes", message: "Quoted field unterminated", row: c.length, index: a }), j();
            if (h === x - 1) return j(d.substring(a, h).replace(P, y));
            if (y === A && d[h + 1] === A) h++;
            else if (y === A || h === 0 || d[h - 1] !== A) {
              _ !== -1 && _ < h + 1 && (_ = d.indexOf(e, h + 1));
              var E = $((l = l !== -1 && l < h + 1 ? d.indexOf(r, h + 1) : l) === -1 ? _ : Math.min(_, l));
              if (d.substr(h + 1 + E, k) === e) {
                o.push(d.substring(a, h).replace(P, y)), d[a = h + 1 + E + k] !== y && (h = d.indexOf(y, a)), _ !== -1 && _ < a && (_ = d.indexOf(e, a)), l !== -1 && l < a && (l = d.indexOf(r, a));
                break;
              }
              if (E = $(l), d.substring(h + 1 + E, h + 1 + E + v) === r) {
                if (o.push(d.substring(a, h).replace(P, y)), Z(h + 1 + E + v), _ !== -1 && _ < a && (_ = d.indexOf(e, a)), h = d.indexOf(y, a), p && (q(), D)) return T();
                if (g && c.length >= g) return T(!0);
                break;
              }
              w.push({ type: "Quotes", code: "InvalidQuotes", message: "Trailing quote on quoted field is malformed", row: c.length, index: a }), h++;
            }
          }
          else if (s && o.length === 0 && d.substring(a, a + F) === s) {
            if (l === -1) return T();
            a = l + v, l = d.indexOf(r, a), _ !== -1 && _ < a && (_ = d.indexOf(e, a));
          } else if (_ !== -1 && (_ < l || l === -1)) o.push(d.substring(a, _)), a = _ + k, _ = d.indexOf(e, a);
          else {
            if (l === -1) break;
            if (o.push(d.substring(a, l)), Z(l + v), p && (q(), D)) return T();
            if (g && c.length >= g) return T(!0);
          }
          return j();
          function W(O) {
            c.push(O), b = a;
          }
          function $(O) {
            var L = 0;
            return L = O !== -1 && (O = d.substring(h + 1, O)) && O.trim() === "" ? O.length : L;
          }
          function j(O) {
            return n || (O === void 0 && (O = d.substring(a)), o.push(O), a = x, W(o), p && q()), T();
          }
          function Z(O) {
            a = O, W(o), o = [], l = d.indexOf(r, a);
          }
          function T(O) {
            if (t.header && !f && c.length && !z) {
              var L = c[0], K = /* @__PURE__ */ Object.create(null), ae = new Set(L);
              let fe = !1;
              for (let Q = 0; Q < L.length; Q++) {
                let U = ue(L[Q]);
                if (K[U = R(t.transformHeader) ? t.transformHeader(U, Q) : U]) {
                  let G, ce = K[U];
                  for (; G = U + "_" + ce, ce++, ae.has(G); ) ;
                  ae.add(G), L[Q] = G, K[U]++, fe = !0, (M = M === null ? {} : M)[G] = U;
                } else K[U] = 1, L[Q] = U;
                ae.add(U);
              }
              fe && console.warn("Duplicate headers found and renamed."), z = !0;
            }
            return { data: c, errors: w, meta: { delimiter: e, linebreak: r, aborted: D, truncated: !!O, cursor: b + (f || 0), renamedHeaders: M } };
          }
          function q() {
            i(T()), c = [], w = [];
          }
        }, this.abort = function() {
          D = !0;
        }, this.getCharIndex = function() {
          return a;
        };
      }
      function me(t) {
        var e = t.data, r = X[e.workerId], s = !1;
        if (e.error) r.userError(e.error, e.file);
        else if (e.results && e.results.data) {
          var i = { abort: function() {
            s = !0, de(e.workerId, { data: [], errors: [], meta: { aborted: !0 } });
          }, pause: le, resume: le };
          if (R(r.userStep)) {
            for (var g = 0; g < e.results.data.length && (r.userStep({ data: e.results.data[g], errors: e.results.errors, meta: e.results.meta }, i), !s); g++) ;
            delete e.results;
          } else R(r.userChunk) && (r.userChunk(e.results, i, e.file), delete e.results);
        }
        e.finished && !s && de(e.workerId, e.results);
      }
      function de(t, e) {
        var r = X[t];
        R(r.userComplete) && r.userComplete(e), r.terminate(), delete X[t];
      }
      function le() {
        throw new Error("Not implemented.");
      }
      function se(t) {
        if (typeof t != "object" || t === null) return t;
        var e, r = Array.isArray(t) ? [] : {};
        for (e in t) r[e] = se(t[e]);
        return r;
      }
      function B(t, e) {
        return function() {
          t.apply(e, arguments);
        };
      }
      function R(t) {
        return typeof t == "function";
      }
      return u.parse = function(t, e) {
        var r = (e = e || {}).dynamicTyping || !1;
        if (R(r) && (e.dynamicTypingFunction = r, r = {}), e.dynamicTyping = r, e.transform = !!R(e.transform) && e.transform, e.downloadTimeout !== void 0) {
          var r = parseInt(e.downloadTimeout);
          if (isNaN(r)) throw new Error("Config downloadTimeout value (" + e.downloadTimeout + ") not parsable by parseInt(val).");
          e.downloadTimeout = r;
        }
        if (!e.worker || !u.WORKERS_SUPPORTED) return r = null, u.NODE_STREAM_INPUT, typeof t == "string" ? (t = ue(t), r = new (e.download ? V : J)(e)) : t.readable === !0 && R(t.read) && R(t.on) ? r = new te(e) : (S.File && t instanceof File || t instanceof Object) && (r = new ee(e)), r.stream(t);
        (r = (() => {
          var s;
          return !!u.WORKERS_SUPPORTED && (s = (() => {
            var i = S.URL || S.webkitURL || null, g = oe.toString();
            return u.BLOB_URL || (u.BLOB_URL = i.createObjectURL(new Blob(["var global = (function() { if (typeof self !== 'undefined') { return self; } if (typeof window !== 'undefined') { return window; } if (typeof global !== 'undefined') { return global; } return {}; })(); global.IS_PAPA_WORKER=true; ", "(", g, ")();"], { type: "text/javascript" })));
          })(), (s = new S.Worker(s)).onmessage = me, s.id = _e++, X[s.id] = s);
        })()).userStep = e.step, r.userChunk = e.chunk, r.userComplete = e.complete, r.userError = e.error, e.step = R(e.step), e.chunk = R(e.chunk), e.complete = R(e.complete), e.error = R(e.error), delete e.worker, r.postMessage({ input: t, config: e, workerId: r.id });
      }, u.unparse = function(t, e) {
        var r = !1, s = !0, i = ",", g = `\r
`, I = '"', M = I + I, z = !1, y = null, A = !1, a = ((() => {
          if (typeof e == "object") {
            if (typeof e.delimiter != "string" || u.BAD_DELIMITERS.filter(function(f) {
              return e.delimiter.indexOf(f) !== -1;
            }).length || (i = e.delimiter), typeof e.quotes != "boolean" && typeof e.quotes != "function" && !Array.isArray(e.quotes) || (r = e.quotes), typeof e.skipEmptyLines != "boolean" && typeof e.skipEmptyLines != "string" || (z = e.skipEmptyLines), typeof e.newline == "string" && (g = e.newline), typeof e.quoteChar == "string" && (I = e.quoteChar, M = I + I), typeof e.header == "boolean" && (s = e.header), Array.isArray(e.columns)) {
              if (e.columns.length === 0) throw new Error("Option columns is empty");
              y = e.columns;
            }
            e.escapeChar !== void 0 && (M = e.escapeChar + I), e.escapeFormulae instanceof RegExp ? A = e.escapeFormulae : typeof e.escapeFormulae == "boolean" && e.escapeFormulae && (A = /^[=+\-@\t\r].*$/);
          }
        })(), new RegExp(Y(I), "g"));
        if (typeof t == "string" && (t = JSON.parse(t)), Array.isArray(t)) {
          if (!t.length) return D(y, t, z);
          if (Array.isArray(t[0])) return D(null, t, z);
          if (typeof t[0] == "object") return D(y || Object.keys(t[0]), t, z);
        } else if (typeof t == "object") return typeof t.data == "string" && (t.data = JSON.parse(t.data)), Array.isArray(t.data) && (t.fields || (t.fields = t.meta && t.meta.fields || y), t.fields || (t.fields = Array.isArray(t.data[0]) ? t.fields : typeof t.data[0] == "object" ? Object.keys(t.data[0]) : []), Array.isArray(t.data[0]) || typeof t.data[0] == "object" || (t.data = [t.data])), D(t.fields || [], t.data || [], z);
        throw new Error("Unable to serialize unrecognized input");
        function D(f, n, x) {
          var k = "", v = (typeof f == "string" && (f = JSON.parse(f)), typeof n == "string" && (n = JSON.parse(n)), Array.isArray(f) && 0 < f.length), F = !Array.isArray(n[0]);
          if (v && s) {
            for (var p = 0; p < f.length; p++) 0 < p && (k += i), k += d(f[p], p);
            0 < n.length && (k += g);
          }
          for (var c = 0; c < n.length; c++) {
            var w = (v ? f : n[c]).length, o = !1, b = v ? Object.keys(n[c]).length === 0 : n[c].length === 0;
            if (x && !v && (o = x === "greedy" ? n[c].join("").trim() === "" : n[c].length === 1 && (n[c][0] == null || n[c][0].length === 0)), x === "greedy" && v) {
              for (var C = [], m = 0; m < w; m++) {
                var _ = F ? f[m] : m;
                C.push(n[c][_]);
              }
              o = C.join("").trim() === "";
            }
            if (!o) {
              for (var l = 0; l < w; l++) {
                0 < l && !b && (k += i);
                var P = v && F ? f[l] : l;
                k += d(n[c][P], l);
              }
              c < n.length - 1 && (!x || 0 < w && !b) && (k += g);
            }
          }
          return k;
        }
        function d(f, n) {
          var x, k, v;
          return f == null ? "" : f.constructor === Date ? isNaN(f.getTime()) ? "" : f.toISOString() : (v = !1, x = f.toString(), A && typeof f != "number" && typeof f != "bigint" && typeof f != "boolean" && A.test(x) && (f = x = "'" + x, v = !0), k = x.replace(a, M), (v = v || r === !0 || typeof r == "function" && r(f, n) || Array.isArray(r) && r[n] || ((F, p) => {
            for (var c = 0; c < p.length; c++) if (-1 < F.indexOf(p[c])) return !0;
            return !1;
          })(k, u.BAD_DELIMITERS) || -1 < k.indexOf(i) || -1 < x.indexOf(I) || k.charAt(0) === " " || k.charAt(k.length - 1) === " ") ? I + k + I : k);
        }
      }, u.RECORD_SEP = "", u.UNIT_SEP = "", u.BYTE_ORDER_MARK = "\uFEFF", u.BAD_DELIMITERS = ["\r", `
`, '"', u.BYTE_ORDER_MARK], u.WORKERS_SUPPORTED = !H && !!S.Worker, u.NODE_STREAM_INPUT = 1, u.LocalChunkSize = 10485760, u.RemoteChunkSize = 5242880, u.DefaultDelimiter = ",", u.Parser = ne, u.ParserHandle = he, u.NetworkStreamer = V, u.FileStreamer = ee, u.StringStreamer = J, u.ReadableStreamStreamer = te, ie && (S.onmessage = function(t) {
        t = t.data, u.WORKER_ID === void 0 && t && (u.WORKER_ID = t.workerId), typeof t.input == "string" ? S.postMessage({ workerId: u.WORKER_ID, results: u.parse(t.input, t.config), finished: !0 }) : (S.File && t.input instanceof File || t.input instanceof Object) && (t = u.parse(t.input, t.config)) && S.postMessage({ workerId: u.WORKER_ID, results: t, finished: !0 });
      }), (V.prototype = Object.create(N.prototype)).constructor = V, (ee.prototype = Object.create(N.prototype)).constructor = ee, (J.prototype = Object.create(J.prototype)).constructor = J, (te.prototype = Object.create(N.prototype)).constructor = te, u;
    });
  })(re)), re.exports;
}
var we = Ee();
const Re = /* @__PURE__ */ ye(we), {
  BAD_DELIMITERS: Se,
  BYTE_ORDER_MARK: Oe,
  ChunkStreamer: xe,
  DefaultDelimiter: Ce,
  LocalChunkSize: Te,
  NODE_STREAM_INPUT: Ie,
  Parser: De,
  ParserHandle: Ae,
  RECORD_SEP: Le,
  RemoteChunkSize: Fe,
  UNIT_SEP: Pe,
  WORKERS_SUPPORTED: Me,
  parse: ze,
  unparse: je
} = Re;
export {
  Se as BAD_DELIMITERS,
  Oe as BYTE_ORDER_MARK,
  xe as ChunkStreamer,
  Ce as DefaultDelimiter,
  Te as LocalChunkSize,
  Ie as NODE_STREAM_INPUT,
  De as Parser,
  Ae as ParserHandle,
  Le as RECORD_SEP,
  Fe as RemoteChunkSize,
  Pe as UNIT_SEP,
  Me as WORKERS_SUPPORTED,
  Re as default,
  ze as parse,
  je as unparse
};
