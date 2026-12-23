# The kit catalog

Trebi makes this file from the page library. Load the kit with `<script type="module" src="/_t/app@1/index.js"></script>`.

## Elements

- `t-action`: A plain action or link. Attributes: disabled, href, icon, label, variant. Example: `<t-action href="#/history/new" icon="plus" variant="primary">`
- `t-app`: The app shell: the navigation for three screen sizes, the header, and the detail pane. A hash #/<view>/<id> names the place. Attributes: icon, nav, theme, title. Example: `<t-app nav='[{"id":"history","label":"History","icon":"list"}]' title="Car care">`
- `t-board`: Records by state: one column for each value of a choice field. Attributes: column-field, columns, href, items, records, sort, subtitle-field, title-field, where. Example: `<t-board column-field="kind" records="service" title-field="car">`
- `t-calendar`: Records by date: a month grid and an agenda by day. Attributes: date-field, end-field, href, items, mode, month, records, subtitle-field, title-field, today, week-start, where. Example: `<t-calendar date-field="done_on" href="#/service/{id}" records="service" title-field="kind">`
- `t-cards`: A grid of records as cards. A picture opens large at a tap. A file shows as a link. Attributes: empty-text, href, image-field, min-width, page-size, records, sort, subtitle-field, term, title-field, value-field, where. Example: `<t-cards image-field="photo" records="car" subtitle-field="plate">`
- `t-chat`: The chat of an app. It needs capabilities.chat. Put it in t-app, outside the view sections, so that it stays when the view changes. --t-chat-height sets the height (default 600px; 100% to fill a view). Properties: data (any JSON value, sent with each message), busy (read only). Methods: send(text), stop(), newThread(). Events: chat-open {thread}, chat-turn {thread, turn, result}, chat-error {code, message}. Slots: empty (no message yet), header (before the pickers). The attribute title names a new thread. Attributes: effort, harness, list, model, pickers, placeholder, thread, title. Example: `<t-chat list="" placeholder="Ask about your cars">`
- `t-empty`: The note of a place with nothing to show. The slot holds an action. Attributes: heading, icon, text. Example: `<t-empty heading="No cars yet" icon="inbox">`
- `t-list`: A list of records, or of the items that the page gives. A picture opens large at a tap. A file shows as a link. Attributes: empty-text, group, href, items, meta-fields, page-size, records, sort, subtitle-field, term, title-field, value-field, where. Example: `<t-list href="#/history/{id}" records="service" sort="-done_on" value-field="cost">`
- `t-record-form`: A form that adds or changes one record. The field types give the inputs. An image field takes a photo, and a file field takes a file: each uploads at the pick. Attributes: ai, fields, readonly, record-id, records, submit-label, values. Example: `<t-record-form fields='["car","done_on",{"name":"cost","label":"Price"}]' records="service">`
- `t-record`: The fields of one record. A picture shows small and opens large at a tap. A file shows as a link. Attributes: columns, fields, record-id, records. Example: `<t-record record-id="rec_1" records="service">`
- `t-segment`: A switch between a few values. Attributes: items, label, value. Example: `<t-segment items='[{"value":"open","label":"Open"},{"value":"done","label":"Done"}]' label="State" value="open">`
- `t-sheet`: A bottom sheet on a phone, and a centered dialog on a wider screen. Attributes: heading, open, size. Example: `<t-sheet heading="Add a car">`
- `t-toast`: One short message at a time. A script shows it: TToast.show(text, {tone, action, duration}). Example: `<t-toast>`
- `t-table`: The attributes of t-table: a table of a dataset, a query, the records of a type, or a route of an app. Set one of data, records, or src. A picture opens large at a tap, and a file shows as a link. Above 25,000 records it reads the fast copy and shows the time of its data. The events are select {row}, and open {row, key} when the table has a key. Attributes: columns, data, key, layout, name, page-size, records, search, sort, src, term, where. Example: `<t-table columns="done_on,kind,cost" layout="auto" records="service">`
- `t-chart`: A chart of a dataset or of the records of an app. The spec is trebi-chart/1. Single rows of more than 25,000 records come from the fast copy, with the time of its data. Attributes: data, height, option, records, spec, values, where. Example: `<t-chart records="service" spec='{"mark": "bar", "x": {"field": "done_on", "timeUnit": "month"}, "y": {"field": "cost", "aggregate": "sum"}}'>`
- `t-kpi`: One number of a dataset or of the records of an app. With no data and no records, the element text is the value. Attributes: color, data, delta, format, label, records, spark, tone, trend, unit, value, value-of, where. Example: `<t-kpi format="money" label="Spent this year" records="service" trend="done_on:month" value="sum(cost)" value-of="total">`

## View types

These go in the `views` list of `trebi.json`. A `module` is a `.js` file under `web/`.

- `list`: A list of records. With columns, a table. Keys: columns, group, icon, id, name, record, sort, where. Example: `{"type":"list","name":"History","record":"service","sort":"-done_on"}`
- `gallery`: Records as cards with a picture. Keys: icon, id, image, name, record, sort, where. Example: `{"type":"gallery","name":"Cars","record":"car","image":"photo"}`
- `calendar`: Records by date. Keys: date, end, icon, id, name, record, where. Example: `{"type":"calendar","name":"Schedule","record":"service","date":"done_on"}`
- `board`: Records by state, with drag. Keys: column, icon, id, name, record, sort, where. Example: `{"type":"board","name":"Status","record":"service","column":"status"}`
- `chart`: A chart of records, with number tiles. Keys: icon, id, kpis, mark, name, record, series, where, x, y. Example: `{"type":"chart","name":"Spend","record":"service","x":"done_on:month","y":"sum(cost)"}`
- `form`: A form that adds one record. Keys: fields, icon, id, name, record. Example: `{"type":"form","name":"New service","record":"service"}`
- `custom`: A part of the app itself. The shell sets records and view on it. Keys: element, icon, id, module, name, record. Example: `{"type":"custom","name":"Map","element":"car-map","module":"web/map.js"}`
