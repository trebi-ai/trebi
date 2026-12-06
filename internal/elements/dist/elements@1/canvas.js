const b = (s) => Math.min(4, Math.max(0.05, s)), x = (...s) => s.every(Number.isFinite);
function y(s) {
  return Object.keys(s.boards ?? {}).filter((t) => {
    const e = s.boards[t];
    return !!e && x(e.x, e.y, e.w, e.h) && e.w > 0 && e.h > 0;
  });
}
function v(s) {
  const t = new Set(y(s)), e = [];
  for (const i of s.order ?? [])
    t.delete(i) && e.push(i);
  return e.concat([...t].sort());
}
function g(s) {
  const t = s.kind === "title1" ? 120 : 40, e = s.maxW && s.maxW > 0 ? s.maxW : t * 12;
  return { x: s.x, y: s.y, w: e, h: t * 1.4 };
}
function w(s) {
  const t = y(s).map((r) => s.boards[r]);
  for (const r of Object.values(s.notes ?? {}))
    x(r.x, r.y) && t.push(g(r));
  if (t.length === 0) return { x: 0, y: 0, w: 0, h: 0 };
  const e = Math.min(...t.map((r) => r.x)), i = Math.min(...t.map((r) => r.y)), o = Math.max(...t.map((r) => r.x + r.w)), n = Math.max(...t.map((r) => r.y + r.h));
  return { x: e, y: i, w: o - e, h: n - i };
}
function z(s, t, e) {
  const i = { w: Math.max(1, t.w - 2 * e), h: Math.max(1, t.h - 2 * e) }, o = s.w > 0 && s.h > 0 ? b(Math.min(i.w / s.w, i.h / s.h)) : 1;
  return {
    x: (t.w - s.w * o) / 2 - s.x * o,
    y: (t.h - s.h * o) / 2 - s.y * o,
    zoom: o
  };
}
function k(s, t, e) {
  const i = b(s.zoom * t), o = (e.x - s.x) / s.zoom, n = (e.y - s.y) / s.zoom;
  return { x: e.x - o * i, y: e.y - n * i, zoom: i };
}
function E(s, t, e) {
  return { x: s.x + t, y: s.y + e, zoom: s.zoom };
}
function c(s, t) {
  return { x: t.x * s.zoom + s.x, y: t.y * s.zoom + s.y, w: t.w * s.zoom, h: t.h * s.zoom };
}
function A(s, t, e) {
  return v(s).filter((i) => {
    const o = c(t, s.boards[i]);
    return o.x < e.w && o.y < e.h && o.x + o.w > 0 && o.y + o.h > 0;
  });
}
function M(s, t, e) {
  return {
    x: e.w / 2 - (t.x + t.w / 2) * s.zoom,
    y: e.h / 2 - (t.y + t.h / 2) * s.zoom,
    zoom: s.zoom
  };
}
const L = 48, l = 1.25, f = 80, O = 120, C = `
:host { display: block; position: relative; overflow: clip; height: 100%; color: var(--t-foreground); font: 13px/1.4 var(--t-font-sans); }
.vp { position: absolute; inset: 0; overflow: clip; outline: none; touch-action: none; user-select: none; -webkit-user-select: none; cursor: grab;
	background-color: var(--t-background); background-image: radial-gradient(var(--t-border-strong) 1px, transparent 1px); background-size: 16px 16px; }
.vp.drag { cursor: grabbing; }
.sf { position: absolute; left: 0; top: 0; transform-origin: 0 0; --inv: 1; }
.bd { position: absolute; box-sizing: border-box; background: var(--t-panel); border: calc(1px * var(--inv)) solid var(--t-border); border-radius: calc(4px * var(--inv)); outline: none; }
.bd:focus-visible, .bd:focus { box-shadow: 0 0 0 calc(2px * var(--inv)) var(--t-primary); }
.lb { position: absolute; left: 0; bottom: 100%; margin-bottom: calc(6px * var(--inv)); font-size: calc(12px * var(--inv)); color: var(--t-muted-foreground); white-space: nowrap; pointer-events: none; }
.cd { position: absolute; inset: 0; display: flex; align-items: center; justify-content: center; padding: 8%; box-sizing: border-box; text-align: center; color: var(--t-muted-foreground); font-size: calc(14px * var(--inv)); overflow: hidden; }
.bd iframe { position: absolute; left: 0; top: 0; border: 0; background: #fff; pointer-events: none; border-radius: inherit; }
.sh { position: absolute; inset: 0; z-index: 1; }
.nt { position: absolute; width: max-content; white-space: pre-wrap; overflow-wrap: anywhere; pointer-events: none; color: var(--t-muted-foreground); font-size: 40px; line-height: 1.3; }
.nt.t1 { color: var(--t-foreground); font-size: 120px; font-weight: 600; line-height: 1.15; }
.zc { position: absolute; right: 12px; bottom: 12px; z-index: 2; display: flex; gap: 2px; align-items: center; padding: 2px; background: var(--t-panel); border: 1px solid var(--t-border); border-radius: 6px; font-size: 11px; }
.zc button { font: inherit; color: var(--t-foreground); background: none; border: 0; border-radius: 4px; padding: 2px 8px; cursor: pointer; }
.zc button:hover { background: var(--t-accent); }
.zc button:focus-visible { outline: 2px solid var(--t-primary); outline-offset: 1px; }
.zc .fit { border-left: 1px solid var(--t-border); border-radius: 0 4px 4px 0; }
.zc output { padding: 2px 6px; min-width: 3.5em; text-align: center; color: var(--t-muted-foreground); font-variant-numeric: tabular-nums; }
.st { position: absolute; inset: 0; display: none; align-items: center; justify-content: center; padding: 24px; text-align: center; color: var(--t-muted-foreground); }
:host([data-state="empty"]) .st, :host([data-state="error"]) .st, :host([data-state="offline"]) .st { display: flex; }
:host([data-state="error"]) .st { color: var(--t-fail); }
:host(:not([data-state="ready"])) .zc, :host(:not([data-state="ready"])) .sf { display: none; }
`;
class B {
  #s;
  #f;
  #e;
  #a;
  #h;
  #l;
  #m;
  #b;
  #g;
  #w;
  #x;
  #i = { boards: {} };
  #n = /* @__PURE__ */ new Map();
  #r = { x: 0, y: 0, zoom: 1 };
  #t = { w: 0, h: 0 };
  #y = !0;
  #d = null;
  #c = null;
  constructor(t, e = {}) {
    this.#s = t, this.#m = e.base ?? new URL(t.ownerDocument.baseURI), this.#b = e.host ?? null, this.#g = e.maxFrames ?? 16, this.#w = e.minFrameWidth ?? 160, this.#f = t.shadowRoot ?? t.attachShadow({ mode: "open" });
    const i = t.ownerDocument, o = i.createElement("style");
    o.textContent = C, this.#e = a(i, "div", "vp"), this.#e.tabIndex = 0, this.#e.setAttribute("role", "application"), this.#e.setAttribute("aria-roledescription", "canvas"), this.#a = a(i, "div", "sf"), this.#h = a(i, "div", "st"), this.#e.append(this.#a, this.#h);
    const n = a(i, "div", "zc");
    this.#l = i.createElement("output"), this.#l.setAttribute("aria-live", "polite"), n.append(
      d(i, "−", "Zoom out", () => this.zoomBy(1 / l)),
      this.#l,
      d(i, "+", "Zoom in", () => this.zoomBy(l)),
      d(i, "Fit", "Show all boards", () => this.fit(), "fit")
    ), this.#f.replaceChildren(o, this.#e, n), this.#M(), this.#x = new ResizeObserver(() => this.#z()), this.#x.observe(this.#e), this.#o("loading");
  }
  get camera() {
    return { ...this.#r };
  }
  get title() {
    return this.#i.title ?? "";
  }
  get state() {
    return this.#s.getAttribute("data-state");
  }
  /** Reads canvas.json from the base and shows it. */
  async load(t = "canvas.json") {
    this.#o("loading");
    let e;
    try {
      e = await fetch(new URL(t, this.#m));
    } catch (n) {
      n instanceof TypeError || navigator.onLine === !1 ? this.#o("offline", "You are offline") : this.#o("error", String(n));
      return;
    }
    const i = await e.text();
    let o = null;
    try {
      o = JSON.parse(i);
    } catch {
    }
    if (!e.ok) {
      const n = o?.error?.message;
      this.#o("error", n ?? `Could not read ${t} (${e.status})`);
      return;
    }
    if (o === null || typeof o != "object" || Array.isArray(o)) {
      this.#o("error", `${t} is not a canvas`);
      return;
    }
    this.show(o);
  }
  /** Shows a canvas. The camera fits all boards. */
  show(t) {
    this.#i = { ...t, boards: t.boards ?? {} };
    const e = this.#s.ownerDocument;
    this.#p(), this.#n.clear();
    const i = [];
    for (const o of Object.values(this.#i.notes ?? {})) {
      if (!Number.isFinite(o.x) || !Number.isFinite(o.y) || typeof o.text != "string") continue;
      const n = a(e, "div", o.kind === "title1" ? "nt t1" : "nt");
      n.textContent = o.text, m(n, o.x, o.y), o.maxW && o.maxW > 0 && (n.style.maxWidth = `${o.maxW}px`), o.kind === "title1" && n.setAttribute("role", "heading"), i.push(n);
    }
    for (const o of v(this.#i)) {
      const n = this.#i.boards[o], r = n.title || o, h = a(e, "div", "bd");
      h.dataset.board = o, h.tabIndex = 0, h.setAttribute("role", "button"), h.setAttribute("aria-label", r), m(h, n.x, n.y, n.w, n.h);
      const u = a(e, "span", "lb");
      u.textContent = r;
      const p = a(e, "div", "cd");
      p.textContent = r, h.append(u, p, a(e, "div", "sh")), i.push(h), this.#n.set(o, { path: o, spec: n, el: h, frame: null });
    }
    if (this.#a.replaceChildren(...i), this.#n.size === 0) {
      this.#o("empty", "This canvas has no artboards. Ask the owner to add one.");
      return;
    }
    this.#o("ready"), this.#z(), this.fit();
  }
  /** Shows all boards. */
  fit() {
    this.#y = !0, this.#u(z(w(this.#i), this.#t, L), !0);
  }
  /** Zooms by factor around a point of the view. The default point is the middle. */
  zoomBy(t, e = { x: this.#t.w / 2, y: this.#t.h / 2 }) {
    this.#u(k(this.#r, t, e));
  }
  panBy(t, e) {
    this.#u(E(this.#r, t, e));
  }
  /** Asks the host to show one board in the full window. A page with no host opens the board. */
  open(t) {
    if (!this.#n.has(t)) return;
    const e = this.#s.ownerDocument.defaultView;
    this.#b && e && e.parent !== e ? this.#b.emit("canvas.open", { board: t }) : e?.location.assign(this.boardURL(t).href);
  }
  boardURL(t) {
    return new URL(t.split("/").map(encodeURIComponent).join("/"), this.#m);
  }
  /** The paths of the boards that show a live frame now. */
  liveBoards() {
    return [...this.#n.values()].filter((t) => t.frame).map((t) => t.path);
  }
  destroy() {
    this.#p(), this.#x.disconnect(), this.#f.replaceChildren();
  }
  #o(t, e = "") {
    this.#s.setAttribute("data-state", t), this.#s.setAttribute("aria-busy", String(t === "loading")), this.#h.textContent = e, t === "error" ? this.#h.setAttribute("role", "alert") : this.#h.removeAttribute("role");
  }
  #z() {
    const t = this.#e.getBoundingClientRect();
    t.width === this.#t.w && t.height === this.#t.h || (this.#t = { w: t.width, h: t.height }, this.#y && this.#n.size > 0 ? this.fit() : this.#k());
  }
  #u(t, e = !1) {
    e || (this.#y = !1), this.#r = t, this.#a.style.transform = `translate(${t.x}px, ${t.y}px) scale(${t.zoom})`, this.#a.style.setProperty("--inv", String(1 / t.zoom)), this.#e.style.backgroundPosition = `${t.x}px ${t.y}px`, this.#l.value = `${Math.round(t.zoom * 100)}%`, e ? this.#E() : this.#k();
  }
  #k() {
    this.#p(), this.#d = setTimeout(() => this.#E(), O);
  }
  #p() {
    this.#d !== null && clearTimeout(this.#d), this.#d = null;
  }
  /** Mounts a frame on each visible board that is wide enough, up to the limit, nearest the middle first. */
  #E() {
    this.#p();
    const t = this.#r, e = { x: this.#t.w / 2, y: this.#t.h / 2 }, i = (n) => {
      const r = c(t, this.#i.boards[n]);
      return Math.hypot(r.x + r.w / 2 - e.x, r.y + r.h / 2 - e.y);
    }, o = new Set(
      A(this.#i, t, this.#t).filter((n) => this.#i.boards[n].w * t.zoom >= this.#w).sort((n, r) => i(n) - i(r)).slice(0, this.#g)
    );
    for (const n of this.#n.values())
      if (o.has(n.path) && !n.frame) {
        const r = this.#s.ownerDocument.createElement("iframe");
        r.setAttribute("sandbox", "allow-scripts"), r.setAttribute("referrerpolicy", "no-referrer"), r.title = n.spec.title || n.path, r.tabIndex = -1, r.width = String(n.spec.w), r.height = String(n.spec.h), r.src = this.boardURL(n.path).href, n.el.insertBefore(r, n.el.lastChild), n.frame = r;
      } else !o.has(n.path) && n.frame && (n.frame.remove(), n.frame = null);
  }
  #A(t) {
    const e = this.#e.getBoundingClientRect();
    return { x: t.clientX - e.left, y: t.clientY - e.top };
  }
  #v(t) {
    return (t instanceof Element ? t.closest("[data-board]") : null)?.dataset.board ?? null;
  }
  #M() {
    const t = this.#e;
    t.addEventListener(
      "wheel",
      (i) => {
        i.preventDefault();
        const o = i.deltaMode === 1 ? 16 : i.deltaMode === 2 ? this.#t.h : 1, n = i.ctrlKey ? 0.01 : 15e-4;
        i.deltaY !== 0 && this.zoomBy(Math.exp(-i.deltaY * o * n), this.#A(i)), i.deltaX !== 0 && !i.ctrlKey && this.panBy(-i.deltaX * o, 0);
      },
      { passive: !1 }
    ), t.addEventListener("pointerdown", (i) => {
      i.button === 0 && (this.#c = { id: i.pointerId, x: i.clientX, y: i.clientY, moved: !1 });
    }), t.addEventListener("pointermove", (i) => {
      const o = this.#c;
      if (!o || o.id !== i.pointerId) return;
      const n = i.clientX - o.x, r = i.clientY - o.y;
      !o.moved && Math.hypot(n, r) < 3 || (o.moved || (o.moved = !0, t.setPointerCapture(i.pointerId), t.classList.add("drag")), o.x = i.clientX, o.y = i.clientY, this.panBy(n, r));
    });
    const e = (i) => {
      this.#c?.id === i.pointerId && (this.#c = null, t.classList.remove("drag"), t.hasPointerCapture(i.pointerId) && t.releasePointerCapture(i.pointerId));
    };
    t.addEventListener("pointerup", e), t.addEventListener("pointercancel", e), t.addEventListener("dblclick", (i) => {
      const o = this.#v(i.target);
      o && this.open(o);
    }), t.addEventListener("keydown", (i) => this.#L(i)), t.addEventListener("focusin", (i) => {
      t.scrollLeft = t.scrollTop = 0;
      const o = this.#v(i.target);
      if (!o) return;
      const n = c(this.#r, this.#i.boards[o]);
      n.x >= 0 && n.y >= 0 && n.x + n.w <= this.#t.w && n.y + n.h <= this.#t.h || this.#u(M(this.#r, this.#i.boards[o], this.#t));
    });
  }
  #L(t) {
    const e = t.shiftKey ? f * 5 : f, i = this.#v(t.target);
    let o = !0;
    t.key === "Enter" && i ? this.open(i) : t.key === "!" || t.code === "Digit1" && t.shiftKey ? this.fit() : t.key === "+" || t.key === "=" ? this.zoomBy(l) : t.key === "-" || t.key === "_" ? this.zoomBy(1 / l) : t.key === "ArrowLeft" ? this.panBy(e, 0) : t.key === "ArrowRight" ? this.panBy(-e, 0) : t.key === "ArrowUp" ? this.panBy(0, e) : t.key === "ArrowDown" ? this.panBy(0, -e) : o = !1, o && t.preventDefault();
  }
}
function a(s, t, e) {
  const i = s.createElement(t);
  return i.className = e, i;
}
function d(s, t, e, i, o = "") {
  const n = s.createElement("button");
  return n.type = "button", n.textContent = t, n.className = o, n.setAttribute("aria-label", e), n.title = e, n.addEventListener("click", i), n;
}
function m(s, t, e, i, o) {
  s.style.left = `${t}px`, s.style.top = `${e}px`, i !== void 0 && (s.style.width = `${i}px`), o !== void 0 && (s.style.height = `${o}px`);
}
if (typeof document < "u" && document.documentElement.hasAttribute("data-trebi-canvas")) {
  const s = document.getElementById("canvas");
  if (s) {
    const t = new B(s, { host: window.trebi ?? null });
    t.load().then(() => {
      t.title && (document.title = t.title);
    });
  }
}
export {
  B as CanvasViewer
};
