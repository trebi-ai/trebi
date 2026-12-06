function s(t, n, e) {
  if (t.parent === t) return;
  const r = { v: "trebi-artifact/1", type: "event", name: n };
  e !== void 0 && (r.data = e), t.parent.postMessage(r, "*");
}
const c = (t) => !!t?.closest?.(
  "input, textarea, select, [contenteditable]:not([contenteditable=false])"
);
function d(t) {
  const n = (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    let r = "canvas.close", o;
    if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
      if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || c(e.target)) return;
      r = "canvas.step", o = { by: e.key === "ArrowRight" ? 1 : -1 };
    } else if (e.key !== "Escape") return;
    t.setTimeout(() => {
      e.defaultPrevented || s(t, r, o);
    }, 0);
  };
  return t.addEventListener("keydown", n), () => t.removeEventListener("keydown", n);
}
function f(t) {
  const n = (e) => {
    if (e.defaultPrevented || e.button !== 0 || t.parent === t || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const r = e.target?.closest?.("a[href]"), o = r?.getAttribute("target");
    if (!r || r.hasAttribute("download") || o && o !== "_self") return;
    let a;
    try {
      a = new URL(r.getAttribute("href") ?? "", t.document.baseURI);
    } catch {
      return;
    }
    const i = new URL(t.location.href);
    a.origin !== i.origin || !/\.html?$/i.test(a.pathname) || a.hash && a.pathname === i.pathname && a.search === i.search || (e.preventDefault(), s(t, "canvas.link", { href: a.href }));
  };
  return t.addEventListener("click", n), () => t.removeEventListener("click", n);
}
d(window);
f(window);
document.readyState === "complete" ? s(window, "page.ready") : window.addEventListener("load", () => s(window, "page.ready"), { once: !0 });
