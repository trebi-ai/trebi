import { r } from "./chunks/index-C_rwqks3.js";
import { c as n } from "./chunks/client-DmX9_EAF.js";
import "@trebi/runtime";
const i = "trebi-artifact/1";
import("@trebi/elements").catch(() => {
});
function s(e) {
  if (window.parent === window) return;
  const t = { message: e.message, stack: e.stack };
  window.parent.postMessage({ v: i, type: "event", name: "page.error", data: t }, "*");
}
function c({ error: e }) {
  return r.createElement(
    "pre",
    {
      role: "alert",
      style: {
        margin: 16,
        padding: 12,
        overflow: "auto",
        whiteSpace: "pre-wrap",
        border: "1px solid var(--t-fail)",
        borderRadius: "var(--t-radius)",
        background: "var(--t-panel)",
        color: "var(--t-fail)",
        font: "12px/1.5 var(--t-font-mono)"
      }
    },
    `${e.message}

${e.stack ?? ""}`.trim()
  );
}
class p extends r.Component {
  state = { error: null };
  static getDerivedStateFromError(t) {
    return { error: t };
  }
  componentDidCatch(t, o) {
    s(t);
  }
  render() {
    return this.state.error ? r.createElement(c, { error: this.state.error }) : this.props.children;
  }
}
function f(e, t) {
  const o = e.default;
  if (typeof o != "function" && typeof o != "object") {
    const a = new Error(
      "The page has no default export. Export the component with `export default`."
    );
    s(a), n.createRoot(t).render(r.createElement(c, { error: a }));
    return;
  }
  n.createRoot(t).render(r.createElement(p, null, r.createElement(o)));
}
export {
  f as mount
};
