const z = (o) => Math.min(4, Math.max(0.05, o)), v = (...o) => o.every(Number.isFinite);
function y(o) {
  return Object.keys(o.boards ?? {}).filter((t) => {
    const i = o.boards[t];
    return !!i && v(i.x, i.y, i.w, i.h) && i.w > 0 && i.h > 0;
  });
}
function f(o) {
  const t = new Set(y(o)), i = [];
  for (const s of o.order ?? [])
    t.delete(s) && i.push(s);
  return i.concat([...t].sort());
}
function x(o) {
  const t = o.kind === "title1" ? 120 : 40, i = o.maxW && o.maxW > 0 ? o.maxW : t * 12;
  return { x: o.x, y: o.y, w: i, h: t * 1.4 };
}
function k(o, t) {
  const i = 22.799999999999997 / t;
  return { x: o.x, y: o.y - i, w: o.w, h: i };
}
const g = (o, t) => o.x < t.x + t.w && t.x < o.x + o.w && o.y < t.y + t.h && t.y < o.y + o.h;
function E(o, t, i) {
  const s = i ?? Object.values(o.notes ?? {}).filter((r) => v(r.x, r.y)).map(x), e = y(o), n = /* @__PURE__ */ new Set();
  for (const r of e) {
    const a = k(o.boards[r], t);
    (s.some((h) => g(a, h)) || e.some((h) => h !== r && g(a, o.boards[h]))) && n.add(r);
  }
  return n;
}
function A(o) {
  const t = y(o).map((r) => o.boards[r]);
  for (const r of Object.values(o.notes ?? {}))
    v(r.x, r.y) && t.push(x(r));
  if (t.length === 0) return { x: 0, y: 0, w: 0, h: 0 };
  const i = Math.min(...t.map((r) => r.x)), s = Math.min(...t.map((r) => r.y)), e = Math.max(...t.map((r) => r.x + r.w)), n = Math.max(...t.map((r) => r.y + r.h));
  return { x: i, y: s, w: e - i, h: n - s };
}
function M(o, t, i) {
  const s = { w: Math.max(1, t.w - 2 * i), h: Math.max(1, t.h - 2 * i) }, e = o.w > 0 && o.h > 0 ? z(Math.min(s.w / o.w, s.h / o.h)) : 1;
  return {
    x: (t.w - o.w * e) / 2 - o.x * e,
    y: (t.h - o.h * e) / 2 - o.y * e,
    zoom: e
  };
}
function B(o, t, i) {
  const s = z(o.zoom * t), e = (i.x - o.x) / o.zoom, n = (i.y - o.y) / o.zoom;
  return { x: i.x - e * s, y: i.y - n * s, zoom: s };
}
function P(o, t, i) {
  return { x: o.x + t, y: o.y + i, zoom: o.zoom };
}
function b(o, t) {
  return { x: t.x * o.zoom + o.x, y: t.y * o.zoom + o.y, w: t.w * o.zoom, h: t.h * o.zoom };
}
function O(o, t, i) {
  return f(o).filter((s) => {
    const e = b(t, o.boards[s]);
    return e.x < i.w && e.y < i.h && e.x + e.w > 0 && e.y + e.h > 0;
  });
}
function _(o, t, i) {
  return {
    x: i.w / 2 - (t.x + t.w / 2) * o.zoom,
    y: i.h / 2 - (t.y + t.h / 2) * o.zoom,
    zoom: o.zoom
  };
}
const w = 25;
function R(o, t) {
  const i = o.deltaMode === 1 ? 16 : o.deltaMode === 2 ? t : 1;
  if (o.ctrlKey || o.metaKey) {
    const s = Math.max(-w, Math.min(w, o.deltaY * i));
    return { zoom: Math.exp(-s * 0.01) };
  }
  return o.shiftKey && o.deltaX === 0 ? { dx: 0 - o.deltaY * i, dy: 0 } : { dx: 0 - o.deltaX * i, dy: 0 - o.deltaY * i };
}
function C(o, t, i) {
  const s = Math.min((t.w - 2 * i) / o.w, (t.h - 2 * i) / o.h);
  return Math.max(0.01, Math.min(1, Number.isFinite(s) ? s : 1));
}
function I(o, t, i) {
  let s;
  try {
    s = new URL(t, i);
  } catch {
    return null;
  }
  s.search = "", s.hash = "";
  const e = new URL("./", i).href;
  if (!s.href.startsWith(e)) return null;
  let n;
  try {
    n = s.href.slice(e.length).split("/").map(decodeURIComponent).join("/");
  } catch {
    return null;
  }
  return Object.hasOwn(o.boards ?? {}, n) ? n : null;
}
const $ = 48, u = 1.25, L = 80, T = 120, S = 24, D = "trebi-artifact/1", N = '<svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M10 3 5 8l5 5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg>', X = `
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
iframe.ld { opacity: 0; }
.bd.ld .cd { flex-direction: column; gap: calc(10px * var(--inv)); }
:host([data-state="loading"]) .st::before, .bd.ld .cd::after, .ps.ld::after { content: ""; box-sizing: border-box; width: calc(20px * var(--inv, 1)); height: calc(20px * var(--inv, 1)); border: calc(2px * var(--inv, 1)) solid var(--t-border-strong); border-top-color: var(--t-primary); border-radius: 50%; animation: spin 0.8s linear infinite; }
.ps.ld::after { position: absolute; left: 50%; top: 50%; margin: -10px 0 0 -10px; }
@keyframes spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) { .st::before, .cd::after, .ps::after { animation-duration: 3s !important; } }
.pp { position: absolute; display: none; z-index: 1; transform: translate(-100%, -100%); font: inherit; font-size: calc(11px * var(--inv)); line-height: 1.3; padding: calc(1px * var(--inv)) calc(6px * var(--inv)); color: var(--t-foreground); background: var(--t-panel); border: calc(1px * var(--inv)) solid var(--t-border); border-radius: calc(4px * var(--inv)); cursor: pointer; }
.bd:hover + .pp, .bd:focus + .pp, .pp:hover, .pp:focus-visible { display: block; }
@media (hover: none) { .pp { display: block; } }
.pp.hd { display: none !important; }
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
:host([data-state="loading"]) .st, :host([data-state="empty"]) .st, :host([data-state="error"]) .st, :host([data-state="offline"]) .st { display: flex; }
:host([data-state="error"]) .st { color: var(--t-fail); }
:host(:not([data-state="ready"])) .zc, :host(:not([data-state="ready"])) .sf { display: none; }
.pl { position: absolute; inset: 0; z-index: 3; display: flex; flex-direction: column; background: var(--t-background); outline: none; }
.pl[hidden] { display: none; }
.pb { display: flex; align-items: center; gap: 4px; padding: 6px 8px; border-bottom: 1px solid var(--t-border); background: var(--t-panel); font-size: 12px; }
.pb button { font: inherit; color: var(--t-foreground); background: none; border: 0; border-radius: 4px; padding: 3px 8px; cursor: pointer; width: auto; }
.pb button:hover:not(:disabled) { background: var(--t-accent); }
.pb button:disabled { opacity: 0.4; cursor: default; }
.pb button:focus-visible { outline: 2px solid var(--t-primary); outline-offset: 1px; }
.pb .bk { display: inline-flex; align-items: center; gap: 4px; flex: none; }
.pt { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-weight: 600; padding-left: 8px; }
.pb .sp { flex: 1; }
.pb output { color: var(--t-muted-foreground); font-variant-numeric: tabular-nums; padding: 0 6px; white-space: nowrap; }
.ps { position: relative; flex: 1; overflow: hidden; }
.ps iframe { position: absolute; border: 0; background: #fff; transform-origin: 0 0; box-shadow: 0 1px 12px rgb(0 0 0 / 0.25); }
`;
class W {
  #l;
  #m;
  #o;
  #c;
  #p;
  #b;
  #f;
  #u;
  #W;
  #F;
  #v;
  #s;
  #r;
  #y;
  #O;
  #_;
  #R;
  #U = [];
  #t = null;
  /** A canvas.play of the host that came before the canvas loaded. */
  #x = null;
  /** The frames of the first sync after show() that did not load yet. null until that sync. */
  #d = null;
  #g = !1;
  #j = [];
  #w = null;
  #e = { boards: {} };
  #n = /* @__PURE__ */ new Map();
  #C = /* @__PURE__ */ new Map();
  #I = [];
  /** The note areas in world pixels, read from the layout. */
  #Y = [];
  /** True until the notes are read while the viewer has a size. A hidden host has no layout. */
  #L = !0;
  /** The zoom of the last label check. 0 forces the next check. */
  #z = 0;
  #a = { x: 0, y: 0, zoom: 1 };
  #i = { w: 0, h: 0 };
  #$ = !0;
  #k = null;
  #E = null;
  constructor(t, i = {}) {
    this.#l = t, this.#f = i.base ?? new URL(t.ownerDocument.baseURI), this.#u = i.host ?? null, this.#W = i.maxFrames ?? 16, this.#F = i.minFrameWidth ?? 160, this.#m = t.shadowRoot ?? t.attachShadow({ mode: "open" });
    const s = t.ownerDocument, e = s.createElement("style");
    e.textContent = X, this.#o = l(s, "div", "vp"), this.#o.tabIndex = 0, this.#o.setAttribute("role", "application"), this.#o.setAttribute("aria-roledescription", "canvas"), this.#c = l(s, "div", "sf"), this.#p = l(s, "div", "st"), this.#o.append(this.#c, this.#p);
    const n = l(s, "div", "zc");
    this.#b = s.createElement("output"), this.#b.setAttribute("aria-live", "polite"), n.append(
      d(s, "−", "Zoom out", () => this.zoomBy(1 / u)),
      this.#b,
      d(s, "+", "Zoom in", () => this.zoomBy(u)),
      d(s, "Fit", "Show all boards", () => this.fit(), "fit"),
      d(s, "Play", "Play the boards", () => this.play())
    ), this.#s = l(s, "div", "pl"), this.#s.hidden = !0, this.#s.tabIndex = -1, this.#s.setAttribute("role", "region"), this.#s.setAttribute("aria-label", "Play");
    const r = l(s, "div", "pb"), a = d(s, "Back to the canvas", "Back to the canvas", () => this.stop(), "bk");
    a.title = "Back to the canvas (Esc)", a.insertAdjacentHTML("afterbegin", N), this.#y = l(s, "span", "pt"), this.#O = s.createElement("output"), this.#_ = d(s, "‹", "Previous board", () => this.step(-1)), this.#R = d(s, "›", "Next board", () => this.step(1)), r.append(
      a,
      this.#y,
      l(s, "span", "sp"),
      this.#O,
      this.#_,
      this.#R,
      d(s, "↺", "Restart from the first board", () => this.restart())
    ), this.#r = l(s, "div", "ps"), this.#s.append(r, this.#r), this.#m.replaceChildren(e, this.#o, n, this.#s), this.#it(), this.#v = new ResizeObserver(() => {
      this.#N(), this.#S();
    }), this.#v.observe(this.#o), this.#v.observe(this.#r);
    const h = this.#u;
    h && this.#U.push(
      h.on(
        "canvas.play",
        (c) => this.#q(typeof c?.board == "string" ? c.board : void 0)
      ),
      h.on("canvas.stop", () => {
        this.#x = null, this.stop();
      })
    ), s.defaultView?.addEventListener("message", this.#V), this.#h("loading");
  }
  get camera() {
    return { ...this.#a };
  }
  get title() {
    return this.#e.title ?? "";
  }
  get state() {
    return this.#l.getAttribute("data-state");
  }
  /** The board in Play, or null. */
  get playing() {
    return this.#t?.path ?? null;
  }
  /** Reads canvas.json from the base and shows it. */
  async load(t = "canvas.json") {
    this.#h("loading");
    let i;
    try {
      i = await fetch(new URL(t, this.#f));
    } catch (n) {
      n instanceof TypeError || navigator.onLine === !1 ? this.#h("offline", "You are offline") : this.#h("error", String(n));
      return;
    }
    const s = await i.text();
    let e = null;
    try {
      e = JSON.parse(s);
    } catch {
    }
    if (!i.ok) {
      const n = e?.error?.message;
      this.#h("error", n ?? `Could not read ${t} (${i.status})`);
      return;
    }
    if (e === null || typeof e != "object" || Array.isArray(e)) {
      this.#h("error", `${t} is not a canvas`);
      return;
    }
    this.show(e);
  }
  /** Shows a canvas. The camera fits all boards. */
  show(t) {
    this.#e = { ...t, boards: t.boards ?? {} };
    const i = this.#l.ownerDocument;
    this.#B(), this.#n.clear(), this.#C.clear(), this.#I = [], this.#L = !0, this.#z = 0, this.#d = null, this.#g = !1, this.#T();
    const s = [];
    for (const e of Object.values(this.#e.notes ?? {})) {
      if (!Number.isFinite(e.x) || !Number.isFinite(e.y) || typeof e.text != "string") continue;
      const n = l(i, "div", e.kind === "title1" ? "nt t1" : "nt");
      n.textContent = e.text, m(n, e.x, e.y), e.maxW && e.maxW > 0 && (n.style.maxWidth = `${e.maxW}px`), e.kind === "title1" && n.setAttribute("role", "heading"), s.push(n), this.#I.push({ el: n, spec: e });
    }
    for (const e of f(this.#e)) {
      const n = this.#e.boards[e], r = n.title || e, a = l(i, "div", "bd");
      a.dataset.board = e, a.tabIndex = 0, a.setAttribute("role", "button"), a.setAttribute("aria-label", r), m(a, n.x, n.y, n.w, n.h);
      const h = l(i, "span", "lb");
      h.textContent = r;
      const c = l(i, "div", "cd");
      c.textContent = r, a.append(h, c, l(i, "div", "sh"));
      const p = d(i, "▶ Play", `Play from ${r}`, () => this.play(e), "pp");
      p.tabIndex = -1, m(p, n.x + n.w, n.y), s.push(a, p), this.#C.set(e, h), this.#n.set(e, { path: e, spec: n, el: a, play: p, frame: null });
    }
    if (this.#c.replaceChildren(...s), this.#n.size === 0) {
      this.#h("empty", "This canvas has no artboards. Ask the owner to add one.");
      return;
    }
    this.#h("ready"), this.#N(), this.fit();
  }
  /** Shows all boards. */
  fit() {
    this.#$ = !0, !(this.#i.w === 0 || this.#i.h === 0) && this.#M(M(A(this.#e), this.#i, $), !0);
  }
  /** Zooms by factor around a point of the view. The default point is the middle. */
  zoomBy(t, i = { x: this.#i.w / 2, y: this.#i.h / 2 }) {
    this.#M(B(this.#a, t, i));
  }
  panBy(t, i) {
    this.#M(P(this.#a, t, i));
  }
  /**
   * Starts Play at a board, or at the first board in order. During Play it moves to that board.
   * An unknown board, or a canvas that is not ready, does nothing.
   */
  play(t) {
    this.#A(t, !1, !1);
  }
  /** Ends Play. The camera stays, and the last board gets the focus. */
  stop() {
    const t = this.#t?.path;
    !this.#T() || t === void 0 || (this.#P(), this.#n.get(t)?.el.focus(), this.#u?.emit("canvas.close", void 0));
  }
  /** Moves Play to the next or the previous board. It does nothing at the ends. */
  step(t) {
    if (!this.#t) return;
    const i = f(this.#e), s = i[i.indexOf(this.#t.path) + t];
    s !== void 0 && this.play(s);
  }
  /** Shows the first board in a new frame, also when Play is on it. */
  restart() {
    this.#A(f(this.#e)[0], !1, !0);
  }
  /** Resolves when each frame of the first sync after show() loaded, or at the timeout. */
  framesLoaded(t = 3e3) {
    return this.#g ? Promise.resolve() : new Promise((i) => {
      const s = () => {
        clearTimeout(e), i();
      }, e = setTimeout(s, t);
      this.#j.push(s);
    });
  }
  boardURL(t) {
    return new URL(t.split("/").map(encodeURIComponent).join("/"), this.#f);
  }
  /** The paths of the boards that show a live frame now. */
  liveBoards() {
    return [...this.#n.values()].filter((t) => t.frame).map((t) => t.path);
  }
  destroy() {
    this.#B(), this.#v.disconnect();
    for (const t of this.#U.splice(0)) t();
    this.#l.ownerDocument.defaultView?.removeEventListener("message", this.#V), this.#T(), this.#m.replaceChildren();
  }
  #h(t, i = "") {
    if (this.#l.setAttribute("data-state", t), this.#l.setAttribute("aria-busy", String(t === "loading")), this.#p.textContent = i, t === "error" ? this.#p.setAttribute("role", "alert") : this.#p.removeAttribute("role"), t === "loading") return;
    t !== "ready" && (this.#d = /* @__PURE__ */ new Set(), this.#D());
    const s = this.#x;
    this.#x = null, s && this.#A(s.board, !0, !1);
  }
  #q(t) {
    this.state === "loading" ? this.#x = { board: t } : this.#A(t, !0, !1);
  }
  /**
   * Shows a board in Play. A board that the host asked for and that is not on the canvas sends
   * canvas.close, so that the host clears its address.
   */
  #A(t, i, s) {
    const e = t ?? f(this.#e)[0], n = e === void 0 ? void 0 : this.#n.get(e);
    if (!n || this.state !== "ready") {
      if (!i) return;
      this.#t ? this.stop() : this.#u?.emit("canvas.close", void 0);
      return;
    }
    const r = !this.#t;
    (this.#t?.path !== n.path || s) && this.#K(n, this.boardURL(n.path).href);
    const a = f(this.#e), h = a.indexOf(n.path), c = n.spec.title || n.path;
    this.#y.textContent = c, this.#y.title = c, this.#O.value = `${h + 1} of ${a.length}`, this.#_.disabled = h <= 0, this.#R.disabled = h >= a.length - 1, r && (this.#s.hidden = !1, this.#P(), this.#S());
    const p = this.#m.activeElement;
    (!p || !this.#s.contains(p)) && this.#s.focus({ preventScroll: !0 }), this.#u?.emit("canvas.open", { board: n.path });
  }
  /** Puts a new frame with the URL in the stage, at the size of the board, and removes the old one. */
  #K(t, i) {
    const s = this.#Z(t.spec, i);
    s.classList.add("ld"), this.#r.classList.add("ld"), s.addEventListener(
      "load",
      () => {
        s.classList.remove("ld"), this.#t?.frame === s && this.#r.classList.remove("ld");
      },
      { once: !0 }
    ), this.#t?.frame.remove(), this.#t = { path: t.path, frame: s }, this.#r.append(s), this.#S();
  }
  /** Hides the Play layer. Returns false when Play was not on. */
  #T() {
    return this.#t ? (this.#t.frame.remove(), this.#t = null, this.#r.classList.remove("ld"), this.#s.hidden = !0, !0) : !1;
  }
  /** Scales and centers the frame of Play in the stage. */
  #S() {
    const t = this.#t, i = t && this.#e.boards[t.path];
    if (!t || !i) return;
    const s = this.#r.getBoundingClientRect();
    if (s.width === 0 || s.height === 0) return;
    const e = C(i, { w: s.width, h: s.height }, S);
    t.frame.style.left = `${(s.width - i.w * e) / 2}px`, t.frame.style.top = `${(s.height - i.h * e) / 2}px`, t.frame.style.transform = `scale(${e})`;
  }
  #Z(t, i) {
    const s = this.#l.ownerDocument.createElement("iframe");
    return s.setAttribute("sandbox", "allow-scripts"), s.setAttribute("referrerpolicy", "no-referrer"), s.title = t.title || "Board", s.width = String(t.w), s.height = String(t.h), s.src = i, s;
  }
  /** The events that board.js in the frame of Play posts. */
  #V = (t) => {
    const i = this.#t, s = t.data;
    if (!i || t.source !== i.frame.contentWindow || s?.v !== D || s.type !== "event") return;
    const e = s.data;
    s.name === "canvas.close" ? this.stop() : s.name === "canvas.step" && (e?.by === 1 || e?.by === -1) ? this.step(e.by) : s.name === "canvas.link" && typeof e?.href == "string" && this.#tt(e.href);
  };
  /** A link in a board: a board moves Play, and another file of the bundle shows in the stage. */
  #tt(t) {
    const i = I(this.#e, t, this.#f);
    if (i) {
      this.play(i);
      return;
    }
    const s = this.#t && this.#n.get(this.#t.path);
    let e;
    try {
      e = new URL(t);
    } catch {
      return;
    }
    s && e.href.startsWith(new URL("./", this.#f).href) && this.#K(s, e.href);
  }
  #D() {
    if (!(this.#g || !this.#d || this.#d.size > 0)) {
      this.#g = !0;
      for (const t of this.#j.splice(0)) t();
    }
  }
  #G(t) {
    this.#d?.delete(t), this.#D();
  }
  #N() {
    const t = this.#o.getBoundingClientRect();
    t.width === 0 || t.height === 0 || (this.#L && this.#n.size > 0 && this.#et(), !(t.width === this.#i.w && t.height === this.#i.h) && (this.#i = { w: t.width, h: t.height }, this.#$ && this.#n.size > 0 ? this.fit() : this.#J()));
  }
  #M(t, i = !1) {
    i || (this.#$ = !1), this.#a = t, this.#c.style.transform = `translate(${t.x}px, ${t.y}px) scale(${t.zoom})`, this.#c.style.setProperty("--inv", String(1 / t.zoom)), this.#o.style.backgroundPosition = `${t.x}px ${t.y}px`, this.#b.value = `${Math.round(t.zoom * 100)}%`, this.#H(t.zoom), i ? this.#P() : this.#J();
  }
  /** Reads the area of each note. The scale is a transform, so offsets are world pixels. */
  #et() {
    this.#Y = this.#I.map(
      ({ el: t, spec: i }) => t.offsetWidth > 0 ? { x: i.x, y: i.y, w: t.offsetWidth, h: t.offsetHeight } : x(i)
    ), this.#L = !1, this.#z = 0, this.#H(this.#a.zoom);
  }
  /** Hides each label that meets a note or another board. A pan keeps the zoom and costs nothing. */
  #H(t) {
    if (t === this.#z) return;
    this.#z = t;
    const i = E(this.#e, t, this.#L ? void 0 : this.#Y);
    for (const [s, e] of this.#C)
      e.hidden = i.has(s), this.#n.get(s)?.play.classList.toggle("hd", e.hidden);
  }
  #J() {
    this.#B(), this.#k = setTimeout(() => this.#P(), T);
  }
  #B() {
    this.#k !== null && clearTimeout(this.#k), this.#k = null;
  }
  /**
   * Mounts a frame on each visible board that is wide enough, up to the limit, nearest the
   * middle first. During Play no board shows a frame.
   */
  #P() {
    this.#B();
    const t = this.#a, i = { x: this.#i.w / 2, y: this.#i.h / 2 }, s = (r) => {
      const a = b(t, this.#e.boards[r]);
      return Math.hypot(a.x + a.w / 2 - i.x, a.y + a.h / 2 - i.y);
    }, e = new Set(
      this.#t ? [] : O(this.#e, t, this.#i).filter((r) => this.#e.boards[r].w * t.zoom >= this.#F).sort((r, a) => s(r) - s(a)).slice(0, this.#W)
    ), n = /* @__PURE__ */ new Set();
    for (const r of this.#n.values())
      if (e.has(r.path) && !r.frame) {
        const a = this.#Z(r.spec, this.boardURL(r.path).href);
        a.tabIndex = -1, a.classList.add("ld"), r.el.classList.add("ld"), a.addEventListener(
          "load",
          () => {
            a.classList.remove("ld"), r.frame === a && r.el.classList.remove("ld"), this.#G(a);
          },
          { once: !0 }
        ), r.el.insertBefore(a, r.el.lastChild), r.frame = a, n.add(a);
      } else if (!e.has(r.path) && r.frame) {
        const a = r.frame;
        a.remove(), r.frame = null, r.el.classList.remove("ld"), this.#G(a);
      }
    this.#d === null && this.state === "ready" && (this.#d = n, this.#D());
  }
  #Q(t) {
    const i = this.#o.getBoundingClientRect();
    return { x: t.clientX - i.left, y: t.clientY - i.top };
  }
  #X(t) {
    return (t instanceof Element ? t.closest("[data-board]") : null)?.dataset.board ?? null;
  }
  #it() {
    const t = this.#o;
    t.addEventListener(
      "wheel",
      (e) => {
        if (e.preventDefault(), this.#w && (e.ctrlKey || e.metaKey)) return;
        const n = R(e, this.#i.h);
        "zoom" in n ? this.zoomBy(n.zoom, this.#Q(e)) : this.panBy(n.dx, n.dy);
      },
      { passive: !1 }
    ), t.addEventListener("gesturestart", (e) => {
      e.preventDefault(), this.#w = { scale: 1, at: this.#Q(e) };
    }), t.addEventListener("gesturechange", (e) => {
      const n = this.#w, r = e.scale;
      !n || !(r > 0) || (e.preventDefault(), this.zoomBy(r / n.scale, n.at), n.scale = r);
    }), t.addEventListener("gestureend", () => {
      this.#w = null;
    });
    const i = this.#s;
    i.addEventListener(
      "wheel",
      (e) => {
        (e.ctrlKey || e.metaKey) && e.preventDefault();
      },
      { passive: !1 }
    ), i.addEventListener("gesturestart", (e) => e.preventDefault()), i.addEventListener("keydown", (e) => this.#ot(e)), t.addEventListener("pointerdown", (e) => {
      e.button === 0 && (this.#E = { id: e.pointerId, x: e.clientX, y: e.clientY, moved: !1 });
    }), t.addEventListener("pointermove", (e) => {
      const n = this.#E;
      if (!n || n.id !== e.pointerId) return;
      const r = e.clientX - n.x, a = e.clientY - n.y;
      !n.moved && Math.hypot(r, a) < 3 || (n.moved || (n.moved = !0, t.setPointerCapture(e.pointerId), t.classList.add("drag")), n.x = e.clientX, n.y = e.clientY, this.panBy(r, a));
    });
    const s = (e) => {
      this.#E?.id === e.pointerId && (this.#E = null, t.classList.remove("drag"), t.hasPointerCapture(e.pointerId) && t.releasePointerCapture(e.pointerId));
    };
    t.addEventListener("pointerup", s), t.addEventListener("pointercancel", s), t.addEventListener("dblclick", (e) => {
      const n = this.#X(e.target);
      n && this.play(n);
    }), t.addEventListener("keydown", (e) => this.#st(e)), t.addEventListener("focusin", (e) => {
      t.scrollLeft = t.scrollTop = 0;
      const n = this.#X(e.target);
      if (!n || (this.#N(), this.#i.w === 0 || this.#i.h === 0)) return;
      const r = b(this.#a, this.#e.boards[n]);
      r.x >= 0 && r.y >= 0 && r.x + r.w <= this.#i.w && r.y + r.h <= this.#i.h || this.#M(_(this.#a, this.#e.boards[n], this.#i));
    });
  }
  #st(t) {
    const i = t.shiftKey ? L * 5 : L, s = this.#X(t.target);
    let e = !0;
    t.key === "Enter" && s ? this.play(s) : t.key === "!" || t.code === "Digit1" && t.shiftKey ? this.fit() : t.key === "+" || t.key === "=" ? this.zoomBy(u) : t.key === "-" || t.key === "_" ? this.zoomBy(1 / u) : t.key === "ArrowLeft" ? this.panBy(i, 0) : t.key === "ArrowRight" ? this.panBy(-i, 0) : t.key === "ArrowUp" ? this.panBy(0, i) : t.key === "ArrowDown" ? this.panBy(0, -i) : e = !1, e && t.preventDefault();
  }
  /** The keys of Play. A key in the frame of a board does not come here: board.js posts it. */
  #ot(t) {
    if (t.key === "Escape") this.stop();
    else if (t.key === "ArrowLeft") this.step(-1);
    else if (t.key === "ArrowRight") this.step(1);
    else return;
    t.preventDefault();
  }
}
function l(o, t, i) {
  const s = o.createElement(t);
  return s.className = i, s;
}
function d(o, t, i, s, e = "") {
  const n = o.createElement("button");
  return n.type = "button", n.textContent = t, n.className = e, n.setAttribute("aria-label", i), n.title = i, n.addEventListener("click", s), n;
}
function m(o, t, i, s, e) {
  o.style.left = `${t}px`, o.style.top = `${i}px`, s !== void 0 && (o.style.width = `${s}px`), e !== void 0 && (o.style.height = `${e}px`);
}
if (typeof document < "u" && document.documentElement.hasAttribute("data-trebi-canvas")) {
  const o = document.getElementById("canvas");
  if (o) {
    const t = new W(o, { host: window.trebi ?? null });
    t.load().then(async () => {
      t.title && (document.title = t.title), await t.framesLoaded(), window.trebi?.ready();
    });
  }
}
export {
  W as CanvasViewer
};
