package email

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestBarsBlock(t *testing.T) {
	t.Parallel()
	th := DefaultTheme()
	plain := `{"title":"Hours asleep","min":0,"max":10,"unit":" h","format":"0.0","band":{"from":7,"to":9,"label":"7–9 h"},` +
		`"ref":{"value":5,"label":"last week"},"color":3,"tones":[6,8],"rows":[` +
		`{"label":"Mon","value":5.92},{"label":"Tue","value":7.03},{"label":"Wed","value":8.5,"text":"8 h 30"},{"label":"Thu","value":12},{"label":"Sun"},{"label":"Fri","value":3,"tone":"bad"}]}`
	got, ok := newStyler(th).bars([]byte(plain))
	if !ok {
		t.Fatal("plain bars: not ok")
	}
	tracks := trackWidths(t, got)
	if len(tracks) != 6 {
		t.Fatalf("tracks %v\n%s", tracks, got)
	}
	for i, ws := range tracks {
		var sum float64
		for _, w := range ws {
			sum += w
		}
		if sum < 99.999 || sum > 100.001 {
			t.Errorf("row %d widths %v sum to %v", i, ws, sum)
		}
	}
	// Mon 59.2: fill to 50, the line, fill to 59.2, track to 70, band to 90, track.
	if want := []float64{50, 9.2, 10.8, 20, 10}; !slicesEqual(tracks[0], want) {
		t.Errorf("Mon cells %v, want %v", tracks[0], want)
	}
	tint := mix("#2668b8", th.Surface, 0.27)
	for _, w := range []string{
		">Hours asleep<", "&#9632;</span>&nbsp;7–9 h", "&#9478;</span>&nbsp;last week",
		"border-left:2px dashed " + th.Muted, "background:" + tint,
		"color:#b9801a\">5.9 h<",         // below tones[0] is warn
		"color:" + th.Text + "\">7.0 h<", // between the tones has no tone
		"color:#1d9a6c\">8 h 30<",        // the text wins; at tones[1] is good
		"color:#d0343a\">3.0 h<",         // the row tone wins
		"font-style:italic;color:" + th.Muted + "\">no data<",
		"background:#2668b8;", // palette 3 fills Tue
	} {
		if !strings.Contains(got, w) {
			t.Errorf("plain bars lack %q", w)
		}
	}
	if !strings.Contains(got, "border-radius:5px 0 0 5px;") {
		t.Errorf("the first cell has no radius")
	}

	stacked := `{"title":"Stages","series":[{"name":"Deep","color":"#2c3e9e"},{"name":"REM","color":7},{"name":"Light"},{"name":"Awake","color":"x"}],` +
		`"rows":[{"label":"Mon 30/11","values":[51,86,218,7],"text":"5.9 h","note":"00:12 → 06:14"},{"label":"Sun 06/12","values":[null,null]}]}`
	got, ok = newStyler(th).bars([]byte(stacked))
	if !ok {
		t.Fatal("stacked bars: not ok")
	}
	tracks = trackWidths(t, got)
	if len(tracks) != 2 || !slicesEqual(tracks[0], []float64{14.09, 23.76, 60.22, 1.93}) || len(tracks[1]) != 1 {
		t.Errorf("stacked cells %v", tracks)
	}
	for _, w := range []string{
		"background:#2c3e9e;", "background:#a03aa6;", "background:#2668b8;", "background:#4b4fd6;", // hex, index 7, series 3, bad color is palette 1
		">00:12 → 06:14<", "&#9632;</span>&nbsp;Deep", "&#9632;</span>&nbsp;Awake", ">no data<",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("stacked bars lack %q", w)
		}
	}
	if got, _ := newStyler(th).bars([]byte(strings.Replace(stacked, `"title"`, `"legend":false,"title"`, 1))); strings.Contains(got, "&nbsp;Deep") {
		t.Errorf("legend false shows the legend")
	}

	r := 2
	custom := th.With(job.StyleYAML{Palette: []string{"#123456", "#654321"}, Radius: &r, Font: "Lora"})
	if custom.Font != "Lora,"+th.Font || custom.Radius != 2 || custom.Palette[1] != "#654321" || custom.Accent != th.Accent {
		t.Fatalf("theme with %+v", custom)
	}
	got, _ = newStyler(custom).bars([]byte(`{"color":2,"rows":[{"label":"a","value":1}]}`))
	if !strings.Contains(got, "background:#654321;") || !strings.Contains(got, "border-radius:2px;") {
		t.Errorf("theme palette and radius:\n%s", got)
	}
	for _, bad := range []string{`{"rows":[]}`, `{"rows":`, `[]`} {
		if _, ok := newStyler(th).bars([]byte(bad)); ok {
			t.Errorf("%s: ok", bad)
		}
	}
}

func TestBarsText(t *testing.T) {
	t.Parallel()
	v := func(f float64) *float64 { return &f }
	for _, tc := range []struct {
		b    barsBlock
		r    barsRow
		want string
	}{
		{barsBlock{}, barsRow{Value: v(5.92)}, "5.92"},
		{barsBlock{Format: "0"}, barsRow{Value: v(3349.6)}, "3350"},
		{barsBlock{Format: "0.00", Unit: " ms"}, barsRow{Value: v(47.5)}, "47.50 ms"},
		{barsBlock{Unit: " h"}, barsRow{Values: []*float64{v(1), nil, v(2.5)}}, "3.5 h"},
		{barsBlock{}, barsRow{}, "no data"},
		{barsBlock{}, barsRow{Value: v(1), Text: "one"}, "one"},
	} {
		if got := tc.b.text(tc.r); got != tc.want {
			t.Errorf("text %+v %+v = %q, want %q", tc.b, tc.r, got, tc.want)
		}
	}
	inv := barsBlock{Tones: []float64{10, 20}, Invert: true}
	if inv.tone(barsRow{Value: v(5)}) != "good" || inv.tone(barsRow{Value: v(25)}) != "warn" || inv.tone(barsRow{Value: v(15)}) != "" ||
		inv.tone(barsRow{Tone: "Odd"}) != "neutral" || inv.tone(barsRow{}) != "" {
		t.Error("tone rules")
	}
}

func TestKPITileAndChartImage(t *testing.T) {
	t.Parallel()
	r := NewRenderer()
	th := DefaultTheme()
	for tone, colors := range map[string][2]string{"good": {"#e5f4ec", "#1f7a55"}, "warn": {"#fbf0dc", "#99590c"}, "bad": {"#fdeaea", "#b42318"}, "info": {"#eef1f5", "#5f6878"}, "": {"#eef1f5", "#5f6878"}} {
		got, ok := r.StaticBlock("t-kpi", []byte(`{"text":"64","label":"Resting HR","unit":"bpm","delta":"steady","tone":"`+tone+`","spark":[1,2]}`), th)
		if !ok {
			t.Fatalf("%s: not ok", tone)
		}
		for _, w := range []string{`>64<span style="font-size:13px;font-weight:500;letter-spacing:0;color:` + th.Muted + `"> bpm</span>`,
			"background:" + colors[0] + ";color:" + colors[1] + ";", ">Resting HR<", "border-radius:8px;"} {
			if !strings.Contains(got, w) {
				t.Errorf("%s tile lacks %q:\n%s", tone, w, got)
			}
		}
	}
	got, ok := r.StaticBlock("t-chart", []byte(`{"src":"cid:chart-hr","alt":"Heart <rate>","width":552,"height":220}`), th)
	if !ok || !strings.Contains(got, `<img src="cid:chart-hr" width="552" height="220" alt="Heart &lt;rate&gt;"`) || !strings.Contains(got, "width:100%;height:auto") {
		t.Errorf("chart image %v: %s", ok, got)
	}
	for _, body := range []string{`{"src":"https://x.example/a.png","width":552,"height":220}`, `{"src":"cid:","width":1,"height":1}`, `{"mark":"line"}`} {
		if _, ok := r.StaticBlock("t-chart", []byte(body), th); ok {
			t.Errorf("%s: ok", body)
		}
	}
	if _, ok := r.StaticBlock("t-bars", []byte(`{"rows":[{"label":"a","value":1}]}`), th); !ok {
		t.Error("t-bars has no static form")
	}
}

func slicesEqual(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if d := a[i] - b[i]; d > 0.001 || d < -0.001 {
			return false
		}
	}
	return true
}

// trackWidths gives the cell widths of each bar track in the HTML.
func trackWidths(t *testing.T, html string) [][]float64 {
	t.Helper()
	var out [][]float64
	cell := regexp.MustCompile(`<td width="([0-9.]+)%" style="width:`)
	for _, track := range strings.Split(html, `table-layout:fixed"><tr>`)[1:] {
		track, _, _ = strings.Cut(track, "</tr>")
		var ws []float64
		for _, m := range cell.FindAllStringSubmatch(track, -1) {
			w, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			ws = append(ws, w)
		}
		out = append(out, ws)
	}
	return out
}
