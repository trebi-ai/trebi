import json
import sqlite3
from pathlib import Path
from typing import Any

import pytest
from trebi_app import RecordsError, open_records

FIXTURES = Path(__file__).resolve().parents[2] / "records" / "testdata" / "conformance"


def prepare(path: Path, spec: dict[str, Any]) -> sqlite3.Connection:
    """Make the file that the daemon makes: the description and the tables."""
    db = sqlite3.connect(path, isolation_level=None)
    db.execute("CREATE TABLE _trebi_schema (id INTEGER PRIMARY KEY, spec_json TEXT)")
    db.execute("INSERT INTO _trebi_schema VALUES (1, ?)", [json.dumps(spec)])
    sql = {"number": "REAL", "money": "INTEGER", "duration": "INTEGER", "yes_no": "INTEGER"}
    for name, kind in spec.items():
        columns = ", ".join(
            f'"{field}" {sql.get(f["type"], "TEXT")}' for field, f in kind["fields"].items()
        )
        db.execute(
            f'CREATE TABLE "{name}" (id TEXT PRIMARY KEY, revision INTEGER, created_at TEXT,'
            f" updated_at TEXT, owner TEXT, {columns}) STRICT"
        )
    return db


@pytest.mark.parametrize("fixture", sorted(FIXTURES.glob("*.json")), ids=lambda p: p.stem)
def test_takes_and_refuses_the_values_of_the_daemon(fixture: Path, tmp_path: Path) -> None:
    data = json.loads(fixture.read_text(encoding="utf-8"))
    spec = {"car": {"fields": {"name": {"type": "text"}}}, "x": {"fields": {"f": data["field"]}}}
    db = prepare(tmp_path / "app.db", spec)
    db.execute("INSERT INTO car (id, revision) VALUES ('rec_01jfx3a', 1)")
    records = open_records(tmp_path / "app.db")
    for case in data["cases"]:
        if "error" in case:
            with pytest.raises(RecordsError) as raised:
                records.add("x", {"f": case["in"]})
            fault = {"field": "fields.f", "message": case["error"]}
            assert (raised.value.code, raised.value.details) == ("invalid", {"fields": [fault]})
            continue
        item = records.add("x", {"f": case["in"]})
        row = db.execute("SELECT f FROM x WHERE id=?", [item["id"]]).fetchone()
        assert row[0] == case["stored"], case["name"]
        assert records.get("x", item["id"]) == item
        # The value of the wire gives the same stored value.
        again = records.add("x", {"f": item["fields"]["f"]})
        assert again["fields"]["f"] == item["fields"]["f"], case["name"]


def test_writes_lists_and_removes(tmp_path: Path) -> None:
    link = {"type": "link", "to": "car"}
    prepare(
        tmp_path / "app.db",
        {
            "car": {"title": "name", "fields": {"name": {"type": "text", "required": True}}},
            "service": {
                "fields": {
                    "kind": {"type": "text", "default": "Oil"},
                    "cost": {"type": "money", "currency": "BRL"},
                    "car": link,
                }
            },
            "trip": {"fields": {"car": {**link, "on_remove": "clear"}}},
        },
    )
    records = open_records(tmp_path / "app.db")

    def fault(code: str, call: Any) -> dict[str, Any]:  # noqa: ANN401
        with pytest.raises(RecordsError) as raised:
            call()
        assert raised.value.code == code
        return raised.value.details

    car = records.add("car", {"name": "Civic"}, id="civic")
    assert (car["id"], car["title"], car["revision"]) == ("civic", "Civic", 1)
    fault("conflict", lambda: records.add("car", {"name": "Fit"}, id="civic"))
    fault("invalid", lambda: records.add("car", {}))
    fault("not_found", lambda: records.add("boat", {}))
    fault("not_found", lambda: records.get("car", "none"))

    for cost in (320.5, 10, None, 99):
        records.add("service", {"cost": cost, "car": "civic"})
    query = {"sort": ["-cost"], "limit": 3, "count": True}
    first = records.list("service", query)
    rest = records.list("service", {**query, "cursor": first["next_cursor"]})
    items = first["items"] + rest["items"]
    assert [r["fields"]["cost"] for r in items] == [320.5, 99, 10, None]
    assert (first["total"], rest.get("next_cursor"), items[0]["fields"]["kind"]) == (4, None, "Oil")
    where = [{"field": "cost", "op": "gt", "value": 50}]
    assert len(records.list("service", {"where": where, "q": "oI"})["items"]) == 2
    bad = {"cursor": first["next_cursor"]}
    assert fault("validation", lambda: records.list("service", bad)) == {"param": "cursor"}

    changed = records.change("car", "civic", {"name": "Civic 2"}, if_revision=1)
    assert (changed["revision"], changed["fields"]["name"]) == (2, "Civic 2")
    details = fault("conflict", lambda: records.change("car", "civic", {}, if_revision=1))
    assert details == {"revision": 2}
    fault("invalid", lambda: records.change("car", "civic", {"name": None}))

    trip = records.add("trip", {"car": "civic"})
    details = fault("in_use", lambda: records.remove("car", "civic"))
    assert details == {"type": "service", "field": "car", "count": 4}
    for r in records.list("service")["items"]:
        records.remove("service", r["id"])
    assert records.remove("car", "civic") == {"id": "civic", "removed": True}
    cleared = records.get("trip", trip["id"])
    assert (cleared["fields"]["car"], cleared["revision"]) == (None, 2)


def test_sets_an_owner_and_checks_the_names(tmp_path: Path) -> None:
    fields = {"name": {"type": "text"}, "driver": {"type": "person"}}
    db = prepare(tmp_path / "app.db", {"trip": {"scope": "each_person", "fields": fields}})
    records = open_records(tmp_path / "app.db")
    # With no list of Trebi, each name passes and no record gets an owner.
    assert records.add("trip", {"driver": "Nobody"})["fields"]["owner"] is None
    db.execute("CREATE TABLE _trebi_people (id INTEGER PRIMARY KEY, names TEXT)")
    db.execute("INSERT INTO _trebi_people VALUES (1, ?)", [json.dumps(["Ana", "Ana", "Bo"])])
    trip = records.add("trip", {"driver": "bo"})
    assert (trip["fields"]["driver"], trip["fields"]["owner"]) == ("Bo", "Ana")
    assert records.change("trip", trip["id"], {"owner": "BO"})["fields"]["owner"] == "Bo"
    for values in ({"owner": "Cy"}, {"owner": ""}, {"owner": None}, {"driver": "Cy"}):
        with pytest.raises(RecordsError) as raised:
            records.add("trip", values)
        assert raised.value.code == "invalid", values
