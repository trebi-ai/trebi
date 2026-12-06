const o = { v: "trebi-artifact/1", type: "event", name: "canvas.close" };
function r(e) {
  const n = (t) => {
    t.key !== "Escape" || t.isComposing || t.keyCode === 229 || e.setTimeout(() => {
      !t.defaultPrevented && e.parent !== e && e.parent.postMessage(o, "*");
    }, 0);
  };
  return e.addEventListener("keydown", n), () => e.removeEventListener("keydown", n);
}
r(window);
