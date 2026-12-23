import { deepStrictEqual as equal, throws } from "node:assert";
import { mkdtempSync, readdirSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { openRecords, RecordsError } from "../bun/mod.ts";

const fixtures = new URL(
  "../../records/testdata/conformance/",
  import.meta.url,
);

type Spec = Record<
  string,
  {
    title?: string;
    scope?: string;
    fields: Record<string, Record<string, unknown>>;
  }
>;

/** Makes the file that the daemon makes: the description and the tables. */
function prepare(spec: Spec): { path: string; db: DatabaseSync } {
  const path = mkdtempSync(tmpdir() + "/records-") + "/app.db";
  const db = new DatabaseSync(path);
  db.exec(
    "CREATE TABLE _trebi_schema (id INTEGER PRIMARY KEY, spec_json TEXT)",
  );
  db.prepare("INSERT INTO _trebi_schema VALUES (1, ?)").run(
    JSON.stringify(spec),
  );
  const sql: Record<string, string> = {
    number: "REAL",
    money: "INTEGER",
    duration: "INTEGER",
    yes_no: "INTEGER",
  };
  for (const [name, type] of Object.entries(spec)) {
    const columns = Object.entries(type.fields).map(([field, f]) =>
      `"${field}" ${sql[f.type as string] ?? "TEXT"}`
    );
    db.exec(
      `CREATE TABLE "${name}" (id TEXT PRIMARY KEY, revision INTEGER, created_at TEXT, updated_at TEXT, owner TEXT, ${columns}) STRICT`,
    );
  }
  return { path, db };
}

const fault = (code: string, details?: unknown) => (e: unknown) => {
  equal(e instanceof RecordsError && e.code, code);
  if (details) equal((e as RecordsError).details, details);
  return true;
};

test("Records takes and refuses the values of the daemon", () => {
  for (const entry of readdirSync(fixtures)) {
    const { field, cases } = JSON.parse(
      readFileSync(new URL(entry, fixtures), "utf8"),
    );
    const { path, db } = prepare({
      car: { fields: { name: { type: "text" } } },
      x: { fields: { f: field } },
    });
    db.exec("INSERT INTO car (id, revision) VALUES ('rec_01jfx3a', 1)");
    const records = openRecords(path);
    for (const c of cases) {
      const where = `${entry} ${c.name}`;
      if (c.error) {
        throws(
          () => records.add("x", { f: c.in }),
          fault("invalid", {
            fields: [{ field: "fields.f", message: c.error }],
          }),
          where,
        );
        continue;
      }
      const item = records.add("x", { f: c.in });
      const row = db.prepare("SELECT f FROM x WHERE id=?").get(item.id)!;
      equal(row.f, c.stored, where);
      equal(records.get("x", item.id), item, where);
      // The value of the wire gives the same stored value.
      const again = records.add("x", { f: item.fields.f });
      equal(again.fields.f, item.fields.f, where);
    }
    records.close();
    db.close();
  }
});

test("Records writes, lists, and removes", () => {
  const { path, db } = prepare({
    car: {
      title: "name",
      fields: { name: { type: "text", required: true } },
    },
    service: {
      fields: {
        kind: { type: "text", default: "Oil" },
        cost: { type: "money", currency: "BRL" },
        car: { type: "link", to: "car" },
      },
    },
    trip: { fields: { car: { type: "link", to: "car", on_remove: "clear" } } },
  });
  const records = openRecords(path);
  const car = records.add("car", { name: "Civic" }, { id: "civic" });
  equal([car.id, car.title, car.revision], ["civic", "Civic", 1]);
  throws(
    () => records.add("car", { name: "Fit" }, { id: "civic" }),
    fault("conflict"),
  );
  throws(() => records.add("car", {}), fault("invalid"));
  throws(() => records.add("boat", {}), fault("not_found"));
  throws(() => records.get("car", "none"), fault("not_found"));

  const costs = [320.5, 10, null, 99];
  for (const cost of costs) records.add("service", { cost, car: "civic" });
  const query = { sort: ["-cost"], limit: 3, count: true };
  const first = records.list("service", query);
  const rest = records.list("service", {
    ...query,
    cursor: first.next_cursor,
  });
  equal(
    [...first.items, ...rest.items].map((r) => r.fields.cost),
    [320.5, 99, 10, null],
  );
  equal([first.total, rest.next_cursor, first.items[0].fields.kind], [
    4,
    undefined,
    "Oil",
  ]);
  equal(
    records.list("service", {
      where: [{ field: "cost", op: "gt", value: 50 }],
      q: "oI",
    }).items.length,
    2,
  );
  throws(
    () => records.list("service", { cursor: first.next_cursor }),
    fault("validation", { param: "cursor" }),
  );

  const changed = records.change("car", "civic", { name: "Civic 2" }, {
    ifRevision: 1,
  });
  equal([changed.revision, changed.fields.name], [2, "Civic 2"]);
  throws(
    () => records.change("car", "civic", {}, { ifRevision: 1 }),
    fault("conflict", { revision: 2 }),
  );
  throws(
    () => records.change("car", "civic", { name: null }),
    fault("invalid"),
  );

  const trip = records.add("trip", { car: "civic" });
  throws(
    () => records.remove("car", "civic"),
    fault("in_use", { type: "service", field: "car", count: 4 }),
  );
  for (const r of records.list("service").items) {
    records.remove("service", r.id);
  }
  equal(records.remove("car", "civic"), { id: "civic", removed: true });
  const cleared = records.get("trip", trip.id);
  equal([cleared.fields.car, cleared.revision], [null, 2]);
  records.close();
  db.close();
});

test("Records sets an owner and checks the names", () => {
  const fields = { name: { type: "text" }, driver: { type: "person" } };
  const { path, db } = prepare({ trip: { scope: "each_person", fields } });
  const records = openRecords(path);
  // With no list of Trebi, each name passes and no record gets an owner.
  equal(records.add("trip", { driver: "Nobody" }).fields.owner, null);
  db.exec("CREATE TABLE _trebi_people (id INTEGER PRIMARY KEY, names TEXT)");
  db.prepare("INSERT INTO _trebi_people VALUES (1, ?)").run(
    JSON.stringify(["Ana", "Ana", "Bo"]),
  );
  const trip = records.add("trip", { driver: "bo" });
  equal([trip.fields.driver, trip.fields.owner], ["Bo", "Ana"]);
  equal(records.change("trip", trip.id, { owner: "BO" }).fields.owner, "Bo");
  for (
    const values of [
      { owner: "Cy" },
      { owner: "" },
      { owner: null },
      { driver: "Cy" },
    ]
  ) {
    throws(() => records.add("trip", values), fault("invalid"));
  }
  records.close();
  db.close();
});
