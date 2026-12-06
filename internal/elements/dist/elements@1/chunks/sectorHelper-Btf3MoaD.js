import { W as i, m as o, aL as s } from "./extension-D_WX6s5S.js";
function d(e, a, n) {
  var r = e.get("borderRadius");
  if (r == null)
    return n ? {
      cornerRadius: 0
    } : null;
  i(r) || (r = [r, r, r, r]);
  var t = Math.abs(a.r || 0 - a.r0 || 0);
  return {
    cornerRadius: o(r, function(u) {
      return s(u, t);
    })
  };
}
export {
  d as g
};
