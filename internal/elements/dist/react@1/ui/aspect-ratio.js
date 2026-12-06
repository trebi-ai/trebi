import { r as p } from "../chunks/index-C_rwqks3.js";
import { P as n } from "../chunks/index-bauLLrWA.js";
import { j as r } from "../chunks/jsx-runtime-CaKQgS7K.js";
var c = Object.defineProperty, m = (o, t) => c(o, "name", { value: t, configurable: !0 }), d = /* @__PURE__ */ p.forwardRef(
  /* @__PURE__ */ m(function(t, e) {
    const { ratio: i = 1 / 1, style: a, ...s } = t;
    return /* @__PURE__ */ r.jsx(
      "div",
      {
        style: {
          // ensures inner element is contained
          position: "relative",
          // ensures padding bottom trick maths works
          width: "100%",
          paddingBottom: `${100 / i}%`
        },
        "data-radix-aspect-ratio-wrapper": "",
        children: /* @__PURE__ */ r.jsx(
          n.div,
          {
            ...s,
            ref: e,
            style: {
              ...a,
              // ensures children expand in ratio
              position: "absolute",
              top: 0,
              right: 0,
              bottom: 0,
              left: 0
            }
          }
        )
      }
    );
  }, "AspectRatio")
);
const x = d;
export {
  x as AspectRatio
};
