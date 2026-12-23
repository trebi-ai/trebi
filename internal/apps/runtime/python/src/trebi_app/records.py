"""The records of the app, in the file that Trebi makes.

The value rules are the rules of Trebi. This module never makes or changes a table.
"""

import base64
import hashlib
import json
import math
import os
import posixpath
import re
import secrets
import sqlite3
import threading
import time
from collections.abc import Generator, Mapping, Sequence
from contextlib import contextmanager
from datetime import UTC, date, datetime, timedelta, timezone
from decimal import Decimal
from fractions import Fraction
from pathlib import Path
from typing import Any

from trebi_app.database import Database

# The decimals of each currency that does not have 2.
SCALES = {
    0: (
        "ADP AFN ALL AMD BIF BYR CLP COP DJF ESP GNF GYD IDR IQD IRR ISK ITL JPY KMF KPW KRW "
        "LAK LBP LUF MGA MGF MMK MNT MRO MUR PKR PYG RSD RWF SLL SOS STD SYP TMM TRL TZS UGX "
        "UYI UZS VND VUV XAF XOF XPF YER ZMK ZWD"
    ),
    3: "BHD JOD KWD LYD OMR TND",
    4: "CLF",
}
ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")
NUMBER = re.compile(r"-?[0-9]{1,30}(\.[0-9]{1,30})?([eE][+-]?[0-9]{1,2})?")
BY_DAY = re.compile(r"([+-]?[1-9][0-9]?)?(MO|TU|WE|TH|FR|SA|SU)")
DATE = re.compile(r"([0-9]{4})-([0-9]{2})-([0-9]{2})")
DATETIME = re.compile(
    r"([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:[.,]([0-9]+))?"
    r"(?:Z|([+-])([0-9]{2}):([0-9]{2}))"
)
CLOCK = re.compile(r"([0-9]+(?:\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h)")
NANOS = {"ns": 1, "us": 10**3, "µs": 10**3, "μs": 10**3, "ms": 10**6}
NANOS |= {"s": 10**9, "m": 60 * 10**9, "h": 3600 * 10**9}
IMAGES = [".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".avif"]
MAX_INT = 2**63 - 1
SQL_OPS = {"eq": "=", "ne": "IS NOT", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}
WANTS = {
    "number": "a number",
    "money": "a number",
    "date": "a date, such as 2026-12-20",
    "datetime": "a date and time, such as 2026-12-20T13:05:00Z",
    "duration": "a duration, such as 90, 45m, 1h30m, or 2d",
    "link": "the id of a record",
    "person": "the name of a person",
}

Stored = str | float | int | None
Row = dict[str, Any]


class RecordsError(Exception):
    """A fault with a code of the records API."""

    def __init__(self, code: str, message: str, details: dict[str, Any] | None = None) -> None:
        super().__init__(message)
        self.code = code
        self.details = details or {}


def quote(name: str) -> str:
    return '"' + name.replace('"', '""') + '"'


def dumps(value: object) -> str:
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"))


def now() -> str:
    return datetime.now(UTC).isoformat(timespec="milliseconds").replace("+00:00", "Z")


class Field:
    """One field of the applied description."""

    def __init__(self, name: str, spec: Mapping[str, Any]) -> None:
        self.name = name
        self.spec = spec
        self.type: str = spec["type"]

    def store(self, value: object) -> Stored:
        """The value to store, or None for no value. A ValueError says why the field refuses."""
        if value is None:
            return None
        if self.type == "yes_no":
            return self._yes_no(value)
        if self.type == "tags":
            return self._tags(value)
        numeric = self.type in ("number", "money", "duration")
        if numeric and isinstance(value, int | float) and not isinstance(value, bool):
            value = repr(value)
        if not isinstance(value, str):
            raise self._wants()
        checks = {
            "text": self._text,
            "long_text": self._text,
            "person": self._text,
            "number": self._number,
            "money": self._money,
            "duration": self._duration,
            "date": self._date,
            "datetime": self._datetime,
            "choice": self._choice,
            "link": self._link,
            "image": self._file_path,
            "file": self._file_path,
            "repeat": self._repeat,
        }
        return checks[self.type](value)

    def wire(self, value: Stored) -> Any:  # noqa: ANN401
        """The JSON value of a stored value."""
        if value is None:
            return None
        if self.type == "yes_no":
            return value != 0
        if self.type == "tags":
            try:
                return json.loads(str(value))
            except ValueError:
                return None  # another writer of the file put it there
        if self.type == "money" and isinstance(value, int | float):
            value = value / 10 ** self._scale()
        if isinstance(value, float) and value.is_integer():
            return int(value)
        return value

    def operand(self, text: str) -> Stored:
        """A filter value in its stored form. The limits of a write do not apply."""
        if self.type not in ("number", "money", "duration", "date", "datetime", "yes_no"):
            return text
        limits = ("min", "max", "decimals")
        spec = {k: v for k, v in self.spec.items() if k not in limits}
        return Field(self.name, spec).store(text)

    def _wants(self) -> ValueError:
        return ValueError("must be " + WANTS.get(self.type, "text"))

    def _not_an_option(self, text: str) -> ValueError:
        return ValueError(f"{dumps(text)} is not one of: {', '.join(self.spec['options'])}")

    def _scale(self) -> int:
        code = self.spec["currency"]
        return next((n for n, codes in SCALES.items() if code in codes.split()), 2)

    def _yes_no(self, value: object) -> int:
        # 1 == True, so the check is by identity and by text.
        if value is True or (isinstance(value, str) and value in ("yes", "true", "1")):
            return 1
        if value is False or (isinstance(value, str) and value in ("no", "false", "0")):
            return 0
        raise ValueError("must be yes or no")

    def _text(self, text: str) -> str | None:
        if self.type != "long_text":
            text = text.strip()
            if "\0" in text:
                raise ValueError("must not hold a NUL character")
        limit = int(self.spec.get("max") or (100000 if self.type == "long_text" else 1000))
        if len(text) > limit:
            raise ValueError(f"must be at most {limit} characters")
        return text or None

    def _number(self, text: str) -> float:
        if not NUMBER.fullmatch(text) or not math.isfinite(float(text)):
            raise self._wants()
        n = float(text)
        low, high, decimals = (self.spec.get(k) for k in ("min", "max", "decimals"))
        if low is not None and n < low:
            raise ValueError(f"must be at least {low}")
        if high is not None and n > high:
            raise ValueError(f"must be at most {high}")
        places = format(Decimal(repr(n)), "f").partition(".")[2].rstrip("0")
        if decimals is not None and len(places) > decimals:
            raise ValueError(f"must have at most {decimals} decimals")
        return n

    def _money(self, text: str) -> int:
        """The amount in minor units."""
        if not NUMBER.fullmatch(text):
            raise self._wants()
        scale = self._scale()
        amount = Fraction(text) * 10**scale
        if amount.denominator != 1:
            raise ValueError(f"must have at most {scale} decimals for {self.spec['currency']}")
        if not -MAX_INT - 1 <= amount.numerator <= MAX_INT:
            raise ValueError("is too large")
        return amount.numerator

    def _duration(self, text: str) -> int:
        """Whole seconds."""
        if re.fullmatch(r"[+-]?[0-9]+", text):
            seconds = int(text)
        else:
            days, clock = 0, text
            if m := re.fullmatch(r"([0-9]{1,9})d(.*)", text):
                days, clock = int(m[1]), m[2] or "0s"
            if not re.fullmatch(rf"[+-]?(?:0|(?:{CLOCK.pattern})+)", clock):
                raise self._wants()
            ns = sum(Fraction(n) * NANOS[unit] for n, unit in CLOCK.findall(clock))
            if (clock.startswith("-") and ns > 0) or ns % 10**9:
                raise self._wants()
            seconds = days * 86400 + int(ns // 10**9)
        if not 0 <= seconds <= MAX_INT:
            raise self._wants()
        return seconds

    def _date(self, text: str) -> str:
        m = DATE.fullmatch(text)
        if not m:
            raise self._wants()
        try:
            date(int(m[1]), int(m[2]), int(m[3]))
        except ValueError:
            raise self._wants() from None
        return text

    def _datetime(self, text: str) -> str:
        """The UTC form with milliseconds."""
        m = DATETIME.fullmatch(text)
        if not m:
            raise self._wants()
        year, month, day, hour, minute, second = (int(m[i]) for i in range(1, 7))
        milli = int((m[7] or "").ljust(3, "0")[:3])
        offset = timedelta(hours=int(m[9] or 0), minutes=int(m[10] or 0))
        try:
            zone = timezone(-offset if m[8] == "-" else offset)
            t = datetime(year, month, day, hour, minute, second, milli * 1000, zone)
            utc = t.astimezone(UTC)
        except (ValueError, OverflowError):
            raise self._wants() from None
        return utc.isoformat(timespec="milliseconds").replace("+00:00", "Z")

    def _choice(self, text: str) -> str:
        if text not in self.spec["options"]:
            raise self._not_an_option(text)
        return text

    def _link(self, text: str) -> str:
        if not ID.fullmatch(text):
            raise self._wants()
        return text

    def _tags(self, value: object) -> str | None:
        if isinstance(value, str):
            value = value.split(",") if value.strip() else []
        if not isinstance(value, list | tuple) or not all(isinstance(t, str) for t in value):
            raise ValueError("must be a list of text")
        if len(value) > 50:
            raise ValueError("must have at most 50 tags")
        options = self.spec.get("options")
        out: list[str] = []
        for raw in value:
            tag = raw.strip()
            if not 1 <= len(tag) <= 64:
                raise ValueError("each tag must be 1 to 64 characters")
            if tag in out:
                raise ValueError(f"{dumps(tag)} is listed twice")
            if options and tag not in options:
                raise self._not_an_option(tag)
            out.append(tag)
        return dumps(out) if out else None

    def _file_path(self, text: str) -> str:
        """A path under files/ of the data folder."""
        clean = posixpath.normpath(text) == text
        if not text.startswith("files/") or not clean or "\\" in text or "\0" in text:
            raise ValueError("must be a file path under files/, such as files/car-1.jpg")
        name = text.rpartition("/")[2]
        if self.type == "image" and name[name.rfind(".") :].lower() not in IMAGES:
            raise ValueError("must be an image file: " + ", ".join(IMAGES))
        return text

    def _repeat(self, text: str) -> str:
        """A subset of an RFC 5545 rule, with its keys in a fixed order."""
        parts: dict[str, str] = {}
        for part in text.split(";"):
            key, found, val = part.partition("=")
            if not found or key in parts:
                raise ValueError(
                    f"{dumps(text)} is not a repeat rule, such as FREQ=MONTHLY;INTERVAL=6"
                )
            parts[key] = self._repeat_part(key, val)
        freq = parts.get("FREQ")
        if not freq:
            raise ValueError("a repeat rule needs FREQ")
        if "COUNT" in parts and "UNTIL" in parts:
            raise ValueError("a repeat rule takes COUNT or UNTIL, not both")
        numbered = any(len(d) > 2 for d in parts.get("BYDAY", "").split(","))
        if numbered and freq not in ("MONTHLY", "YEARLY"):
            raise ValueError("a numbered day needs FREQ=MONTHLY or FREQ=YEARLY")
        if "BYMONTHDAY" in parts and freq == "WEEKLY":
            raise ValueError("BYMONTHDAY does not go with FREQ=WEEKLY")
        if parts.get("INTERVAL") == "1":
            del parts["INTERVAL"]
        order = ("FREQ", "INTERVAL", "BYDAY", "BYMONTHDAY", "COUNT", "UNTIL")
        return ";".join(f"{k}={parts[k]}" for k in order if k in parts)

    def _repeat_part(self, key: str, val: str) -> str:
        bad = ValueError(f"{key}={val} is not valid")
        if key == "FREQ":
            if val not in ("DAILY", "WEEKLY", "MONTHLY", "YEARLY"):
                raise bad
        elif key in ("INTERVAL", "COUNT"):
            if not re.fullmatch(r"\+?[0-9]+", val) or not 1 <= int(val) <= 999:
                raise bad
            return str(int(val))
        elif key == "UNTIL":
            m = re.fullmatch(r"([0-9]{4})([0-9]{2})([0-9]{2})", val) or DATE.fullmatch(val)
            if not m:
                raise bad
            try:
                date(int(m[1]), int(m[2]), int(m[3]))
            except ValueError:
                raise bad from None
            return m[1] + m[2] + m[3]
        elif key == "BYDAY":
            if not all(BY_DAY.fullmatch(d) for d in val.split(",")):
                raise bad
        elif key == "BYMONTHDAY":
            days = val.split(",")
            if not all(re.fullmatch(r"[+-]?[0-9]+", d) and 1 <= abs(int(d)) <= 31 for d in days):
                raise bad
            return ",".join(str(int(d)) for d in days)
        else:
            raise ValueError(f"a repeat rule does not take {key}")
        return val


class RecordType:
    """One record type of the applied description."""

    def __init__(self, name: str, spec: Mapping[str, Any]) -> None:
        self.name = name
        self.table = quote(name)
        self.each_person = spec.get("scope") == "each_person"
        self.title: str = spec.get("title", "")
        self.sort: list[str] = str(spec.get("sort") or "-created_at").split(",")
        self.fields = {n: Field(n, f) for n, f in spec["fields"].items()}

    def query_field(self, name: str) -> Field | None:
        """A field that a query can name. No other name goes into SQL."""
        if name == "id":
            return Field(name, {"type": "text"})
        if name in ("created_at", "updated_at"):
            return Field(name, {"type": "datetime"})
        return self.fields.get(name)

    def item(self, row: Row) -> dict[str, Any]:
        fields = {n: f.wire(row[n]) for n, f in self.fields.items()}
        title = fields.get(self.title)
        if title is None:
            title = row["id"]
        if self.each_person:
            fields["owner"] = row["owner"]
        keys = ("id", "revision", "created_at", "updated_at")
        return {
            **{k: row[k] for k in keys},
            "type": self.name,
            "title": title if isinstance(title, str) else dumps(title),
            "fields": fields,
        }

    def filter(self, where: Sequence[Mapping[str, Any]], search: str) -> tuple[str, list[Stored]]:
        """The WHERE clause of the filters and the search text."""
        parts, args = ["1"], []
        for cond in where:
            try:
                part, more = self._condition(cond["field"], cond["op"], cond["value"])
            except ValueError as e:
                raise RecordsError("validation", f"where: {e}", {"param": "where"}) from None
            parts.append(part)
            args += more
        if search:
            found = ["0"]
            for f in self.fields.values():
                if f.type in ("text", "long_text"):
                    found.append(f"instr(trebi_fold({quote(f.name)}),?)>0")
                    args.append(search.lower())
            parts.append(f"({' OR '.join(found)})")
        return " AND ".join(parts), args

    def _condition(self, name: str, op: str, value: object) -> tuple[str, list[Stored]]:
        f = self.query_field(name)
        if not f:
            raise ValueError(f"{dumps(name)} is not a field")
        col, tags = quote(f.name), f.type == "tags"
        if isinstance(value, list | tuple):
            text = "|".join(value)
        elif isinstance(value, bool):
            text = "true" if value else "false"
        else:
            text = str(value)
        if op == "empty":
            if text not in ("true", "false"):
                raise ValueError(f"{name}: empty takes true or false")
            return f"{col} IS {'' if text == 'true' else 'NOT '}NULL", []
        if op == "has" and tags:
            return f"EXISTS (SELECT 1 FROM json_each({col}) WHERE value=?)", [text]
        if op == "contains" and f.type in ("text", "long_text"):
            return f"instr(trebi_fold({col}),?)>0", [text.lower()]
        if tags or (op != "in" and op not in SQL_OPS):
            raise ValueError(f"{name}: {op} does not work on a {f.type} field")
        values = text.split("|") if op == "in" else [text]
        try:
            args = [f.operand(v) for v in values]
        except ValueError as e:
            raise ValueError(f"{name}: {e}") from None
        if op == "in":
            return f"{col} IN ({','.join('?' * len(args))})", args
        return f"{col} {SQL_OPS[op]} ?", args


class Cursor:
    """The place after the last row of a page, for one query."""

    def __init__(self, keys: Sequence[tuple[str, bool]], query: object) -> None:
        self.keys = keys
        self.hash = hashlib.sha256(dumps([query, keys]).encode()).hexdigest()[:16]

    def write(self, row: Row) -> str:
        raw = dumps({"h": self.hash, "v": [row[k] for k, _ in self.keys]})
        return base64.b64encode(raw.encode()).decode()

    def seek(self, text: str) -> tuple[str, list[Stored]]:
        """The clause of the rows after text. SQLite puts no value first in an ascending order."""
        try:
            data = json.loads(base64.b64decode(text, validate=True))
            values = data["v"] if data["h"] == self.hash else []
        except (ValueError, KeyError, TypeError):
            values = []
        if len(values) != len(self.keys):
            message = "cursor: is not a cursor of this query"
            raise RecordsError("validation", message, {"param": "cursor"})
        ors, args = ["0"], []
        for i, (name, desc) in enumerate(self.keys):
            if desc and values[i] is None:
                continue  # nothing comes after no value
            ands = [f"{quote(prev)} IS ?" for prev, _ in self.keys[:i]]
            args += values[:i]
            col = quote(name)
            if values[i] is None:
                ands.append(f"{col} IS NOT NULL")
            else:
                ands.append(f"({col} < ? OR {col} IS NULL)" if desc else f"{col} > ?")
                args.append(values[i])
            ors.append(f"({' AND '.join(ands)})")
        return f"({' OR '.join(ors)})", args


class Records:
    """The records of one database. Threads can share it."""

    def __init__(self, conn: sqlite3.Connection) -> None:
        conn.isolation_level = None  # this class begins each transaction
        conn.create_function(
            "trebi_fold",
            1,
            lambda s: s.lower() if isinstance(s, str) else "",
            deterministic=True,
        )
        self.conn = conn
        self.lock = threading.Lock()

    def list(self, type_: str, query: Mapping[str, Any] | None = None) -> dict[str, Any]:
        """One page. The keys of query: where, q, sort, limit, cursor, count."""
        query = query or {}
        conds, search = query.get("where") or [], query.get("q") or ""
        with self._tx("BEGIN", type_) as (rt, _):
            where, args = rt.filter(conds, search)
            sort = query.get("sort") or rt.sort
            if query.get("sort") and len(sort) > 3:
                raise RecordsError("validation", "sort: takes at most 3 keys", {"param": "sort"})
            keys = [(k.removeprefix("-"), k.startswith("-")) for k in sort]
            names = [k for k, _ in keys]
            keys = keys[: names.index("id") + 1] if "id" in names else [*keys, ("id", False)]
            for name, _ in keys:
                if not rt.query_field(name):
                    message = f"sort: {dumps(name)} is not a field"
                    raise RecordsError("validation", message, {"param": "sort"})
            limit = query.get("limit", 50)
            if not isinstance(limit, int) or not 1 <= limit <= 500:
                message = "limit: must be from 1 to 500"
                raise RecordsError("validation", message, {"param": "limit"})
            page: dict[str, Any] = {"items": []}
            if query.get("count"):
                count = f"SELECT COUNT(*) FROM {rt.table} WHERE {where}"
                page["total"] = self.conn.execute(count, args).fetchone()[0]
            cursor = Cursor(keys, [rt.name, conds, search])
            if query.get("cursor"):
                after, more = cursor.seek(query["cursor"])
                where, args = f"{where} AND {after}", args + more
            order = ", ".join(quote(k) + (" DESC" if desc else "") for k, desc in keys)
            tail = f"{where} ORDER BY {order} LIMIT ?"
            rows = self._rows(rt, tail, [*args, limit + 1])
            if len(rows) > limit:
                rows = rows[:limit]
                page["next_cursor"] = cursor.write(rows[-1])
            page["items"] = [rt.item(r) for r in rows]
            return page

    def get(self, type_: str, id: str) -> dict[str, Any]:
        with self._tx("BEGIN", type_) as (rt, _):
            return rt.item(self._one(rt, id))

    def add(
        self, type_: str, values: Mapping[str, object], *, id: str | None = None
    ) -> dict[str, Any]:
        with self._tx("BEGIN IMMEDIATE", type_) as (rt, _):
            vals, faults = self._values(rt, values, {})
            if "owner" not in values and (main := (self._people() or [""])[0]):
                vals["owner"] = main
            for name, f in rt.fields.items():
                if name not in values and "default" in f.spec:
                    vals[name] = f.store(f.spec["default"])
            if not id:
                id = self._new_id()
            elif not ID.fullmatch(id) or id in ("aggregate", "export"):
                faults.append({"field": "id", "message": "is not a valid record id"})
            elif self._rows(rt, '"id"=?', [id]):
                raise RecordsError("conflict", "a record with this id is there")
            self._check(rt, vals, vals, faults)
            stamp = now()
            row = {"id": id, "revision": 1, "created_at": stamp, "updated_at": stamp, **vals}
            cols = ", ".join(map(quote, row))
            marks = ",".join("?" * len(row))
            self.conn.execute(
                f"INSERT INTO {rt.table} ({cols}) VALUES ({marks})", list(row.values())
            )
            return rt.item(self._one(rt, id))

    def change(
        self,
        type_: str,
        id: str,
        values: Mapping[str, object],
        *,
        if_revision: int | None = None,
    ) -> dict[str, Any]:
        """Merge values into a record. None clears a field."""
        with self._tx("BEGIN IMMEDIATE", type_) as (rt, _):
            old = self._one(rt, id)
            if if_revision is not None and if_revision != old["revision"]:
                message = "the record changed since it was read"
                raise RecordsError("conflict", message, {"revision": old["revision"]})
            vals, faults = self._values(rt, values, old)
            self._check(rt, vals, {**old, **vals}, faults)
            sets = ['"revision"="revision"+1', '"updated_at"=?']
            sets += [f"{quote(n)}=?" for n in vals]
            self.conn.execute(
                f'UPDATE {rt.table} SET {", ".join(sets)} WHERE "id"=?',
                [now(), *vals.values(), id],
            )
            return rt.item(self._one(rt, id))

    def remove(self, type_: str, id: str) -> dict[str, Any]:
        """Delete a record, and clear the links with on_remove clear."""
        with self._tx("BEGIN IMMEDIATE", type_) as (rt, types):
            self._one(rt, id)
            clears: list[str] = []
            for other in types.values():
                for f in other.fields.values():
                    if f.type != "link" or f.spec["to"] != rt.name:
                        continue
                    col = quote(f.name)
                    if f.spec.get("on_remove") == "clear":
                        # SET NULL of the table keeps the revision, so this clears the link itself.
                        clears.append(
                            f"UPDATE {other.table} SET {col}=NULL, revision=revision+1,"
                            f" updated_at=? WHERE {col}=?"
                        )
                        continue
                    sql = f"SELECT COUNT(*) FROM {other.table} WHERE {col}=?"
                    if count := self.conn.execute(sql, [id]).fetchone()[0]:
                        raise RecordsError(
                            "in_use",
                            f"{count} records of {other.name} use this record in {f.name}",
                            {"type": other.name, "field": f.name, "count": count},
                        )
            for sql in clears:
                self.conn.execute(sql, [now(), id])
            self.conn.execute(f'DELETE FROM {rt.table} WHERE "id"=?', [id])
            return {"id": id, "removed": True}

    def close(self) -> None:
        self.conn.close()

    @contextmanager
    def _tx(self, begin: str, type_: str) -> Generator[tuple[RecordType, dict[str, RecordType]]]:
        """One transaction, with the types that the file has now."""
        with self.lock:
            self.conn.execute(begin)
            try:
                types = self._types()
                if type_ not in types:
                    raise RecordsError("not_found", "no such record type")
                yield types[type_], types
                self.conn.execute("COMMIT")
            finally:
                if self.conn.in_transaction:
                    self.conn.execute("ROLLBACK")

    def _types(self) -> dict[str, RecordType]:
        made = self.conn.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name='_trebi_schema'"
        ).fetchone()
        if not made:
            return {}
        row = self.conn.execute("SELECT spec_json FROM _trebi_schema WHERE id=1").fetchone()
        if not row:
            return {}
        return {name: RecordType(name, spec) for name, spec in json.loads(row[0]).items()}

    def _people(self) -> Sequence[str] | None:
        """The main admin, then each person, as Trebi wrote them. None with no list."""
        made = self.conn.execute(
            "SELECT 1 FROM sqlite_master WHERE type='table' AND name='_trebi_people'"
        ).fetchone()
        if not made:
            return None
        row = self.conn.execute("SELECT names FROM _trebi_people WHERE id=1").fetchone()
        return json.loads(row[0]) if row else None

    def _person(self, name: str) -> str | None:
        """The name of a person in its own case, or None. With no list, each name."""
        people = self._people()
        if people is None:
            return name
        return next((p for p in people[1:] if p.casefold() == name.casefold()), None)

    def _rows(self, rt: RecordType, tail: str, args: Sequence[Stored]) -> Sequence[Row]:
        names = ["id", "revision", "created_at", "updated_at", *rt.fields]
        if rt.each_person:
            names.append("owner")
        sql = f"SELECT {', '.join(map(quote, names))} FROM {rt.table} WHERE {tail}"
        return [dict(zip(names, row, strict=True)) for row in self.conn.execute(sql, args)]

    def _one(self, rt: RecordType, id: str) -> Row:
        rows = self._rows(rt, '"id"=?', [id])
        if not rows:
            raise RecordsError("not_found", "no such record")
        return rows[0]

    def _values(
        self, rt: RecordType, values: Mapping[str, object], old: Row
    ) -> tuple[Row, Any]:
        """Check the given values. Give the value to store of each one that passes."""
        vals: Row = {}
        faults: Any = []
        for name in sorted(values):
            field = f"fields.{name}"
            if name == "owner":  # no field can have this name
                text = values[name].strip() if isinstance(values[name], str) else ""
                if person := text and self._person(text):
                    vals[name] = person
                else:
                    message = "must be the name of a person of this workspace"
                    faults.append({"field": field, "message": message})
                continue
            if name not in rt.fields:
                faults.append({"field": field, "message": f"is not a field of {rt.name}"})
                continue
            try:
                value = rt.fields[name].store(values[name])
                if rt.fields[name].type == "person" and value and value != old.get(name):
                    person = self._person(str(value))
                    if not person:
                        raise ValueError(f"{value} is not a person of this workspace")
                    value = person
                vals[name] = value
            except ValueError as e:
                faults.append({"field": field, "message": str(e)})
        return vals, faults

    def _check(self, rt: RecordType, written: Row, after: Row, faults: Any) -> None:  # noqa: ANN401
        """Refuse faults, a required field with no value, and a link to no record."""
        bad = {e["field"] for e in faults}
        for name, f in rt.fields.items():
            field = f"fields.{name}"
            if field in bad:
                continue
            if f.spec.get("required") and after.get(name) is None:
                faults.append({"field": field, "message": "is required"})
            target = written.get(name)
            if f.type != "link" or target is None:
                continue
            sql = f'SELECT 1 FROM {quote(f.spec["to"])} WHERE "id"=?'
            if not self.conn.execute(sql, [target]).fetchone():
                faults.append({"field": field, "message": f"no record has the id {target}"})
        if faults:
            message = "; ".join(f"{e['field']}: {e['message']}" for e in faults)
            raise RecordsError("invalid", message, {"fields": faults})

    def _new_id(self) -> str:
        """Give "rec_" and a lowercase ULID."""
        digits = "0123456789abcdefghjkmnpqrstvwxyz"
        n = (time.time_ns() // 10**6) << 80 | secrets.randbits(80)
        return "rec_" + "".join(digits[n >> shift & 31] for shift in range(125, -1, -5))


def open_records(db: str | Path | None = None) -> Records:
    """Open the records of the database at db. The default is the database of the app."""
    path = db or os.environ["TREBI_APP_DB"]
    return Records(Database(Path(path)).connect())
