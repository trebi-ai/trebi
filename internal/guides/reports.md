---
topic: reports
title: Reports
description: Make a report from a template and a schema, fill it with data from a job, preview it, and send it by email.
---

# Reports

A report is a doc that Trebi fills from data. The owner writes a template and a schema one time. Each job run writes only the data. Trebi checks the data, fills the template, and sends the same layout each time.

## When to use a report

Use a report for each mail or page that a job makes again and again: a weekly digest, a list of cars, a daily status. Do not let a job run write the HTML or the Markdown layout of the mail itself. A run that writes the layout makes a different mail each time, and doctor shows the finding `email_html_by_hand` for its job.

A report that can wait does not need an email. Save it, and tell people about it with `trebi notify send --title "<one line>" --artifact <name>`: from a job, it goes to the Inbox and the next digest. See `trebi guide inbox-and-alerts`.

Use a plain doc or `trebi email send --text` for a mail that you send one time.

## The bundle

A report is a folder with these files:

| File | What it is |
|---|---|
| `trebi.json` | the manifest, with `"type": "doc"` and the `report` block |
| `report.md.tmpl` | the Go template that makes `doc.md` |
| `schema.json` | the JSON Schema of the data |
| `example.json` | optional: example data. Trebi fills the template with it on each save of the template, so a bad template fails at once |
| `data.json` | the data of the newest run. A job writes it; you do not make it |
| `doc.md` | the result. Trebi writes it on each save. Do not save it yourself; a save with `doc.md` fails with `invalid` |

The `report` block has these keys. All keys are optional.

```json
{
  "type": "doc",
  "report": {
    "template": "report.md.tmpl",
    "schema": "schema.json",
    "data": "data.json",
    "example": "example.json",
    "subject": "Cars in {{.city}}: {{len .cars}} new",
    "to": ["ana@example.com"],
    "locale": "pt-BR",
    "theme": {"accent": "#0f766e", "logo": "https://acme.com/logo.png", "footer": "Acme Ops", "palette": ["#4b4fd6", "#1d9a6c"], "font": "Inter", "radius": 8}
  }
}
```

- `template`, `schema`, and `data` have the defaults shown. `example` has no default. With no `example`, Trebi does not fill an example.
- `subject` is a Go template on the data. Trebi puts it on one line. A job run always uses this subject.
- `to` is the list of recipients when a send gives no `--to`. The send gate checks these addresses too.
- `locale` sets the number, money, and date format. The default is `en-US`.
- `theme` has the keys of `email.style` (`accent`, `logo`, `footer`, `palette`, `font`, `radius`). It changes only the keys that it sets, over the `email.style` of the workspace and of the agent. `accent`, `logo`, and `footer` change the mail. `palette` (1 to 8 colors such as `#4b4fd6`) sets the series colors, `font` (one font family name) sets the text font, and `radius` (0 to 24 px) sets the corners. These three change the page and the mail. The chart image in a mail uses `palette`, but it keeps the Inter font.

The schema is a JSON Schema object. The data is one JSON object. Use `required` for each key that the template reads with `.key`.

```json
{
  "type": "object",
  "required": ["city", "cars"],
  "properties": {
    "city": {"type": "string"},
    "cars": {"type": "array", "items": {"type": "object", "required": ["name", "price"],
      "properties": {"name": {"type": "string"}, "price": {"type": "number"}, "photo": {"type": "string"}}}}
  }
}
```

## The template

`report.md.tmpl` is a Go `text/template` that writes Markdown. The data is `.`. A key that is not in the data stops the fill with an error. For an optional key, use `index . "key"`: it gives no value, and `dict` then drops the key.

```text
# Cars in {{.city}}

{{template "kpis" (list (dict "label" "Cars" "value" (len .cars)) (dict "label" "Average" "value" (brl .avg) "delta" (pct .change) "tone" "good"))}}

{{range .cars}}
{{template "card" (dict "heading" .name "href" (index . "url") "subtitle" (brl .price) "image" (index . "photo") "facts" (list (dict "label" "Year" "value" .year) (dict "label" "Km" "value" (num .km))))}}
{{end}}

{{template "table" (dict "columns" (list (dict "key" "name" "label" "Car") (dict "key" "price" "label" "Price" "align" "right")) "rows" .cars)}}

{{template "callout" (dict "kind" "warning" "text" "Prices change each day.")}}
```

### House partials

Each partial starts and ends with a new line. Put each call on its own line. Trebi gives each element block an id from its element and its place, for example `card-1` or `kpi-2`.

| Partial | Call | Result |
|---|---|---|
| `card` | `{{template "card" (dict "heading" .name "subtitle" (brl .price) "image" .photo "facts" (list (dict "label" "Year" "value" .year)))}}` | a `t-card` block. The keys are `heading`, `href`, `subtitle`, `badge`, `tone` (`good`, `warn`, `bad`, `info`), `tag`, `facts` (a list of text or of `label` and `value`), `image`, and `text` (Markdown) |
| `kpi` | `{{template "kpi" (dict "label" "Resting HR" "value" 64 "unit" "bpm" "delta" "+3" "tone" "good" "spark" (pluck .days "rhr"))}}` | one literal `t-kpi` tile. The keys are `label`, `value`, `unit` (small text after the value), `delta` (a pill), `tone` (`good`, `warn`, `bad`, `info`; with no tone, `+` is good and `-` is bad), `spark` (a list of numbers for a small trend line on the page; the mail omits it), and `color` (the color of the trend line) |
| `kpis` | `{{template "kpis" (list (dict "label" "Cars" "value" 12) (dict "label" "Low" "value" (brl 50000)))}}` | one `kpi` for each item. A mail shows them as tiles, three on a row |
| `table` | `{{template "table" (dict "columns" (list (dict "key" "name" "label" "Car") (dict "key" "price" "label" "Price" "align" "right")) "rows" .cars)}}` | a Markdown table. `label` is optional. `align` is `left`, `right`, or `center`. Trebi escapes each cell |
| `callout` | `{{template "callout" (dict "kind" "warning" "text" "Prices change each day.")}}` | an alert. `kind` is `note` (the default), `tip`, `important`, `warning`, or `caution` |
| `bars` | `{{template "bars" (dict "title" "Hours asleep" "rows" .days "key" "hours" "label" "day" "date" "Mon" "format" "0.0" "unit" " h" "max" 9.5 "band" (dict "from" 7 "to" 9 "label" "7–9 h") "tones" (list 6 7))}}` | a `t-bars` block: one colored bar for each item of `rows`. See "Bars" below |
| `chart` | `{{template "chart" (dict "title" "Resting HR" "spec" (dict "mark" "line" "x" (dict "field" "day") "y" (dict "field" "rhr")) "values" .days "height" 220)}}` | a `t-chart` block with its rows in the block. `spec` is a trebi-chart/1 spec. `values` is a list of objects, `height` is 40 to 2000 px, and `title` fills an empty `spec.title`. A category x axis with no `sort` keeps the order of the rows. A mail shows the chart as an image |

### Bars

The `bars` partial writes one `t-bars` block from a list of items.

- `rows` is the list. `key` names the value field of each item. A field can be a dotted path, such as `stages.deep`. An item with no value shows "no data".
- `series` makes stacked bars: a list of `name`, `key`, and `color`. Each bar fills the track, and each part is its share of the sum. A legend shows the names.
- `label` names the label field (the default is `label`). `date` formats that field with a Go layout, for example `"Mon"` or `"Mon 02/01"`.
- `text`, `note`, and `tone` name item fields. `text` replaces the number at the end of the bar. `note` is a short column between the label and the bar. `tone` is `good`, `warn`, `bad`, or `info`, and it colors the bar.
- `min` and `max` set the range of the track. The default `max` is the largest value.
- `unit` comes after the number. `format` sets the decimals: `"0"` or `"0.0"`. It adds no group marks. For a number such as 3,349, put the text in a field and name it with `text`.
- `band` (`from`, `to`, `label`) shades a range. `ref` (`value`, `label`) draws a dashed line. The labels show next to the title.
- `color` is a palette index from 1 to 8 or a color such as `#2668b8`. `tones` is `[a, b]`: a value below `a` is warn, a value at or above `b` is good. `invert` true swaps warn and good. `legend` false hides the legend.

```text
{{template "bars" (dict "title" "Stages" "rows" .nights "label" "day" "date" "Mon 02/01" "text" "hours" "note" "span"
  "series" (list (dict "name" "Deep" "key" "stages.deep" "color" "#2c3e9e") (dict "name" "REM" "key" "stages.rem") (dict "name" "Light" "key" "stages.light")))}}
```

### Functions

| Function | Example | Result |
|---|---|---|
| `dict` | `dict "label" "Cars" "value" 3` | a map. A key with no value drops |
| `list` | `list 1 2 3` | a list |
| `json` | `json .cars` | JSON on one line |
| `md` | `md .name` | the text with the Markdown marks and `\|` escaped, on one line |
| `num` | `num 1234.5`, `num 1234.5 2` | `1,234.5`, `1,234.50` in en-US. The second number is the decimals |
| `money` | `money 12.5`, `money 12.5 "EUR"` | `$12.50`, `€12.50` in en-US. The default currency comes from the locale |
| `brl` | `brl 1234.5`, `brl 198900 0` | `R$ 1.234,50`, `R$ 198.900` in each locale. The second number is the decimals |
| `int` | `int 3.9` | `3` |
| `pct` | `pct 0.125`, `pct -0.031 2` | `+12.5%`, `-3.10%`. The value is a ratio |
| `date` | `date "Mon, 2 Jan" .day` | the date with a Go layout. pt-BR gives `seg, 7 dez`. The value is RFC 3339 or `YYYY-MM-DD` |
| `default` | `default "none" .note` | `.note`, or `none` when `.note` is empty. Zero and false stay |
| `join` | `join ", " .tags` | the items of a list as one text |
| `bytes` | `bytes 1536` | `1.5 KiB`. Steps of 1024 up to PiB |
| `short` | `short 1250000` | `1.3M`. Steps of 1000: K, M, B, T |
| `lower`, `upper` | `lower .tier` | the text in lower or upper case |
| `replace` | `replace .repo "/" " / "` | the text with each `/` replaced |
| `add`, `sub`, `mul`, `div` | `div .total .count` | the result as a number. `div` by zero is an error |
| `tone` | `tone .late 3 10` | `good` below 3, `warn` from 3, `bad` from 10. When the second number is larger than the third, a lower value is worse |
| `pluck` | `pluck .days "rhr"` | a list of the `rhr` field of each item. An item with no field gives no value. Use it for `spark` |

### Numbers and zero

- `add`, `sub`, `mul`, and `div` give a decimal number. Put `int` around the result before `printf "%d"`.
- `if`, `with`, `and`, and `or` treat 0 as empty. To show a value that can be 0, test the key, not the value: `{{if ne (index . "count") nil}}{{.count}}{{end}}`.

### Change a partial or the theme

A `{{define}}` with the name of a house partial replaces it in this report:

```text
{{define "card"}}
**{{.heading}}**: {{.subtitle}}
{{end}}
{{range .cars}}{{template "card" (dict "heading" .name "subtitle" (brl .price))}}{{end}}
```

You can change the look in four layers. Use the first layer that does the change:

1. `report.theme`: the palette, the font, the corners, the accent, the logo, and the footer.
2. The keys of an element: `color`, `tones`, `band`, and `unit` of `bars`, or the `spec` of `chart`.
3. A `{{define}}` that replaces a partial.
4. The `option` key of a chart spec: a raw Apache ECharts option. It changes the page and the chart image of the mail.

Do not put HTML or a style in the template. Trebi removes raw HTML from the Markdown.

## Save the report

The user, the assistant, or the agent that owns the report saves the template and the schema. Save the whole folder, and give the report to the agent whose jobs fill it:

```bash
trebi artifact put cars --dir ./cars --owner agent:ellis --title "Cars"
```

- In a run of that agent, `--owner` is not necessary.
- Each save of the template, the schema, the example, or `trebi.json` fills the template with `example.json`. A bad template fails the save.
- With no data, `doc.md` says "This report has no data yet." A report with no data cannot be sent.
- A job run can save only the data. A job run that changes the template or the schema fails with `forbidden`. The message names the agent that can make the change. Ask the user, the assistant, or that agent.

## Preview

`trebi artifact render` fills a version and saves nothing:

```bash
trebi artifact render cars                                  # Markdown, from the data, else the example
trebi artifact render cars --data try.json                  # other data
trebi artifact render cars@3 --format html --out cars.html  # one HTML page
trebi artifact render cars --format email --out mail.html   # the whole mail; it sends nothing
```

Look at the `email` render before the first send. It shows the subject, the recipients, the cards, and the trace footer.

## The parts of a report job

A job that fills a report does three parts, in this sequence:

1. Collect the facts, and write them to `data.json`. The file must agree with `schema.json`.
2. Save the data: `trebi artifact put cars --data data.json`. Trebi checks the data and fills the template into a new version.
3. Tell the people. When the report can wait, run `trebi notify send --title "3 new cars" --artifact cars`. When they want an email, run `trebi email send --artifact cars`. With no `--to`, the mail goes to the `to` of the report. The subject comes from the report.

Write the job text like this:

```markdown
Find the new cars and write them to data.json (schema: `trebi artifact cat cars schema.json`).
Then run `trebi artifact put cars --data data.json` and `trebi email send --artifact cars`.
If the put fails, fix data.json at the path in the error and run it again.
```

A JOB.md `artifacts:` entry with the name of a report also fills it at the end of the run, from the file of the entry.

## Errors

A failed fill gives `invalid` (HTTP 422). `details.fields` names each problem:

```json
{"error": {"code": "invalid", "message": "invalid artifact: data.cars[2].price: must be a number",
  "details": {"fields": [{"field": "data.cars[2].price", "message": "must be a number"}]}}}
```

- A data error names the item: `data.cars[2].price: must be a number`, `data.city: is required`.
- An example error starts with `example.`.
- A template error names the file and the line: `report.md.tmpl:12: ...`. A subject error names `manifest.report.subject`.
- A change of the template from a job run gives `forbidden` (HTTP 403).
- A report name that a job run cannot find gives `not_found`.

## Card photos

On each fill, Trebi copies the `https` `image` of each card into `assets/` of the version. It keeps the original address in `image-source`. The limits are 30 pictures and 2 MiB for each picture, of type PNG, JPEG, WebP, or GIF. Trebi gets pictures only from public addresses. A picture that fails keeps `image-source` and an empty `image`. The page shows the copy when there is one, else the `image-source` address, so the picture stays when the site removes it. A mail shows the `image-source` address.

## The mail

A mail cannot run the elements. A `t-card`, a `t-bars`, and a literal `t-kpi` show as static parts. A `t-chart` with `values`, or with a dataset of at most 5,000 rows, shows as an image in the mail. A mail has at most 8 chart images. When a chart image fails or the mail has 8 images, the chart becomes a table of its first 20 rows. A `t-table` with a dataset becomes a table of its first 20 rows. Another element becomes a link to the report. The mail has a button that opens the full report.

Trebi adds a trace footer to each mail from a run or a conversation. It names the job, the agent, or the assistant, links the run, and links the report version. The text part ends with the same lines. Do not write a footer, a run link, or a report link in the template. The links use `ui.public_url`, else the address of the daemon.

## Related guides

`artifacts`, `email-format`, `jobs-and-scheduling`
