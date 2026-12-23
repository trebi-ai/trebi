import { mkdirSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { DatabaseSync } from "node:sqlite";

/** The SQLite file of the app. */
export class Database {
  constructor(readonly path: string) {}

  open(): DatabaseSync {
    mkdirSync(dirname(this.path), { recursive: true });
    const db = new DatabaseSync(this.path);
    db.exec(
      "PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; " +
        "PRAGMA synchronous=NORMAL; PRAGMA foreign_keys=ON",
    );
    return db;
  }
}

/** Applies the SQL files of a folder that the database does not have yet. */
export class Migrator {
  constructor(
    private readonly db: DatabaseSync,
    private readonly folder: string | URL,
  ) {}

  /** Applies each new file in number order, one transaction for each. */
  apply(): string[] {
    this.db.exec(
      "CREATE TABLE IF NOT EXISTS schema_migrations " +
        "(name TEXT PRIMARY KEY, applied_at TEXT NOT NULL)",
    );
    const applied = new Set(
      this.db.prepare("SELECT name FROM schema_migrations").all()
        .map((row) => row.name),
    );
    const done: string[] = [];
    for (const name of this.files()) {
      if (applied.has(name)) continue;
      const sql = readFileSync(this.file(name), "utf8");
      this.db.exec("BEGIN");
      try {
        this.db.exec(sql);
        this.db.prepare(
          "INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)",
        ).run(name, new Date().toISOString());
        this.db.exec("COMMIT");
      } catch (error) {
        // SQLite can end the transaction itself.
        if (this.db.isTransaction) this.db.exec("ROLLBACK");
        throw error;
      }
      done.push(name);
    }
    return done;
  }

  private files(): string[] {
    try {
      return readdirSync(this.folder)
        .filter((name) => /^\d{3}_.*\.sql$/.test(name))
        .sort();
    } catch (error) {
      if ((error as { code?: string }).code === "ENOENT") return [];
      throw error;
    }
  }

  private file(name: string): string | URL {
    if (typeof this.folder === "string") return join(this.folder, name);
    return new URL(name, this.folder.href.replace(/\/?$/, "/"));
  }
}
