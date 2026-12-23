// The records of the app, in the file that Trebi makes. The value rules are the rules of Trebi.
// This module never makes or changes a table.
import process from "node:process";
import { createHash } from "node:crypto";
import { posix } from "node:path";
import type { DatabaseSync } from "node:sqlite";
import { Database } from "./database.ts";

export type RecordValue = string | number | boolean | string[] | null;

export interface RecordItem {
  id: string;
  type: string;
  revision: number;
  created_at: string;
  updated_at: string;
  title: string;
  fields: Record<string, RecordValue>;
}

export interface RecordPage {
  items: RecordItem[];
  next_cursor?: string;
  total?: number;
}

export interface RecordFilter {
  field: string;
  op:
    | "eq"
    | "ne"
    | "lt"
    | "lte"
    | "gt"
    | "gte"
    | "in"
    | "has"
    | "contains"
    | "empty";
  /** A list is for `in`. */
  value: string | number | boolean | string[];
}

export interface RecordQuery {
  where?: RecordFilter[];
  q?: string;
  /** A field name, with `-` for descending. */
  sort?: string[];
  limit?: number;
  cursor?: string;
  /** Adds `total` to the page. */
  count?: boolean;
}

export type RecordsErrorCode =
  | "not_found"
  | "invalid"
  | "validation"
  | "conflict"
  | "in_use";

export class RecordsError extends Error {
  constructor(
    readonly code: RecordsErrorCode,
    message: string,
    readonly details?: Record<string, unknown>,
  ) {
    super(message);
    this.name = "RecordsError";
  }
}

/** Opens the records of the database at db. The default is the database of the app. */
export function openRecords(db?: string): Records {
  const path = db ?? process.env.TREBI_APP_DB;
  if (!path) throw new Error("TREBI_APP_DB is not set");
  return new Records(new Database(path).open());
}

type Stored = string | number | bigint | null;
type Row = Record<string, Stored>;
type Values = Record<string, unknown>;
type Fault = { field: string; message: string };

// The decimals of each currency that does not have 2.
const SCALES: Record<number, string> = {
  0: "ADP AFN ALL AMD BIF BYR CLP COP DJF ESP GNF GYD IDR IQD IRR ISK ITL JPY KMF KPW KRW LAK LBP LUF MGA MGF MMK MNT MRO MUR PKR PYG RSD RWF SLL SOS STD SYP TMM TRL TZS UGX UYI UZS VND VUV XAF XOF XPF YER ZMK ZWD",
  3: "BHD JOD KWD LYD OMR TND",
  4: "CLF",
};
const ID = /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/;
const NUMBER =
  /^(-?)([0-9]{1,30})(?:\.([0-9]{1,30}))?(?:[eE]([+-]?[0-9]{1,2}))?$/;
const BY_DAY = /^([+-]?[1-9][0-9]?)?(MO|TU|WE|TH|FR|SA|SU)$/;
const IMAGES = [".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".avif"];
const MAX_INT = 2n ** 63n - 1n;
const NANOS: Record<string, number> = {
  ns: 1,
  us: 1e3,
  "µs": 1e3,
  "μs": 1e3,
  ms: 1e6,
  s: 1e9,
  m: 6e10,
  h: 3.6e12,
};
const SQL_OPS: Record<string, string> = {
  eq: "=",
  ne: "IS NOT",
  lt: "<",
  lte: "<=",
  gt: ">",
  gte: ">=",
};

const quote = (name: string) => `"${name.replaceAll('"', '""')}"`;

/** A date that the calendar has, or undefined. */
function day(y: string, m: string, d: string): Date | undefined {
  const t = new Date(0);
  t.setUTCFullYear(Number(y), Number(m) - 1, Number(d));
  return t.getUTCMonth() === Number(m) - 1 && t.getUTCDate() === Number(d)
    ? t
    : undefined;
}

/** One field of the applied description. */
class Field {
  readonly type: string;
  constructor(readonly name: string, readonly spec: Values) {
    this.type = spec.type as string;
  }

  get required(): boolean {
    return this.spec.required === true;
  }

  get sqlType(): "number" | "text" | "integer" {
    if (this.type === "number") return "number";
    return ["money", "duration", "yes_no"].includes(this.type)
      ? "integer"
      : "text";
  }

  private get options(): string[] {
    return (this.spec.options as string[]) ?? [];
  }

  private get scale(): number {
    const code = this.spec.currency as string;
    const found = Object.entries(SCALES).find(([, codes]) =>
      codes.split(" ").includes(code)
    );
    return found ? Number(found[0]) : 2;
  }

  /** The value to store, or null for no value. An Error says why the field does not take it. */
  store(v: unknown): Stored {
    if (v === null || v === undefined) return null;
    if (this.type === "yes_no") {
      if (v === true || v === "yes" || v === "true" || v === "1") return 1n;
      if (v === false || v === "no" || v === "false" || v === "0") return 0n;
      throw new Error("must be yes or no");
    }
    if (this.type === "tags") return this.tags(v);
    const numeric = ["number", "money", "duration"].includes(this.type);
    const text = numeric && typeof v === "number" ? String(v) : v;
    if (typeof text !== "string") throw this.wants();
    switch (this.type) {
      case "text":
      case "long_text":
      case "person":
        return this.text(text);
      case "number":
        return this.number(text);
      case "money":
        return this.money(text);
      case "duration":
        return this.duration(text);
      case "date": {
        const m = /^(\d{4})-(\d\d)-(\d\d)$/.exec(text);
        if (!m || !day(m[1]!, m[2]!, m[3]!)) throw this.wants();
        return text;
      }
      case "datetime":
        return this.datetime(text);
      case "choice":
        if (!this.options.includes(text)) throw this.notAnOption(text);
        return text;
      case "link":
        if (!ID.test(text)) throw this.wants();
        return text;
      case "image":
      case "file":
        return this.filePath(text);
      case "repeat":
        return this.repeat(text);
    }
    return text;
  }

  /** The JSON value of a stored value. */
  wire(v: Stored): RecordValue {
    if (v === null) return null;
    if (this.type === "yes_no") return Number(v) !== 0;
    if (this.type === "money") return Number(v) / 10 ** this.scale;
    if (this.type === "tags") {
      try {
        return JSON.parse(v as string);
      } catch {
        return null; // another writer of the file put it there
      }
    }
    return typeof v === "bigint" ? Number(v) : v;
  }

  /** A filter value in its stored form. The limits of a write do not apply. */
  operand(s: string): Stored {
    const typed = ["number", "money", "duration", "date", "datetime", "yes_no"];
    if (!typed.includes(this.type)) return s;
    const { min: _min, max: _max, decimals: _decimals, ...rest } = this.spec;
    return new Field(this.name, rest).store(s);
  }

  private wants(): Error {
    const what: Record<string, string> = {
      number: "a number",
      money: "a number",
      date: "a date, such as 2026-12-20",
      datetime: "a date and time, such as 2026-12-20T13:05:00Z",
      duration: "a duration, such as 90, 45m, 1h30m, or 2d",
      link: "the id of a record",
      person: "the name of a person",
    };
    return new Error("must be " + (what[this.type] ?? "text"));
  }

  private notAnOption(s: string): Error {
    return new Error(
      `${JSON.stringify(s)} is not one of: ${this.options.join(", ")}`,
    );
  }

  private text(s: string): string | null {
    if (this.type !== "long_text") {
      s = s.trim();
      if (s.includes("\0")) throw new Error("must not hold a NUL character");
    }
    const limit = (this.spec.max as number) ??
      (this.type === "long_text" ? 100000 : 1000);
    if ([...s].length > limit) {
      throw new Error(`must be at most ${limit} characters`);
    }
    return s || null;
  }

  private number(s: string): number {
    const m = NUMBER.exec(s);
    const n = Number(s);
    if (!m || !Number.isFinite(n)) throw this.wants();
    const { min, max, decimals } = this.spec as Record<string, number>;
    if (min !== undefined && n < min) {
      throw new Error(`must be at least ${min}`);
    }
    if (max !== undefined && n > max) throw new Error(`must be at most ${max}`);
    const [mantissa, exp = "0"] = String(n).split("e");
    const places = (mantissa!.split(".")[1]?.length ?? 0) - Number(exp);
    if (decimals !== undefined && places > decimals) {
      throw new Error(`must have at most ${decimals} decimals`);
    }
    return n;
  }

  /** The amount in minor units. */
  private money(s: string): bigint {
    const m = NUMBER.exec(s);
    if (!m) throw this.wants();
    const [, sign, int, frac = "", exp = "0"] = m;
    const shift = this.scale + Number(exp) - frac.length;
    let n = BigInt(int + frac);
    if (shift >= 0) n *= 10n ** BigInt(shift);
    else {
      const unit = 10n ** BigInt(-shift);
      if (n % unit !== 0n) {
        throw new Error(
          `must have at most ${this.scale} decimals for ${this.spec.currency}`,
        );
      }
      n /= unit;
    }
    if (sign) n = -n;
    if (n > MAX_INT || n < -MAX_INT - 1n) throw new Error("is too large");
    return n;
  }

  /** Whole seconds. */
  private duration(s: string): bigint {
    let seconds: bigint;
    if (/^[+-]?\d+$/.test(s)) seconds = BigInt(s);
    else {
      const [, days = "0", rest = s] = /^(\d{1,9})d(.*)$/.exec(s) ?? [];
      const clock = rest || "0s";
      const part = /(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/g;
      const form = new RegExp(`^[+-]?(?:0|(?:${part.source})+)$`);
      if (!form.test(clock)) throw this.wants();
      let ns = 0;
      for (const [, n, unit] of clock.matchAll(part)) {
        ns += Number(n) * NANOS[unit!]!;
      }
      if ((clock.startsWith("-") && ns > 0) || ns % 1e9 !== 0) {
        throw this.wants();
      }
      seconds = BigInt(days) * 86400n + BigInt(ns / 1e9);
    }
    if (seconds < 0n || seconds > MAX_INT) throw this.wants();
    return seconds;
  }

  /** The UTC form with milliseconds. */
  private datetime(s: string): string {
    const m =
      /^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:[.,](\d+))?(?:Z|([+-])(\d\d):(\d\d))$/
        .exec(s);
    const t = m && day(m[1]!, m[2]!, m[3]!);
    if (!m || !t) throw this.wants();
    const [, , , , h, min, sec, frac = "", sign, oh = "0", om = "0"] = m;
    if (+h! > 23 || +min! > 59 || +sec! > 59 || +oh > 24 || +om > 59) {
      throw this.wants();
    }
    const offset = (sign === "-" ? -1 : 1) * (+oh * 60 + +om);
    t.setUTCHours(+h!, +min! - offset, +sec!, +frac.padEnd(3, "0").slice(0, 3));
    if (t.getUTCFullYear() < 0 || t.getUTCFullYear() > 9999) throw this.wants();
    return t.toISOString();
  }

  private tags(v: unknown): string | null {
    let tags: unknown[];
    if (typeof v === "string") tags = v.trim() ? v.split(",") : [];
    else if (Array.isArray(v)) tags = v;
    else throw new Error("must be a list of text");
    if (!tags.every((t) => typeof t === "string")) {
      throw new Error("must be a list of text");
    }
    if (tags.length > 50) throw new Error("must have at most 50 tags");
    const out: string[] = [];
    for (const raw of tags as string[]) {
      const tag = raw.trim();
      const runes = [...tag].length;
      if (runes === 0 || runes > 64) {
        throw new Error("each tag must be 1 to 64 characters");
      }
      if (out.includes(tag)) {
        throw new Error(`${JSON.stringify(tag)} is listed twice`);
      }
      if (this.options.length && !this.options.includes(tag)) {
        throw this.notAnOption(tag);
      }
      out.push(tag);
    }
    return out.length ? JSON.stringify(out) : null;
  }

  /** A path under files/ of the data folder. */
  private filePath(s: string): string {
    if (
      !s.startsWith("files/") || s.endsWith("/") || posix.normalize(s) !== s ||
      /[\\\0]/.test(s)
    ) {
      throw new Error(
        "must be a file path under files/, such as files/car-1.jpg",
      );
    }
    const name = s.slice(s.lastIndexOf("/") + 1);
    const ext = name.slice(name.lastIndexOf(".")).toLowerCase();
    if (this.type === "image" && !IMAGES.includes(ext)) {
      throw new Error("must be an image file: " + IMAGES.join(", "));
    }
    return s;
  }

  /** A subset of an RFC 5545 rule, with its keys in a fixed order. */
  private repeat(s: string): string {
    const parts: Record<string, string> = {};
    const count = (v: string) => /^\+?\d+$/.test(v) && +v >= 1 && +v <= 999;
    for (const part of s.split(";")) {
      const at = part.indexOf("=");
      const key = part.slice(0, at), val = part.slice(at + 1);
      if (at < 0 || Object.hasOwn(parts, key)) {
        throw new Error(
          `${
            JSON.stringify(s)
          } is not a repeat rule, such as FREQ=MONTHLY;INTERVAL=6`,
        );
      }
      let ok: boolean, out = val;
      switch (key) {
        case "FREQ":
          ok = ["DAILY", "WEEKLY", "MONTHLY", "YEARLY"].includes(val);
          break;
        case "INTERVAL":
        case "COUNT":
          ok = count(val);
          out = String(+val);
          break;
        case "UNTIL": {
          const m = /^(\d{4})(\d\d)(\d\d)$/.exec(val) ??
            /^(\d{4})-(\d\d)-(\d\d)$/.exec(val);
          ok = !!m && !!day(m[1]!, m[2]!, m[3]!);
          if (m) out = `${m[1]}${m[2]}${m[3]}`;
          break;
        }
        case "BYDAY":
          ok = val.split(",").every((d) => BY_DAY.test(d));
          break;
        case "BYMONTHDAY": {
          const days = val.split(",");
          ok = days.every((d) =>
            /^[+-]?\d+$/.test(d) && +d !== 0 && Math.abs(+d) <= 31
          );
          out = days.map(Number).join(",");
          break;
        }
        default:
          throw new Error(`a repeat rule does not take ${key}`);
      }
      if (!ok) throw new Error(`${key}=${val} is not valid`);
      parts[key] = out;
    }
    const { FREQ, BYDAY, BYMONTHDAY, COUNT, UNTIL } = parts;
    if (!FREQ) throw new Error("a repeat rule needs FREQ");
    if (COUNT && UNTIL) {
      throw new Error("a repeat rule takes COUNT or UNTIL, not both");
    }
    if (
      BYDAY?.split(",").some((d) => d.length > 2) && FREQ !== "MONTHLY" &&
      FREQ !== "YEARLY"
    ) {
      throw new Error("a numbered day needs FREQ=MONTHLY or FREQ=YEARLY");
    }
    if (BYMONTHDAY && FREQ === "WEEKLY") {
      throw new Error("BYMONTHDAY does not go with FREQ=WEEKLY");
    }
    if (parts.INTERVAL === "1") delete parts.INTERVAL;
    return ["FREQ", "INTERVAL", "BYDAY", "BYMONTHDAY", "COUNT", "UNTIL"]
      .filter((k) => Object.hasOwn(parts, k))
      .map((k) => `${k}=${parts[k]}`)
      .join(";");
  }
}

/** One record type of the applied description. */
class RecordType {
  readonly fields: Field[];
  constructor(readonly name: string, private readonly spec: Values) {
    this.fields = Object.entries(spec.fields as Record<string, Values>)
      .map(([n, f]) => new Field(n, f));
  }

  get table(): string {
    return quote(this.name);
  }

  get eachPerson(): boolean {
    return this.spec.scope === "each_person";
  }

  get sort(): string[] {
    return ((this.spec.sort as string) || "-created_at").split(",");
  }

  field(name: string): Field | undefined {
    return this.fields.find((f) => f.name === name);
  }

  /** A field that a query can name. No other name goes into SQL. */
  queryField(name: string): Field | undefined {
    if (name === "id") return new Field(name, { type: "text" });
    if (name === "created_at" || name === "updated_at") {
      return new Field(name, { type: "datetime" });
    }
    return this.field(name);
  }

  item(row: Row): RecordItem {
    const fields: Record<string, RecordValue> = {};
    for (const f of this.fields) fields[f.name] = f.wire(row[f.name]!);
    const title = fields[this.spec.title as string] ?? row.id;
    if (this.eachPerson) fields.owner = row.owner as string | null;
    return {
      id: row.id as string,
      type: this.name,
      revision: Number(row.revision),
      created_at: row.created_at as string,
      updated_at: row.updated_at as string,
      title: typeof title === "string" ? title : JSON.stringify(title),
      fields,
    };
  }

  /** The WHERE clause of the filters and the search text. */
  filter(where: RecordFilter[], search: string): [string, Stored[]] {
    const parts = ["1"], args: Stored[] = [];
    for (const { field, op, value } of where) {
      const bad = (message: string) =>
        new RecordsError("validation", `where: ${message}`, { param: "where" });
      const f = this.queryField(field);
      if (!f) throw bad(`${JSON.stringify(field)} is not a field`);
      const col = quote(f.name), tags = f.type === "tags";
      const text = f.type === "text" || f.type === "long_text";
      const s = Array.isArray(value) ? value.join("|") : String(value);
      if (op === "empty") {
        if (s !== "true" && s !== "false") {
          throw bad(`${field}: empty takes true or false`);
        }
        parts.push(`${col} IS ${s === "true" ? "" : "NOT "}NULL`);
      } else if (op === "has" && tags) {
        parts.push(`EXISTS (SELECT 1 FROM json_each(${col}) WHERE value=?)`);
        args.push(s);
      } else if (op === "contains" && text) {
        parts.push(`instr(trebi_fold(${col}),?)>0`);
        args.push(s.toLowerCase());
      } else if (tags || (op !== "in" && !Object.hasOwn(SQL_OPS, op))) {
        throw bad(`${field}: ${op} does not work on a ${f.type} field`);
      } else {
        const values = op === "in" ? s.split("|") : [s];
        try {
          args.push(...values.map((v) => f.operand(v)));
        } catch (e) {
          throw bad(`${field}: ${(e as Error).message}`);
        }
        parts.push(
          op === "in"
            ? `${col} IN (${values.map(() => "?").join(",")})`
            : `${col} ${SQL_OPS[op]} ?`,
        );
      }
    }
    if (search) {
      const any = ["0"];
      for (const f of this.fields) {
        if (f.type !== "text" && f.type !== "long_text") continue;
        any.push(`instr(trebi_fold(${quote(f.name)}),?)>0`);
        args.push(search.toLowerCase());
      }
      parts.push(`(${any.join(" OR ")})`);
    }
    return [parts.join(" AND "), args];
  }
}

type SortKey = { field: string; desc: boolean };

/** The clause of the rows after the values of a cursor. SQLite puts no value first in an ascending order. */
function seek(keys: SortKey[], values: Stored[]): [string, Stored[]] {
  const ors = ["0"], args: Stored[] = [];
  keys.forEach((k, i) => {
    if (k.desc && values[i] === null) return; // nothing comes after no value
    const ands = keys.slice(0, i).map((p) => `${quote(p.field)} IS ?`);
    args.push(...values.slice(0, i));
    const col = quote(k.field);
    if (values[i] === null) ands.push(`${col} IS NOT NULL`);
    else {
      ands.push(k.desc ? `(${col} < ? OR ${col} IS NULL)` : `${col} > ?`);
      args.push(values[i]!);
    }
    ors.push(`(${ands.join(" AND ")})`);
  });
  return [`(${ors.join(" OR ")})`, args];
}

export class Records {
  constructor(private readonly db: DatabaseSync) {
    db.function(
      "trebi_fold",
      { deterministic: true },
      (s) => typeof s === "string" ? s.toLowerCase() : "",
    );
  }

  list(type: string, query: RecordQuery = {}): RecordPage {
    return this.tx("BEGIN", type, (rt) => {
      const bad = (param: string, message: string) =>
        new RecordsError("validation", `${param}: ${message}`, { param });
      let [where, args] = rt.filter(query.where ?? [], query.q ?? "");
      const sort = query.sort?.length ? query.sort : rt.sort;
      if (query.sort && query.sort.length > 3) {
        throw bad("sort", "takes at most 3 keys");
      }
      let keys = sort.map((k) => ({
        field: k.replace(/^-/, ""),
        desc: k.startsWith("-"),
      }));
      const id = keys.findIndex((k) => k.field === "id");
      keys = id >= 0
        ? keys.slice(0, id + 1)
        : [...keys, { field: "id", desc: false }];
      const order = keys.map((k) => {
        if (!rt.queryField(k.field)) {
          throw bad("sort", `${JSON.stringify(k.field)} is not a field`);
        }
        return quote(k.field) + (k.desc ? " DESC" : "");
      });
      const limit = query.limit ?? 50;
      if (!Number.isInteger(limit) || limit < 1 || limit > 500) {
        throw bad("limit", "must be from 1 to 500");
      }
      const page: RecordPage = { items: [] };
      if (query.count) {
        page.total = Number(
          this.db.prepare(
            `SELECT COUNT(*) AS n FROM ${rt.table} WHERE ${where}`,
          ).get(...args)!.n,
        );
      }
      const hash = createHash("sha256")
        .update(
          JSON.stringify([rt.name, query.where ?? [], query.q ?? "", keys]),
        )
        .digest("hex").slice(0, 16);
      if (query.cursor) {
        const [after, more] = seek(keys, this.after(query.cursor, hash, keys));
        where += ` AND ${after}`;
        args = [...args, ...more];
      }
      const rows = this.rows(
        rt,
        `${where} ORDER BY ${order.join(", ")} LIMIT ?`,
        [...args, limit + 1],
      );
      if (rows.length > limit) {
        rows.length = limit;
        const values = keys.map(({ field }) => {
          const v = rows[limit - 1]![field]!;
          return typeof v === "bigint" ? Number(v) : v;
        });
        page.next_cursor = btoa(
          String.fromCharCode(
            ...new TextEncoder().encode(
              JSON.stringify({ h: hash, v: values }),
            ),
          ),
        );
      }
      page.items = rows.map((r) => rt.item(r));
      return page;
    });
  }

  get(type: string, id: string): RecordItem {
    return this.tx("BEGIN", type, (rt) => rt.item(this.one(rt, id)));
  }

  add(type: string, values: Values, opts: { id?: string } = {}): RecordItem {
    return this.tx("BEGIN IMMEDIATE", type, (rt) => {
      const [vals, faults] = this.values(rt, values, {});
      const main = this.people()?.[0];
      if (values.owner === undefined && main) vals.owner = main;
      for (const f of rt.fields) {
        if (values[f.name] === undefined && f.spec.default !== undefined) {
          vals[f.name] = f.store(f.spec.default);
        }
      }
      let id = opts.id;
      if (!id) id = this.newId();
      else if (!ID.test(id) || id === "aggregate" || id === "export") {
        faults.push({ field: "id", message: "is not a valid record id" });
      } else if (this.rows(rt, `"id"=?`, [id]).length) {
        throw new RecordsError("conflict", "a record with this id is there");
      }
      this.check(rt, vals, vals, faults);
      const now = new Date().toISOString();
      const row: Row = {
        id,
        revision: 1n,
        created_at: now,
        updated_at: now,
        ...vals,
      };
      const cols = Object.keys(row);
      this.db.prepare(
        `INSERT INTO ${rt.table} (${cols.map(quote).join(", ")}) VALUES (${
          cols.map(() => "?").join(",")
        })`,
      ).run(...Object.values(row));
      return rt.item(this.one(rt, id));
    });
  }

  change(
    type: string,
    id: string,
    values: Values,
    opts: { ifRevision?: number } = {},
  ): RecordItem {
    return this.tx("BEGIN IMMEDIATE", type, (rt) => {
      const old = this.one(rt, id);
      const revision = Number(old.revision);
      if (opts.ifRevision !== undefined && opts.ifRevision !== revision) {
        throw new RecordsError(
          "conflict",
          "the record changed since it was read",
          { revision },
        );
      }
      const [vals, faults] = this.values(rt, values, old);
      this.check(rt, vals, { ...old, ...vals }, faults);
      const sets = [
        `"revision"="revision"+1`,
        `"updated_at"=?`,
        ...Object.keys(vals).map((n) => `${quote(n)}=?`),
      ];
      this.db.prepare(
        `UPDATE ${rt.table} SET ${sets.join(", ")} WHERE "id"=?`,
      ).run(new Date().toISOString(), ...Object.values(vals), id);
      return rt.item(this.one(rt, id));
    });
  }

  /** Deletes a record, and clears the links with on_remove clear. */
  remove(type: string, id: string): { id: string; removed: true } {
    return this.tx("BEGIN IMMEDIATE", type, (rt, types) => {
      this.one(rt, id);
      const clears: string[] = [];
      for (const other of types) {
        for (const f of other.fields) {
          if (f.type !== "link" || f.spec.to !== rt.name) continue;
          const col = quote(f.name);
          if (f.spec.on_remove === "clear") {
            // SET NULL of the table keeps the revision, so this clears the link itself.
            clears.push(
              `UPDATE ${other.table} SET ${col}=NULL, revision=revision+1, updated_at=? WHERE ${col}=?`,
            );
            continue;
          }
          const count = Number(
            this.db.prepare(
              `SELECT COUNT(*) AS n FROM ${other.table} WHERE ${col}=?`,
            ).get(id)!.n,
          );
          if (count) {
            throw new RecordsError(
              "in_use",
              `${count} records of ${other.name} use this record in ${f.name}`,
              { type: other.name, field: f.name, count },
            );
          }
        }
      }
      for (const sql of clears) {
        this.db.prepare(sql).run(new Date().toISOString(), id);
      }
      this.db.prepare(`DELETE FROM ${rt.table} WHERE "id"=?`).run(id);
      return { id, removed: true as const };
    });
  }

  close(): void {
    this.db.close();
  }

  /** Runs fn in one transaction, with the types that the file has now. */
  private tx<T>(
    begin: string,
    type: string,
    fn: (rt: RecordType, types: RecordType[]) => T,
  ): T {
    this.db.exec(begin);
    try {
      const types = this.types();
      const rt = types.find((t) => t.name === type);
      if (!rt) throw new RecordsError("not_found", "no such record type");
      const out = fn(rt, types);
      this.db.exec("COMMIT");
      return out;
    } catch (error) {
      // SQLite can end the transaction itself.
      if (this.db.isTransaction) this.db.exec("ROLLBACK");
      throw error;
    }
  }

  private types(): RecordType[] {
    const made = this.db.prepare(
      "SELECT 1 FROM sqlite_master WHERE type='table' AND name='_trebi_schema'",
    ).get();
    const row = made &&
      this.db.prepare("SELECT spec_json FROM _trebi_schema WHERE id=1").get();
    if (!row) return [];
    return Object.entries(
      JSON.parse(row.spec_json as string) as Record<string, Values>,
    ).map(([name, spec]) => new RecordType(name, spec));
  }

  /** The main admin, then each person, as Trebi wrote them. Undefined with no list. */
  private people(): string[] | undefined {
    const made = this.db.prepare(
      "SELECT 1 FROM sqlite_master WHERE type='table' AND name='_trebi_people'",
    ).get();
    const row = made &&
      this.db.prepare("SELECT names FROM _trebi_people WHERE id=1").get();
    return row ? JSON.parse(row.names as string) : undefined;
  }

  /** The name of a person in its own case, or undefined. With no list, each name. */
  private person(name: string): string | undefined {
    const people = this.people();
    if (!people) return name;
    const lower = name.toLowerCase();
    return people.slice(1).find((p) => p.toLowerCase() === lower);
  }

  private rows(rt: RecordType, tail: string, args: Stored[]): Row[] {
    const cols = [
      "id",
      "revision",
      "created_at",
      "updated_at",
      ...rt.fields.map((f) => f.name),
      ...(rt.eachPerson ? ["owner"] : []),
    ];
    const query = this.db.prepare(
      `SELECT ${cols.map(quote).join(", ")} FROM ${rt.table} WHERE ${tail}`,
    );
    query.setReadBigInts(true);
    return query.all(...args) as Row[];
  }

  private one(rt: RecordType, id: string): Row {
    const [row] = this.rows(rt, `"id"=?`, [id]);
    if (!row) throw new RecordsError("not_found", "no such record");
    return row;
  }

  /** Checks the given values. It gives the value to store of each one that passes. */
  private values(rt: RecordType, values: Values, old: Row): [Row, Fault[]] {
    const vals: Row = {}, faults: Fault[] = [];
    for (const name of Object.keys(values).sort()) {
      if (values[name] === undefined) continue;
      const field = `fields.${name}`;
      if (name === "owner") { // no field can have this name
        const text = typeof values[name] === "string" ? values[name].trim() : "";
        const person = text && this.person(text);
        if (person) vals[name] = person;
        else {
          faults.push({
            field,
            message: "must be the name of a person of this workspace",
          });
        }
        continue;
      }
      const f = rt.field(name);
      if (!f) {
        faults.push({ field, message: `is not a field of ${rt.name}` });
        continue;
      }
      try {
        let value = f.store(values[name]);
        if (f.type === "person" && value !== null && value !== old[name]) {
          const person = this.person(value as string);
          if (!person) {
            throw new Error(`${value} is not a person of this workspace`);
          }
          value = person;
        }
        vals[name] = value;
      } catch (e) {
        faults.push({ field, message: (e as Error).message });
      }
    }
    return [vals, faults];
  }

  /** Refuses faults, a required field with no value, and a link to no record. */
  private check(rt: RecordType, written: Row, after: Row, faults: Fault[]) {
    for (const f of rt.fields) {
      const field = `fields.${f.name}`;
      if (faults.some((e) => e.field === field)) continue;
      if (f.required && (after[f.name] ?? null) === null) {
        faults.push({ field, message: "is required" });
      }
      const id = written[f.name];
      if (f.type !== "link" || typeof id !== "string") continue;
      const found = this.db.prepare(
        `SELECT 1 FROM ${quote(f.spec.to as string)} WHERE "id"=?`,
      ).get(id);
      if (!found) faults.push({ field, message: `no record has the id ${id}` });
    }
    if (faults.length) {
      throw new RecordsError(
        "invalid",
        faults.map((e) => `${e.field}: ${e.message}`).join("; "),
        { fields: faults },
      );
    }
  }

  private after(cursor: string, hash: string, keys: SortKey[]): Stored[] {
    try {
      const bytes = Uint8Array.from(atob(cursor), (c) => c.charCodeAt(0));
      const { h, v } = JSON.parse(new TextDecoder().decode(bytes));
      if (h === hash && v.length === keys.length) return v;
    } catch {
      // Not a cursor: the same answer as a cursor of another query.
    }
    throw new RecordsError(
      "validation",
      "cursor: is not a cursor of this query",
      {
        param: "cursor",
      },
    );
  }

  /** "rec_" and a lowercase ULID. */
  private newId(): string {
    const digits = "0123456789abcdefghjkmnpqrstvwxyz";
    let time = "";
    for (let n = Date.now(), i = 0; i < 10; i++, n = Math.floor(n / 32)) {
      time = digits[n % 32] + time;
    }
    const random = [...crypto.getRandomValues(new Uint8Array(16))];
    return "rec_" + time + random.map((b) => digits[b % 32]).join("");
  }
}
