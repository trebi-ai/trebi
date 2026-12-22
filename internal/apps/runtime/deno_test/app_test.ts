import { deepStrictEqual as equal, ok, throws } from "node:assert";
import { Database, JsonLog, Migrator, Router, Settings, viewer } from "../deno/mod.ts";

const env: Record<string, string> = {
  TREBI_APP_DATA: "/d",
  TREBI_APP_DB: "/d/app.db",
  TREBI_APP_BASE: "/apps/shop/",
  PORT: "0",
  TREBI_APP_CHECK: "1",
  TREBI_APP_URL: "http://127.0.0.1/apps/shop/",
  TREBI_APP_ID: "art_1",
};

const read = {
  dataDir: "/d",
  dbPath: "/d/app.db",
  base: "/apps/shop/",
  port: 0,
  check: true,
  appUrl: "http://127.0.0.1/apps/shop/",
  appId: "art_1",
};

Deno.test("Settings reads each name", () => {
  equal({ ...Settings.fromEnv((name) => env[name]) }, read);
});

Deno.test("Migrator applies each file once and rolls back a failed file", () => {
  const root = Deno.makeTempDirSync();
  const folder = root + "/migrations";
  Deno.mkdirSync(folder);
  const write = (name: string, sql: string) =>
    Deno.writeTextFileSync(`${folder}/${name}`, sql);
  write("001_init.sql", "CREATE TABLE a (x);\nCREATE TABLE b (x);");
  const db = new Database(root + "/data/app.db").open();
  const migrator = new Migrator(db, new URL(`file://${folder}`));
  equal(migrator.apply(), ["001_init.sql"]);
  equal(migrator.apply(), []);
  write("002_bad.sql", "CREATE TABLE c (x);\nnot sql;");
  throws(() => migrator.apply());
  equal(
    db.prepare(
      "SELECT name FROM sqlite_master WHERE type='table' ORDER BY name",
    ).all().map((row) => row.name),
    ["a", "b", "schema_migrations"],
  );
  equal(new Migrator(db, root + "/none").apply(), []);
  db.close();
  Deno.removeSync(root, { recursive: true });
});

Deno.test("Database sets the pragmas", () => {
  const root = Deno.makeTempDirSync();
  const db = new Database(root + "/app.db").open();
  const pragma = (name: string) =>
    Object.values(db.prepare(`PRAGMA ${name}`).get()!)[0];
  equal(pragma("journal_mode"), "wal");
  equal(pragma("synchronous"), 1);
  equal(pragma("foreign_keys"), 1);
  equal(pragma("busy_timeout"), 5000);
  db.close();
  Deno.removeSync(root, { recursive: true });
});

Deno.test("JsonLog writes JSON lines and cuts an activity", () => {
  const lines: string[] = [];
  const log = new JsonLog({ write: (line) => lines.push(line) });
  log.info("hello", { n: 1 });
  log.error("bad");
  log.activity("é".repeat(201));
  const [info, error, activity] = lines.map((line) => JSON.parse(line));
  equal([info.level, info.message, info.n], ["INFO", "hello", 1]);
  equal(error.level, "ERROR");
  equal(activity, { activity: "é".repeat(200) });
});

Deno.test("AppServer serves under the Trebi permissions", async () => {
  // The names that Trebi allows to a service.
  const allowed = [...Object.keys(env), "TMPDIR", "TREBI_URL"];
  const child = new Deno.Command(Deno.execPath(), {
    args: [
      "run",
      "--no-prompt",
      `--allow-env=${allowed.join(",")},TREBI_APP_TOKEN`,
      "--allow-net=127.0.0.1",
      new URL("./serve_fixture.ts", import.meta.url).pathname,
    ],
    env,
    stdout: "piped",
  }).spawn();
  const reader = child.stdout.pipeThrough(new TextDecoderStream()).getReader();
  let out = "";
  while (out.split("\n").length < 3) {
    const { value, done } = await reader.read();
    ok(!done, out);
    out += value;
  }
  const [settings, listening] = out.trim().split("\n").map((l) =>
    JSON.parse(l)
  );
  equal(settings.appId, "art_1");
  const get = async (path: string) => {
    const res = await fetch(`http://127.0.0.1:${listening.port}${path}`);
    return [res.status, await res.json()];
  };
  equal(await get("/apps/shop/healthz"), [200, { ok: true }]);
  equal(await get("/apps/shop/api/x"), [200, { path: "/api/x" }]);
  equal(await get("/healthz"), [404, { error: "not found" }]);
  child.kill("SIGTERM");
  equal((await child.status).code, 0);
  await reader.cancel();
});

Deno.test("Router matches a route, and lists the operations", async () => {
  const seen: unknown[] = [];
  const router = new Router()
    .route({
      method: "GET",
      path: "/items",
      id: "list_items",
      title: "List",
      input: {
        type: "object",
        properties: { q: { type: "string" } },
        required: ["q"],
      },
    }, (_req, _params, input) => {
      seen.push(input);
      return new Response("list");
    })
    .route(
      { method: "DELETE", path: "/items/:id", id: "drop_item", title: "Drop" },
      (_req, params) => {
        seen.push(params);
        return new Response("drop");
      },
    )
    .route(
      {
        method: "POST",
        path: "/find",
        id: "find",
        title: "Find",
        effect: "read",
        input: { type: "object" },
      },
      (_req, _params, input) => {
        seen.push(input);
        return new Response("find");
      },
    )
    .route(
      {
        method: "GET",
        path: "/ws",
        id: "socket",
        title: "S",
        hidden: "a WebSocket",
      },
      () => new Response(),
    );
  const call = async (method: string, path: string, body?: string) => {
    const init = body === undefined ? { method } : { method, body };
    const res = await router.handle(
      new Request("http://app" + path, init),
      path.split("?")[0]!,
    );
    return res && [res.status, await res.text()];
  };
  equal(await call("GET", "/items?q=a"), [200, "list"]);
  equal(await call("DELETE", "/items/a%20b"), [200, "drop"]);
  equal(await call("POST", "/find", '{"n":1}'), [200, "find"]);
  equal((await call("POST", "/find", "{"))![0], 400);
  equal(await call("PUT", "/items"), undefined);
  equal(seen, [{ q: "a" }, { id: "a b" }, { n: 1 }]);

  const { paths } = router.operations();
  equal(Object.keys(paths), ["/items", "/items/{id}", "/find"]);
  equal(paths["/items"]!.get!.parameters, [
    { name: "q", in: "query", required: true, schema: { type: "string" } },
  ]);
  equal(paths["/items/{id}"]!.delete!.parameters, [
    { name: "id", in: "path", required: true, schema: { type: "string" } },
  ]);
  equal(paths["/find"]!.post!["x-trebi-effect"], "read");
});

Deno.test("viewer reads the headers of Trebi", () => {
  const of = (headers: Record<string, string>) =>
    viewer(new Request("http://127.0.0.1/", { headers }));
  equal(
    of({
      "X-Trebi-Person": "Ana%20B",
      "X-Trebi-Role": "admin",
      "X-Trebi-Via": "local",
    }),
    { person: "Ana B", role: "admin", via: "local", guest: false },
  );
  equal(of({}), { person: "", role: "guest", via: "", guest: true });
});
