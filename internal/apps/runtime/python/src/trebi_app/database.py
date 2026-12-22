"""The database of the app: one SQLite file, and its migrations."""

import sqlite3
from datetime import UTC, datetime
from pathlib import Path


class Database:
    """The SQLite file of the app."""

    def __init__(self, path: Path) -> None:
        self.path = path

    def connect(self) -> sqlite3.Connection:
        """Open the file, set WAL mode and the foreign keys, and give the rows by name.

        The connection can move from one thread to another: a test opens it on
        its own thread, and the service then runs on the thread of its event loop.
        One thread uses it at a time.
        """
        self.path.parent.mkdir(parents=True, exist_ok=True)
        conn = sqlite3.connect(self.path, check_same_thread=False)
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA busy_timeout=5000")
        conn.execute("PRAGMA journal_mode=WAL")
        conn.execute("PRAGMA synchronous=NORMAL")
        conn.execute("PRAGMA foreign_keys=ON")
        return conn


class Migrator:
    """Apply the SQL files of the migrations folder that the database does not have yet."""

    def __init__(self, conn: sqlite3.Connection, folder: Path) -> None:
        self.conn = conn
        self.folder = folder

    def apply(self) -> list[str]:
        """Apply each new file in number order, one transaction for each. It returns their names."""
        self.conn.execute(
            "CREATE TABLE IF NOT EXISTS schema_migrations ("
            "name TEXT PRIMARY KEY, applied_at TEXT NOT NULL)"
        )
        applied = {row[0] for row in self.conn.execute("SELECT name FROM schema_migrations")}
        done: list[str] = []
        for path in sorted(self.folder.glob("[0-9][0-9][0-9]_*.sql")):
            if path.name in applied:
                continue
            try:
                self.conn.execute("BEGIN")
                for statement in self._statements(path.read_text(encoding="utf-8")):
                    self.conn.execute(statement)
                self.conn.execute(
                    "INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)",
                    (path.name, datetime.now(UTC).isoformat()),
                )
                self.conn.commit()
            except sqlite3.Error:
                # A migration that fails leaves nothing in the database.
                self.conn.rollback()
                raise
            done.append(path.name)
        return done

    @staticmethod
    def _statements(script: str) -> list[str]:
        """Split the text of a migration into its SQL statements."""
        out: list[str] = []
        text = ""
        for line in script.splitlines(keepends=True):
            text += line
            if sqlite3.complete_statement(text):
                out.append(text.strip())
                text = ""
        if text.strip():
            out.append(text.strip())
        return out
