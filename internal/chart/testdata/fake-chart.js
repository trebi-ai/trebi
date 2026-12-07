// A stand-in for ssr@1/chart.js of trebi-elements. It keeps the contract of
// renderChartSVG and draws a simple line of the field spec.y over the rows.
(function () {
	"use strict";
	function group(n, locale) {
		var pt = locale.indexOf("pt") === 0;
		var parts = String(n).split(".");
		var int = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, pt ? "." : ",");
		return parts.length > 1 ? int + (pt ? "," : ".") + parts[1] : int;
	}
	globalThis.renderChartSVG = function (specJSON, rowsJSON, themeJSON, width, height) {
		setTimeout(function () {}, 0);
		clearTimeout(0);
		var spec = JSON.parse(specJSON);
		var rows = rowsJSON ? JSON.parse(rowsJSON) : spec.values || [];
		var theme = JSON.parse(themeJSON);
		if (spec.mark === "loop") {
			for (;;) {}
		}
		if (spec.mark !== "line") throw new Error("spec /mark must be line; got " + JSON.stringify(spec.mark));
		if (!Array.isArray(rows)) throw new Error("rows must be a list of objects");
		var max = 0;
		rows.forEach(function (r) { max = Math.max(max, r[spec.y]); });
		var pad = 20;
		var pts = rows.map(function (r, i) {
			var x = pad + (i * (width - 2 * pad)) / Math.max(1, rows.length - 1);
			var y = height - pad - (r[spec.y] / (max || 1)) * (height - 2 * pad);
			return x.toFixed(1) + "," + y.toFixed(1);
		});
		var labels = rows.map(function (r, i) {
			return '<text x="' + (pad + i * 40) + '" y="14" font-size="10" fill="' + theme.muted + '">' + group(r[spec.y], theme.locale) + "</text>";
		});
		return (
			'<svg xmlns="http://www.w3.org/2000/svg" width="' + width + '" height="' + height + '" viewBox="0 0 ' + width + " " + height + '">' +
			'<rect width="100%" height="100%" fill="' + theme.tooltipBg + '"/>' +
			'<polyline fill="none" stroke-width="6" stroke="' + theme.palette[0] + '" points="' + pts.join(" ") + '"/>' +
			labels.join("") +
			"</svg>"
		);
	};
})();
