const i = "trebi-artifact/1";
function m(r) {
  return { v: i, type: "hello", runtime: r };
}
function k(r, t) {
  const e = {
    v: i,
    type: "request",
    id: t,
    capability: r.capability,
    method: r.method
  };
  return "args" in r && (e.args = r.args), e;
}
function p(r) {
  return { v: i, type: "cancel", id: r };
}
function y(r, t) {
  return { v: i, type: "event", name: r, data: t };
}
function u(r) {
  return typeof r == "object" && r !== null && !Array.isArray(r);
}
function w(r) {
  if (!u(r) || r.v !== i) return null;
  switch (r.type) {
    case "ready":
      return u(r.artifact) && Array.isArray(r.capabilities) ? r : null;
    case "response":
      return typeof r.id == "string" ? r : null;
    case "error":
      return typeof r.id == "string" && u(r.error) && typeof r.error.code == "string" && typeof r.error.message == "string" ? r : null;
    case "event":
      return typeof r.name == "string" ? r : null;
    default:
      return null;
  }
}
class n extends Error {
  code;
  details;
  constructor(t, e, o) {
    super(e), this.name = "BridgeError", this.code = t, this.details = o;
  }
}
const v = "trebi.js/1", E = 3e3;
class x {
  #t;
  #o;
  #r;
  #e = /* @__PURE__ */ new Map();
  #s = /* @__PURE__ */ new Map();
  #h = /* @__PURE__ */ new Map();
  #n = null;
  #i = null;
  #c = null;
  #u = 0;
  constructor(t = window, e = {}) {
    this.#t = t, this.#o = e.runtime ?? v, this.#r = e.helloEveryMs ?? 250, t.addEventListener("message", this.#l);
  }
  /** The ready frame, or null before the handshake ends. */
  get ready() {
    return this.#n;
  }
  /** Sends hello until the host answers ready. Fails with no_host when nobody answers. */
  connect(t = E) {
    return this.#n ? Promise.resolve(this.#n) : (this.#i ??= this.#g(t).finally(() => {
      this.#i = null;
    }), this.#i);
  }
  async request(t, e = {}) {
    await this.connect();
    const o = `r${++this.#u}`;
    return new Promise((s, a) => {
      let h;
      const c = () => g(e.signal?.reason ?? new DOMException("Aborted", "AbortError")), l = () => {
        clearTimeout(h), e.signal?.removeEventListener("abort", c), this.#e.delete(o);
      }, g = (d) => {
        this.#e.has(o) && (l(), this.#a(p(o)), a(d));
      };
      if (e.signal?.aborted) {
        a(e.signal.reason ?? new DOMException("Aborted", "AbortError"));
        return;
      }
      this.#e.set(o, { resolve: (d) => s(d), reject: a, done: l }), e.signal?.addEventListener("abort", c), e.timeoutMs !== void 0 && (h = setTimeout(
        () => g(new n("timeout", `no answer in ${e.timeoutMs} ms`)),
        e.timeoutMs
      )), this.#a(k(t, o), e.transfer);
    });
  }
  /** Listens to an event of the host. It returns a function that stops the listener. */
  on(t, e) {
    const o = this.#s.get(t) ?? /* @__PURE__ */ new Set();
    return o.add(e), this.#s.set(t, o), () => o.delete(e);
  }
  /** The newest data of an event, or undefined when none came. */
  last(t) {
    return this.#h.get(t);
  }
  /** Tells the host about the page. Nobody answers an event. */
  emit(t, e) {
    this.#t.parent !== this.#t && this.#a(y(t, e));
  }
  close() {
    this.#t.removeEventListener("message", this.#l);
    for (const t of [...this.#e.values()])
      t.done(), t.reject(new n("no_host", "the bridge is closed"));
  }
  #g(t) {
    return this.#t.parent === this.#t ? Promise.reject(new n("no_host", "the page has no host")) : new Promise((e, o) => {
      const s = () => this.#a(m(this.#o)), a = setInterval(s, this.#r), h = setTimeout(() => {
        c(), o(new n("no_host", "the host did not answer"));
      }, t), c = () => {
        clearInterval(a), clearTimeout(h), this.#c = null;
      };
      this.#c = (l) => {
        c(), e(l);
      }, s();
    });
  }
  #a(t, e) {
    this.#t.parent.postMessage(t, "*", e);
  }
  #l = (t) => {
    if (t.source !== this.#t.parent) return;
    const e = w(t.data);
    if (e)
      switch (e.type) {
        case "ready":
          this.#n = e, this.#c?.(e);
          return;
        case "response":
          this.#d(e.id, (o) => o.resolve(e.result));
          return;
        case "error":
          this.#d(
            e.id,
            (o) => o.reject(new n(e.error.code, e.error.message, e.error.details))
          );
          return;
        case "event":
          this.#h.set(e.name, e.data);
          for (const o of this.#s.get(e.name) ?? []) o(e.data);
          return;
      }
  };
  #d(t, e) {
    const o = this.#e.get(t);
    o && (o.done(), e(o));
  }
}
const M = {
  index: () => Promise.reject(new Error("the data reader is not loaded")),
  rows: () => Promise.reject(new Error("the data reader is not loaded"))
};
class B {
  constructor(t, e = M) {
    this.bridge = t, this.reader = e;
  }
  bridge;
  reader;
  index(t) {
    return this.reader.index(t);
  }
  rows(t, e) {
    return this.reader.rows(t, e);
  }
  async list() {
    return (await this.bridge.request({
      capability: "data",
      method: "list"
    })).datasets;
  }
  refresh(t, e) {
    return this.bridge.request({
      capability: "data",
      method: "refresh",
      args: { dataset: t, inputs: e }
    });
  }
  append(t, e, o) {
    return this.bridge.request({
      capability: "data",
      method: "append",
      args: { dataset: t, columns: e, rows: o }
    });
  }
}
class A {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  call(t, e, o, s) {
    return this.bridge.request({
      capability: "connectors",
      method: "call",
      args: { connection: t, operation: e, input: o, save_as: s?.saveAs, display: s?.display }
    });
  }
}
class q {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  async get(t, e) {
    return (await this.bridge.request({
      capability: "db",
      method: "get",
      args: { collection: t, key: e }
    })).record;
  }
  put(t, e, o, s) {
    return this.bridge.request({
      capability: "db",
      method: "put",
      args: { collection: t, key: e, doc: o, if_revision: s }
    });
  }
  list(t, e = {}) {
    return this.bridge.request({
      capability: "db",
      method: "list",
      args: { collection: t, ...e }
    });
  }
  async delete(t, e) {
    return (await this.bridge.request({
      capability: "db",
      method: "delete",
      args: { collection: t, key: e }
    })).deleted;
  }
}
class T {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  ask(t, e = {}) {
    return this.bridge.request({
      capability: "ask",
      method: "ask",
      args: { prompt: t, data: e.data, format: e.json ? "json" : "text" }
    });
  }
}
class _ {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  async save(t, e, o = "application/octet-stream") {
    const s = typeof e == "string" ? new TextEncoder().encode(e) : new Uint8Array(e instanceof Blob ? await e.arrayBuffer() : e);
    await this.bridge.request({
      capability: "downloads",
      method: "save",
      args: { name: t, mime: o, content_base64: f(s) }
    });
  }
}
class D {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  async put(t, e, o = "application/octet-stream") {
    const s = new Uint8Array(e instanceof Blob ? await e.arrayBuffer() : e);
    return (await this.bridge.request({
      capability: "assets",
      method: "put",
      args: { name: t, mime: o, content_base64: f(s) }
    })).path;
  }
  async list() {
    return (await this.bridge.request({
      capability: "assets",
      method: "list"
    })).assets;
  }
}
class C {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  async list(t = {}) {
    return (await this.bridge.request({
      capability: "comments",
      method: "list",
      args: t
    })).comments;
  }
  add(t) {
    return this.bridge.request({
      capability: "comments",
      method: "add",
      args: t
    });
  }
}
class I {
  constructor(t) {
    this.bridge = t;
  }
  bridge;
  get() {
    return this.bridge.request({ capability: "user", method: "get" });
  }
}
function f(r) {
  let t = "";
  for (let e = 0; e < r.length; e += 32768)
    t += String.fromCharCode(...r.subarray(e, e + 32768));
  return btoa(t);
}
const L = ':root{--t-radius: 8px;--t-font-sans: "Inter Variable", "Inter", ui-sans-serif, system-ui, sans-serif;--t-font-mono: ui-monospace, "SF Mono", Menlo, monospace}:root,:root[data-theme=dark]{color-scheme:dark;--t-background: oklch(.158 .007 258.4);--t-foreground: oklch(.944 .01 252.8);--t-panel: oklch(.19 .009 255.6);--t-muted: oklch(.216 .013 258.4);--t-muted-foreground: oklch(.668 .026 254);--t-text-faint: oklch(.61 .024 255);--t-accent: oklch(.246 .015 256.8);--t-accent-soft: oklch(.67 .174 270.6 / .2);--t-primary: oklch(.67 .174 270.6);--t-primary-foreground: oklch(.158 .007 258.4);--t-border: oklch(.237 .015 256.8);--t-border-strong: oklch(.282 .019 254.8);--t-border-soft: oklch(.198 .012 256.8);--t-run: oklch(.72 .15 235);--t-ok: oklch(.779 .165 157.3);--t-wait: oklch(.785 .146 73.8);--t-fail: oklch(.663 .193 22.3);--t-idle: oklch(.459 .025 252.7);--t-overlay-shadow: 0 8px 24px oklch(0 0 0 / .502);--t-chart-1: oklch(.7 .17 270);--t-chart-2: oklch(.8 .15 160);--t-chart-3: oklch(.72 .15 235);--t-chart-4: oklch(.82 .14 75);--t-chart-5: oklch(.68 .19 22);--t-chart-6: oklch(.8 .1 210);--t-chart-7: oklch(.7 .17 320);--t-chart-8: oklch(.82 .12 120)}:root[data-theme=light]{color-scheme:light;--t-background: oklch(.979 .003 264.5);--t-foreground: oklch(.206 .019 252.1);--t-panel: oklch(1 0 89.9);--t-muted: oklch(.963 .005 258.3);--t-muted-foreground: oklch(.505 .027 252.4);--t-text-faint: oklch(.54 .023 252.6);--t-accent: oklch(.933 .007 260.7);--t-accent-soft: oklch(.526 .199 268 / .133);--t-primary: oklch(.526 .199 268);--t-primary-foreground: oklch(1 0 89.9);--t-border: oklch(.941 .008 253.9);--t-border-strong: oklch(.911 .011 256.7);--t-border-soft: oklch(.955 .006 256);--t-run: oklch(.6 .16 240);--t-ok: oklch(.622 .133 162.3);--t-wait: oklch(.605 .135 65.7);--t-fail: oklch(.589 .197 22.3);--t-idle: oklch(.717 .021 250.5);--t-overlay-shadow: 0 8px 24px oklch(.208 .04 265.8 / .122);--t-chart-1: oklch(.52 .2 268);--t-chart-2: oklch(.62 .14 160);--t-chart-3: oklch(.55 .16 240);--t-chart-4: oklch(.64 .14 75);--t-chart-5: oklch(.57 .2 22);--t-chart-6: oklch(.62 .11 210);--t-chart-7: oklch(.55 .19 320);--t-chart-8: oklch(.63 .14 120)}@media(prefers-color-scheme:light){:root:not([data-theme=dark]){color-scheme:light;--t-background: oklch(.979 .003 264.5);--t-foreground: oklch(.206 .019 252.1);--t-panel: oklch(1 0 89.9);--t-muted: oklch(.963 .005 258.3);--t-muted-foreground: oklch(.505 .027 252.4);--t-text-faint: oklch(.54 .023 252.6);--t-accent: oklch(.933 .007 260.7);--t-accent-soft: oklch(.526 .199 268 / .133);--t-primary: oklch(.526 .199 268);--t-primary-foreground: oklch(1 0 89.9);--t-border: oklch(.941 .008 253.9);--t-border-strong: oklch(.911 .011 256.7);--t-border-soft: oklch(.955 .006 256);--t-run: oklch(.6 .16 240);--t-ok: oklch(.622 .133 162.3);--t-wait: oklch(.605 .135 65.7);--t-fail: oklch(.589 .197 22.3);--t-idle: oklch(.717 .021 250.5);--t-overlay-shadow: 0 8px 24px oklch(.208 .04 265.8 / .122);--t-chart-1: oklch(.52 .2 268);--t-chart-2: oklch(.62 .14 160);--t-chart-3: oklch(.55 .16 240);--t-chart-4: oklch(.64 .14 75);--t-chart-5: oklch(.57 .2 22);--t-chart-6: oklch(.62 .11 210);--t-chart-7: oklch(.55 .19 320);--t-chart-8: oklch(.63 .14 120)}}';
function R(r, t = document.documentElement) {
  t.dataset.theme = r.mode, t.style.colorScheme = r.mode;
}
const b = "trebi-defaults";
function S(r = document) {
  if (r.getElementById(b)) return;
  const t = r.createElement("style");
  t.id = b, t.textContent = L, r.head.prepend(t);
}
class j {
  protocol = i;
  #t;
  #o = /* @__PURE__ */ new Map();
  #r;
  #e = !1;
  constructor(t, e = {}) {
    this.#t = t, this.#r = e.data;
    const o = e.root ?? (typeof document > "u" ? null : document.documentElement);
    o && t.on("theme", (s) => R(s, o));
  }
  async use(t) {
    let e = [];
    try {
      e = (await this.#t.connect()).capabilities;
    } catch (s) {
      if (!(s instanceof n) || s.code !== "no_host") throw s;
      if (t !== "data" || !this.#r) return null;
      e = ["data"];
    }
    if (!e.includes(t)) return null;
    let o = this.#o.get(t);
    return o || (o = this.#s(t), this.#o.set(t, o)), o;
  }
  theme() {
    return this.#t.last("theme") ?? null;
  }
  onTheme(t) {
    return this.#t.on("theme", t);
  }
  onDatasetChanged(t) {
    return this.#t.on("dataset.changed", t);
  }
  on(t, e) {
    return this.#t.on(t, e);
  }
  emit(t, e) {
    this.#t.emit(t, e);
  }
  ready() {
    this.#e || (this.#e = !0, this.#t.emit("page.ready", void 0));
  }
  #s(t) {
    const e = this.#t;
    switch (t) {
      case "data":
        return new B(e, this.#r);
      case "connectors":
        return new A(e);
      case "db":
        return new q(e);
      case "ask":
        return new T(e);
      case "downloads":
        return new _(e);
      case "assets":
        return new D(e);
      case "comments":
        return new C(e);
      case "user":
        return new I(e);
    }
    throw new n("not_declared", `unknown capability ${t}`);
  }
}
const O = {
  index: async (r) => (await import("./chunks/registry-BWO-glrF.js").then((t) => t.r)).DataRegistry.of().data.index(r),
  rows: async (r, t) => (await import("./chunks/registry-BWO-glrF.js").then((e) => e.r)).DataRegistry.of().data.rows(r, t)
};
function P(r = window, t = {}) {
  if (r.trebi) return r.trebi;
  S(r.document);
  const e = new x(r), o = new j(e, { data: O, ...t });
  r.trebi = o, e.connect().catch(() => {
  });
  const s = () => {
    r.document.documentElement.getAttribute("data-trebi-ready") !== "manual" && o.ready();
  };
  return r.document.readyState === "complete" ? s() : r.addEventListener("load", s, { once: !0 }), o;
}
typeof window < "u" && P();
export {
  x as Bridge,
  n as BridgeError,
  j as TrebiRuntime,
  P as install
};
