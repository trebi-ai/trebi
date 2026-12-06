const w = (i) => Math.min(4, Math.max(0.05, i)), f = (...i) => i.every(Number.isFinite);
function p(i) {
  return Object.keys(i.boards ?? {}).filter((t) => {
    const e = i.boards[t];
    return !!e && f(e.x, e.y, e.w, e.h) && e.w > 0 && e.h > 0;
  });
}
function g(i) {
  const t = new Set(p(i)), e = [];
  for (const o of i.order ?? [])
    t.delete(o) && e.push(o);
  return e.concat([...t].sort());
}
function m(i) {
  const t = i.kind === "title1" ? 120 : 40, e = i.maxW && i.maxW > 0 ? i.maxW : t * 12;
  return { x: i.x, y: i.y, w: e, h: t * 1.4 };
}
function z(i, t) {
  const e = 22.799999999999997 / t;
  return { x: i.x, y: i.y - e, w: i.w, h: e };
}
const b = (i, t) => i.x < t.x + t.w && t.x < i.x + i.w && i.y < t.y + t.h && t.y < i.y + i.h;
function L(i, t, e) {
  const o = e ?? Object.values(i.notes ?? {}).filter((r) => f(r.x, r.y)).map(m), s = p(i), n = /* @__PURE__ */ new Set();
  for (const r of s) {
    const a = z(i.boards[r], t);
    (o.some((l) => b(a, l)) || s.some((l) => l !== r && b(a, i.boards[l]))) && n.add(r);
  }
  return n;
}
function E(i) {
  const t = p(i).map((r) => i.boards[r]);
  for (const r of Object.values(i.notes ?? {}))
    f(r.x, r.y) && t.push(m(r));
  if (t.length === 0) return { x: 0, y: 0, w: 0, h: 0 };
  const e = Math.min(...t.map((r) => r.x)), o = Math.min(...t.map((r) => r.y)), s = Math.max(...t.map((r) => r.x + r.w)), n = Math.max(...t.map((r) => r.y + r.h));
  return { x: e, y: o, w: s - e, h: n - o };
}
function A(i, t, e) {
  const o = { w: Math.max(1, t.w - 2 * e), h: Math.max(1, t.h - 2 * e) }, s = i.w > 0 && i.h > 0 ? w(Math.min(o.w / i.w, o.h / i.h)) : 1;
  return {
    x: (t.w - i.w * s) / 2 - i.x * s,
    y: (t.h - i.h * s) / 2 - i.y * s,
    zoom: s
  };
}
function k(i, t, e) {
  const o = w(i.zoom * t), s = (e.x - i.x) / i.zoom, n = (e.y - i.y) / i.zoom;
  return { x: e.x - s * o, y: e.y - n * o, zoom: o };
}
function B(i, t, e) {
  return { x: i.x + t, y: i.y + e, zoom: i.zoom };
}
function u(i, t) {
  return { x: t.x * i.zoom + i.x, y: t.y * i.zoom + i.y, w: t.w * i.zoom, h: t.h * i.zoom };
}
function M(i, t, e) {
  return g(i).filter((o) => {
    const s = u(t, i.boards[o]);
    return s.x < e.w && s.y < e.h && s.x + s.w > 0 && s.y + s.h > 0;
  });
}
function _(i, t, e) {
  return {
    x: e.w / 2 - (t.x + t.w / 2) * i.zoom,
    y: e.h / 2 - (t.y + t.h / 2) * i.zoom,
    zoom: i.zoom
  };
}
const O = 48, d = 1.25, y = 80, I = 120, P = `
:host { display: block; position: relative; overflow: clip; height: 100%; color: var(--t-foreground); font: 13px/1.4 var(--t-font-sans); }
.vp { position: absolute; inset: 0; overflow: clip; outline: none; touch-action: none; user-select: none; -webkit-user-select: none; cursor: grab;
	background-color: var(--t-background); background-image: radial-gradient(var(--t-border-strong) 1px, transparent 1px); background-size: 16px 16px; }
.vp.drag { cursor: grabbing; }
.sf { position: absolute; left: 0; top: 0; transform-origin: 0 0; --inv: 1; }
.bd { position: absolute; box-sizing: border-box; background: var(--t-panel); border: calc(1px * var(--inv)) solid var(--t-border); border-radius: calc(4px * var(--inv)); outline: none; }
.bd:focus-visible, .bd:focus { box-shadow: 0 0 0 calc(2px * var(--inv)) var(--t-primary); }
.lb { position: absolute; left: 0; bottom: 100%; max-width: 100%; margin-bottom: calc(6px * var(--inv)); font-size: calc(12px * var(--inv)); line-height: ${1.4}; color: var(--t-muted-foreground); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; pointer-events: none; }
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
class C {
  #r;
  #x;
  #i;
  #a;
  #h;
  #l;
  #b;
  #y;
  #A;
  #k;
  #v;
  #e = { boards: {} };
  #s = /* @__PURE__ */ new Map();
  #w = /* @__PURE__ */ new Map();
  #g = [];
  /** The note areas in world pixels, read from the layout. */
  #B = [];
  /** True until the notes are read while the viewer has a size. A hidden host has no layout. */
  #d = !0;
  /** The zoom of the last label check. 0 forces the next check. */
  #c = 0;
  #o = { x: 0, y: 0, zoom: 1 };
  #t = { w: 0, h: 0 };
  #z = !0;
  #u = null;
  #f = null;
  constructor(t, e = {}) {
    this.#r = t, this.#b = e.base ?? new URL(t.ownerDocument.baseURI), this.#y = e.host ?? null, this.#A = e.maxFrames ?? 16, this.#k = e.minFrameWidth ?? 160, this.#x = t.shadowRoot ?? t.attachShadow({ mode: "open" });
    const o = t.ownerDocument, s = o.createElement("style");
    s.textContent = P, this.#i = h(o, "div", "vp"), this.#i.tabIndex = 0, this.#i.setAttribute("role", "application"), this.#i.setAttribute("aria-roledescription", "canvas"), this.#a = h(o, "div", "sf"), this.#h = h(o, "div", "st"), this.#i.append(this.#a, this.#h);
    const n = h(o, "div", "zc");
    this.#l = o.createElement("output"), this.#l.setAttribute("aria-live", "polite"), n.append(
      c(o, "−", "Zoom out", () => this.zoomBy(1 / d)),
      this.#l,
      c(o, "+", "Zoom in", () => this.zoomBy(d)),
      c(o, "Fit", "Show all boards", () => this.fit(), "fit")
    ), this.#x.replaceChildren(s, this.#i, n), this.#C(), this.#v = new ResizeObserver(() => this.#L()), this.#v.observe(this.#i), this.#n("loading");
  }
  get camera() {
    return { ...this.#o };
  }
  get title() {
    return this.#e.title ?? "";
  }
  get state() {
    return this.#r.getAttribute("data-state");
  }
  /** Reads canvas.json from the base and shows it. */
  async load(t = "canvas.json") {
    this.#n("loading");
    let e;
    try {
      e = await fetch(new URL(t, this.#b));
    } catch (n) {
      n instanceof TypeError || navigator.onLine === !1 ? this.#n("offline", "You are offline") : this.#n("error", String(n));
      return;
    }
    const o = await e.text();
    let s = null;
    try {
      s = JSON.parse(o);
    } catch {
    }
    if (!e.ok) {
      const n = s?.error?.message;
      this.#n("error", n ?? `Could not read ${t} (${e.status})`);
      return;
    }
    if (s === null || typeof s != "object" || Array.isArray(s)) {
      this.#n("error", `${t} is not a canvas`);
      return;
    }
    this.show(s);
  }
  /** Shows a canvas. The camera fits all boards. */
  show(t) {
    this.#e = { ...t, boards: t.boards ?? {} };
    const e = this.#r.ownerDocument;
    this.#m(), this.#s.clear(), this.#w.clear(), this.#g = [], this.#d = !0, this.#c = 0;
    const o = [];
    for (const s of Object.values(this.#e.notes ?? {})) {
      if (!Number.isFinite(s.x) || !Number.isFinite(s.y) || typeof s.text != "string") continue;
      const n = h(e, "div", s.kind === "title1" ? "nt t1" : "nt");
      n.textContent = s.text, v(n, s.x, s.y), s.maxW && s.maxW > 0 && (n.style.maxWidth = `${s.maxW}px`), s.kind === "title1" && n.setAttribute("role", "heading"), o.push(n), this.#g.push({ el: n, spec: s });
    }
    for (const s of g(this.#e)) {
      const n = this.#e.boards[s], r = n.title || s, a = h(e, "div", "bd");
      a.dataset.board = s, a.tabIndex = 0, a.setAttribute("role", "button"), a.setAttribute("aria-label", r), v(a, n.x, n.y, n.w, n.h);
      const l = h(e, "span", "lb");
      l.textContent = r;
      const x = h(e, "div", "cd");
      x.textContent = r, a.append(l, x, h(e, "div", "sh")), o.push(a), this.#w.set(s, l), this.#s.set(s, { path: s, spec: n, el: a, frame: null });
    }
    if (this.#a.replaceChildren(...o), this.#s.size === 0) {
      this.#n("empty", "This canvas has no artboards. Ask the owner to add one.");
      return;
    }
    this.#n("ready"), this.#L(), this.fit();
  }
  /** Shows all boards. */
  fit() {
    this.#z = !0, !(this.#t.w === 0 || this.#t.h === 0) && this.#p(A(E(this.#e), this.#t, O), !0);
  }
  /** Zooms by factor around a point of the view. The default point is the middle. */
  zoomBy(t, e = { x: this.#t.w / 2, y: this.#t.h / 2 }) {
    this.#p(k(this.#o, t, e));
  }
  panBy(t, e) {
    this.#p(B(this.#o, t, e));
  }
  /** Asks the host to show one board in the full window. A page with no host opens the board. */
  open(t) {
    if (!this.#s.has(t)) return;
    const e = this.#r.ownerDocument.defaultView;
    this.#y && e && e.parent !== e ? this.#y.emit("canvas.open", { board: t }) : e?.location.assign(this.boardURL(t).href);
  }
  boardURL(t) {
    return new URL(t.split("/").map(encodeURIComponent).join("/"), this.#b);
  }
  /** The paths of the boards that show a live frame now. */
  liveBoards() {
    return [...this.#s.values()].filter((t) => t.frame).map((t) => t.path);
  }
  destroy() {
    this.#m(), this.#v.disconnect(), this.#x.replaceChildren();
  }
  #n(t, e = "") {
    this.#r.setAttribute("data-state", t), this.#r.setAttribute("aria-busy", String(t === "loading")), this.#h.textContent = e, t === "error" ? this.#h.setAttribute("role", "alert") : this.#h.removeAttribute("role");
  }
  #L() {
    const t = this.#i.getBoundingClientRect();
    t.width === 0 || t.height === 0 || (this.#d && this.#s.size > 0 && this.#I(), !(t.width === this.#t.w && t.height === this.#t.h) && (this.#t = { w: t.width, h: t.height }, this.#z && this.#s.size > 0 ? this.fit() : this.#_()));
  }
  #p(t, e = !1) {
    e || (this.#z = !1), this.#o = t, this.#a.style.transform = `translate(${t.x}px, ${t.y}px) scale(${t.zoom})`, this.#a.style.setProperty("--inv", String(1 / t.zoom)), this.#i.style.backgroundPosition = `${t.x}px ${t.y}px`, this.#l.value = `${Math.round(t.zoom * 100)}%`, this.#M(t.zoom), e ? this.#O() : this.#_();
  }
  /** Reads the area of each note. The scale is a transform, so offsets are world pixels. */
  #I() {
    this.#B = this.#g.map(
      ({ el: t, spec: e }) => t.offsetWidth > 0 ? { x: e.x, y: e.y, w: t.offsetWidth, h: t.offsetHeight } : m(e)
    ), this.#d = !1, this.#c = 0, this.#M(this.#o.zoom);
  }
  /** Hides each label that meets a note or another board. A pan keeps the zoom and costs nothing. */
  #M(t) {
    if (t === this.#c) return;
    this.#c = t;
    const e = L(this.#e, t, this.#d ? void 0 : this.#B);
    for (const [o, s] of this.#w) s.hidden = e.has(o);
  }
  #_() {
    this.#m(), this.#u = setTimeout(() => this.#O(), I);
  }
  #m() {
    this.#u !== null && clearTimeout(this.#u), this.#u = null;
  }
  /** Mounts a frame on each visible board that is wide enough, up to the limit, nearest the middle first. */
  #O() {
    this.#m();
    const t = this.#o, e = { x: this.#t.w / 2, y: this.#t.h / 2 }, o = (n) => {
      const r = u(t, this.#e.boards[n]);
      return Math.hypot(r.x + r.w / 2 - e.x, r.y + r.h / 2 - e.y);
    }, s = new Set(
      M(this.#e, t, this.#t).filter((n) => this.#e.boards[n].w * t.zoom >= this.#k).sort((n, r) => o(n) - o(r)).slice(0, this.#A)
    );
    for (const n of this.#s.values())
      if (s.has(n.path) && !n.frame) {
        const r = this.#r.ownerDocument.createElement("iframe");
        r.setAttribute("sandbox", "allow-scripts"), r.setAttribute("referrerpolicy", "no-referrer"), r.title = n.spec.title || n.path, r.tabIndex = -1, r.width = String(n.spec.w), r.height = String(n.spec.h), r.src = this.boardURL(n.path).href, n.el.insertBefore(r, n.el.lastChild), n.frame = r;
      } else !s.has(n.path) && n.frame && (n.frame.remove(), n.frame = null);
  }
  #P(t) {
    const e = this.#i.getBoundingClientRect();
    return { x: t.clientX - e.left, y: t.clientY - e.top };
  }
  #E(t) {
    return (t instanceof Element ? t.closest("[data-board]") : null)?.dataset.board ?? null;
  }
  #C() {
    const t = this.#i;
    t.addEventListener(
      "wheel",
      (o) => {
        o.preventDefault();
        const s = o.deltaMode === 1 ? 16 : o.deltaMode === 2 ? this.#t.h : 1, n = o.ctrlKey ? 0.01 : 15e-4;
        o.deltaY !== 0 && this.zoomBy(Math.exp(-o.deltaY * s * n), this.#P(o)), o.deltaX !== 0 && !o.ctrlKey && this.panBy(-o.deltaX * s, 0);
      },
      { passive: !1 }
    ), t.addEventListener("pointerdown", (o) => {
      o.button === 0 && (this.#f = { id: o.pointerId, x: o.clientX, y: o.clientY, moved: !1 });
    }), t.addEventListener("pointermove", (o) => {
      const s = this.#f;
      if (!s || s.id !== o.pointerId) return;
      const n = o.clientX - s.x, r = o.clientY - s.y;
      !s.moved && Math.hypot(n, r) < 3 || (s.moved || (s.moved = !0, t.setPointerCapture(o.pointerId), t.classList.add("drag")), s.x = o.clientX, s.y = o.clientY, this.panBy(n, r));
    });
    const e = (o) => {
      this.#f?.id === o.pointerId && (this.#f = null, t.classList.remove("drag"), t.hasPointerCapture(o.pointerId) && t.releasePointerCapture(o.pointerId));
    };
    t.addEventListener("pointerup", e), t.addEventListener("pointercancel", e), t.addEventListener("dblclick", (o) => {
      const s = this.#E(o.target);
      s && this.open(s);
    }), t.addEventListener("keydown", (o) => this.#T(o)), t.addEventListener("focusin", (o) => {
      t.scrollLeft = t.scrollTop = 0;
      const s = this.#E(o.target);
      if (!s || (this.#L(), this.#t.w === 0 || this.#t.h === 0)) return;
      const n = u(this.#o, this.#e.boards[s]);
      n.x >= 0 && n.y >= 0 && n.x + n.w <= this.#t.w && n.y + n.h <= this.#t.h || this.#p(_(this.#o, this.#e.boards[s], this.#t));
    });
  }
  #T(t) {
    const e = t.shiftKey ? y * 5 : y, o = this.#E(t.target);
    let s = !0;
    t.key === "Enter" && o ? this.open(o) : t.key === "!" || t.code === "Digit1" && t.shiftKey ? this.fit() : t.key === "+" || t.key === "=" ? this.zoomBy(d) : t.key === "-" || t.key === "_" ? this.zoomBy(1 / d) : t.key === "ArrowLeft" ? this.panBy(e, 0) : t.key === "ArrowRight" ? this.panBy(-e, 0) : t.key === "ArrowUp" ? this.panBy(0, e) : t.key === "ArrowDown" ? this.panBy(0, -e) : s = !1, s && t.preventDefault();
  }
}
function h(i, t, e) {
  const o = i.createElement(t);
  return o.className = e, o;
}
function c(i, t, e, o, s = "") {
  const n = i.createElement("button");
  return n.type = "button", n.textContent = t, n.className = s, n.setAttribute("aria-label", e), n.title = e, n.addEventListener("click", o), n;
}
function v(i, t, e, o, s) {
  i.style.left = `${t}px`, i.style.top = `${e}px`, o !== void 0 && (i.style.width = `${o}px`), s !== void 0 && (i.style.height = `${s}px`);
}
if (typeof document < "u" && document.documentElement.hasAttribute("data-trebi-canvas")) {
  const i = document.getElementById("canvas");
  if (i) {
    const t = new C(i, { host: window.trebi ?? null });
    t.load().then(() => {
      t.title && (document.title = t.title);
    });
  }
}
export {
  C as CanvasViewer
};
