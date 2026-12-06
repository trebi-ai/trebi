import "./index.js";
class i {
  constructor(t, e) {
    this.doc = t, this.trebi = e;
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
  async answer(t, e) {
    const o = await this.doc.snapshot(e);
    this.trebi.emit("snapshot.result", { request: t, images: o });
  }
}
if (typeof document < "u" && document.documentElement.hasAttribute("data-trebi-doc")) {
  const s = document.querySelector("t-markdown");
  s && window.trebi && new i(s, window.trebi).start();
}
export {
  i as DocViewer
};
