import "./index.js";
class i {
  constructor(t, s) {
    this.doc = t, this.trebi = s;
  }
  doc;
  trebi;
  #t = null;
  start() {
    this.#t = this.trebi.on("snapshot", (t) => {
      this.answer(t.request, t.blocks);
    });
  }
  stop() {
    this.#t?.(), this.#t = null;
  }
  async answer(t, s) {
    const o = await this.doc.snapshot(s);
    this.trebi.emit("snapshot.result", { request: t, images: o });
  }
}
if (typeof document < "u" && document.documentElement.hasAttribute("data-trebi-doc")) {
  const e = document.querySelector("t-markdown"), t = window.trebi;
  e && t ? (new i(e, t).start(), e.settled().then(() => t.ready())) : t?.ready();
}
export {
  i as DocViewer
};
