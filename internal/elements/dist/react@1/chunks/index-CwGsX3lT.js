import { u as o } from "./index-Oktrhk6z.js";
import { r as t, a as u } from "./index-C_rwqks3.js";
var a = Object.defineProperty, s = (e, r) => a(e, "name", { value: r, configurable: !0 }), f = u[" useInsertionEffect ".trim().toString()];
function c(e) {
  const r = t.useRef(e);
  return typeof f == "function" ? f(() => {
    r.current = e;
  }) : o(() => {
    r.current = e;
  }), t.useMemo(() => ((...n) => r.current?.(...n)), []);
}
s(c, "useCallbackRef");
export {
  c as u
};
