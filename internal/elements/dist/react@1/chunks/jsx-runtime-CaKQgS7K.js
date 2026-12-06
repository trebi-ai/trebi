import { g as v } from "./_commonjsHelpers-ByX85dGu.js";
import { r as y } from "./index-DafPdHBf.js";
var i = { exports: {} }, t = {};
var m;
function E() {
  if (m) return t;
  m = 1;
  var a = y(), R = /* @__PURE__ */ Symbol.for("react.element"), x = /* @__PURE__ */ Symbol.for("react.fragment"), c = Object.prototype.hasOwnProperty, l = a.__SECRET_INTERNALS_DO_NOT_USE_OR_YOU_WILL_BE_FIRED.ReactCurrentOwner, d = { key: !0, ref: !0, __self: !0, __source: !0 };
  function s(o, r, f) {
    var e, n = {}, u = null, p = null;
    f !== void 0 && (u = "" + f), r.key !== void 0 && (u = "" + r.key), r.ref !== void 0 && (p = r.ref);
    for (e in r) c.call(r, e) && !d.hasOwnProperty(e) && (n[e] = r[e]);
    if (o && o.defaultProps) for (e in r = o.defaultProps, r) n[e] === void 0 && (n[e] = r[e]);
    return { $$typeof: R, type: o, key: u, ref: p, props: n, _owner: l.current };
  }
  return t.Fragment = x, t.jsx = s, t.jsxs = s, t;
}
var _;
function O() {
  return _ || (_ = 1, i.exports = E()), i.exports;
}
var j = O();
const k = /* @__PURE__ */ v(j);
export {
  j,
  k as r
};
