import { r as i } from "./index-C_rwqks3.js";
import { P as t } from "./index-bauLLrWA.js";
import { j as o } from "./jsx-runtime-CaKQgS7K.js";
var n = Object.defineProperty, d = (e, r) => n(e, "name", { value: r, configurable: !0 }), s = Object.freeze({
  // See: https://github.com/twbs/bootstrap/blob/main/scss/mixins/_visually-hidden.scss
  position: "absolute",
  border: 0,
  width: 1,
  height: 1,
  padding: 0,
  margin: -1,
  overflow: "hidden",
  clip: "rect(0, 0, 0, 0)",
  whiteSpace: "nowrap",
  wordWrap: "normal"
}), m = /* @__PURE__ */ i.forwardRef(
  /* @__PURE__ */ d(function(r, a) {
    return /* @__PURE__ */ o.jsx(
      t.span,
      {
        ...r,
        ref: a,
        style: { ...s, ...r.style }
      }
    );
  }, "VisuallyHidden")
);
export {
  s as V,
  m as a
};
