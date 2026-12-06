import { r as p } from "./index-C_rwqks3.js";
import { r as c } from "./index-C1RTlI6c.js";
import { c as f } from "./index-BSvZTj9C.js";
import { j as u } from "./jsx-runtime-CaKQgS7K.js";
var d = Object.defineProperty, v = (t, r) => d(t, "name", { value: r, configurable: !0 }), l = [
  "a",
  "button",
  "div",
  "form",
  "h2",
  "h3",
  "img",
  "input",
  "label",
  "li",
  "nav",
  "ol",
  "p",
  "select",
  "span",
  "svg",
  "ul"
], w = l.reduce((t, r) => {
  const e = f(`Primitive.${r}`), i = p.forwardRef((o, s) => {
    const { asChild: a, ...m } = o, n = a ? e : r;
    return typeof window < "u" && (window[/* @__PURE__ */ Symbol.for("radix-ui")] = !0), /* @__PURE__ */ u.jsx(n, { ...m, ref: s });
  });
  return i.displayName = `Primitive.${r}`, { ...t, [r]: i };
}, {});
function h(t, r) {
  t && c.flushSync(() => t.dispatchEvent(r));
}
v(h, "dispatchDiscreteCustomEvent");
export {
  w as P,
  h as d
};
