import io
import json
import logging
import sqlite3
from pathlib import Path
from types import SimpleNamespace

import pytest
from trebi_app import Activity, Database, LogSetup, Migrator, Settings, Viewer, viewer


def test_settings_reads_each_name() -> None:
    env = {
        "TREBI_APP_DATA": "/d",
        "TREBI_APP_DB": "/d/app.db",
        "TREBI_APP_BASE": "/apps/shop/",
        "PORT": "81",
        "TREBI_APP_CHECK": "1",
        "TREBI_APP_URL": "http://127.0.0.1/apps/shop/",
        "TREBI_APP_ID": "art_1",
    }
    assert Settings.from_env(env) == Settings(
        Path("/d"), Path("/d/app.db"), "/apps/shop/", 81, True, env["TREBI_APP_URL"], "art_1"
    )


def test_database_sets_the_pragmas(tmp_path: Path) -> None:
    conn = Database(tmp_path / "data" / "app.db").connect()
    names = ["journal_mode", "synchronous", "foreign_keys", "busy_timeout"]
    values = [conn.execute(f"PRAGMA {name}").fetchone()[0] for name in names]
    assert values == ["wal", 1, 1, 5000]


def test_migrator_applies_once_and_rolls_back(tmp_path: Path) -> None:
    conn = Database(tmp_path / "app.db").connect()
    (tmp_path / "001_init.sql").write_text("CREATE TABLE a (x);\nCREATE TABLE b (x);\n")
    migrator = Migrator(conn, tmp_path)
    assert migrator.apply() == ["001_init.sql"]
    assert migrator.apply() == []
    (tmp_path / "002_bad.sql").write_text("CREATE TABLE c (x);\nnot sql;\n")
    with pytest.raises(sqlite3.Error):
        migrator.apply()
    rows = conn.execute("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
    assert [row["name"] for row in rows] == ["a", "b", "schema_migrations"]


def test_log_writes_json_lines() -> None:
    out = io.StringIO()
    root = logging.getLogger()
    handlers, level = root.handlers, root.level
    try:
        LogSetup(out).install()
        logging.getLogger("shop").info("hello")
    finally:
        root.handlers, root.level = handlers, level
    record = json.loads(out.getvalue())
    assert (record["level"], record["logger"], record["message"]) == ("INFO", "shop", "hello")


def test_activity_cuts_at_200_characters() -> None:
    out = io.StringIO()
    Activity(out).note("é" * 201)
    assert json.loads(out.getvalue()) == {"activity": "é" * 200}


def test_viewer_reads_the_headers_of_trebi() -> None:
    headers = {"X-Trebi-Person": "Ana%20B", "X-Trebi-Role": "admin", "X-Trebi-Via": "local"}
    assert viewer(SimpleNamespace(headers=headers)) == Viewer("Ana B", "admin", "local", False)
    assert viewer(SimpleNamespace(headers={})) == Viewer("", "guest", "", True)
