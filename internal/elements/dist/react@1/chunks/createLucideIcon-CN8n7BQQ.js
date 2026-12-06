import { r } from "./index-C_rwqks3.js";
const P = (t) => (t.match(/\d+[xX]\d+|[A-Z]?[a-z]+|[A-Z]|\d+/g) ?? []).join("-").toLowerCase();
function E(t, e, n = []) {
  if (e == null)
    throw new Error("[lucide]: iconNode is required when icon name is used");
  return {
    name: P(t),
    size: 24,
    node: e,
    ...n.length > 0 ? { aliases: n } : {}
  };
}
const I = (t) => {
  let e = "", n = !1;
  for (const o of t) {
    if (o === "-" || o === "_" || o <= " ") {
      n = e.length > 0;
      continue;
    }
    e.length === 0 ? e += o.toLowerCase() : e += n ? o.toUpperCase() : o, n = !1;
  }
  return e;
}, B = (t) => {
  const e = I(t);
  return e.charAt(0).toUpperCase() + e.slice(1);
}, N = (...t) => {
  const e = /* @__PURE__ */ new Set();
  for (const n of t)
    if (typeof n == "string")
      for (const o of n.split(/\s+/))
        o && e.add(o);
  return [...e].join(" ");
}, f = {
  xmlns: "http://www.w3.org/2000/svg",
  width: 24,
  height: 24,
  viewBox: "0 0 24 24",
  fill: "none",
  stroke: "currentColor",
  "stroke-width": 2,
  "stroke-linecap": "round",
  "stroke-linejoin": "round"
};
function x(t) {
  return t != null;
}
function $(t, e = {}) {
  const n = e.attributeNames ?? {}, o = (i) => n[i] ?? i, s = t.size ?? t.width ?? f.width, c = t.size ?? t.height ?? f.height, l = t.aliases?.filter((i) => typeof i == "string" && i.trim() !== "").map((i) => `lucide-${i}`) ?? [], u = [...t.name ? [`lucide-${t.name}`] : [], ...l], d = e.className?.split(" ").filter(Boolean) ?? [], b = e.includeDefaultClasses === !1 ? N(...d) : N("lucide", ...u, ...d);
  let w = e.strokeWidth ?? f["stroke-width"];
  if (e.absoluteStrokeWidth) {
    const i = Number(w) * Number(t.size ?? t.width ?? f.width) / Number(e.size ?? e.width ?? f.width);
    Number.isFinite(i) && (w = i);
  }
  return [
    "svg",
    {
      ...Object.entries(f).reduce((i, [a, h]) => (i[o(a)] = h, i), {}),
      ..."color" in e && e.color && {
        [o("stroke")]: e.color
      },
      ..."size" in e && x(e.size) && {
        [o("width")]: e.size,
        [o("height")]: e.size
      },
      ..."width" in e && x(e.width) && {
        [o("width")]: e.width
      },
      ..."height" in e && x(e.height) && {
        [o("height")]: e.height
      },
      [o("stroke-width")]: w,
      ...b && {
        [o("class")]: b
      },
      [o("viewBox")]: `0 0 ${s} ${c}`,
      ...e.hasA11yProp === !1 ? {
        [o("aria-hidden")]: "true"
      } : {},
      ..."attributes" in e && e.attributes
    },
    t.node.map((i) => {
      const [a, h, g] = i, k = e.nonScalingStroke ? { [o("vector-effect")]: "non-scaling-stroke", ...h } : h;
      return g ? [a, k, g] : [a, k];
    })
  ];
}
function F(t, e = {}) {
  return $(t, {
    ...e,
    attributeNames: {
      ...e.attributeNames,
      class: "className",
      "stroke-width": "strokeWidth",
      "stroke-linecap": "strokeLinecap",
      "stroke-linejoin": "strokeLinejoin",
      "vector-effect": "vectorEffect"
    }
  });
}
const R = (t) => {
  if (t == null || typeof t != "object")
    return !1;
  for (const e in t)
    if (Object.prototype.hasOwnProperty.call(t, e) && (e.startsWith("aria-") || e === "role" || e === "title") && t[e] != null)
      return !0;
  return !1;
}, m = r.createContext({});
function p({
  children: t,
  size: e,
  color: n,
  strokeWidth: o,
  absoluteStrokeWidth: s,
  nonScalingStroke: c,
  className: l
}) {
  const u = r.useMemo(
    () => ({
      size: e,
      color: n,
      strokeWidth: o,
      absoluteStrokeWidth: s,
      nonScalingStroke: c,
      className: l
    }),
    [e, n, o, s, c, l]
  );
  return r.createElement(m.Provider, { value: u }, t);
}
const D = () => r.useContext(m), U = r.forwardRef(
  ({
    color: t,
    size: e,
    width: n,
    height: o,
    strokeWidth: s,
    absoluteStrokeWidth: c,
    nonScalingStroke: l,
    className: u = "",
    children: d,
    iconNode: b = [],
    icon: w = {
      node: b,
      aliases: [],
      size: 24
    },
    ...C
  }, i) => {
    const {
      size: a = 24,
      strokeWidth: h = 2,
      absoluteStrokeWidth: g = !1,
      nonScalingStroke: k = !1,
      color: A = "currentColor",
      className: v = ""
    } = D() ?? {}, S = R(C), [y, L, z = []] = F(w, {
      color: t ?? A,
      width: n ?? e ?? a,
      height: o ?? e ?? a,
      strokeWidth: s ?? h,
      absoluteStrokeWidth: c ?? g,
      nonScalingStroke: l ?? k,
      className: N(v, u),
      hasA11yProp: S,
      attributes: C
    });
    return r.createElement(
      y,
      {
        ref: i,
        ...L
      },
      [
        ...z.map(([W, j]) => r.createElement(W, j)),
        ...Array.isArray(d) ? d : [d]
      ]
    );
  }
);
function q(t, e = [], n = []) {
  const o = typeof t == "string" ? E(t, e, n) : t, s = r.forwardRef(
    ({ className: c, ...l }, u) => r.createElement(U, {
      ref: u,
      icon: o,
      className: c,
      ...l
    })
  );
  return o.name && (s.displayName = B(o.name)), s;
}
export {
  U as I,
  p as L,
  q as c,
  D as u
};
