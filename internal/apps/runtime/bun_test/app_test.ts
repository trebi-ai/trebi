import { deepStrictEqual as equal, ok, throws } from "node:assert";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import process from "node:process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import process from "node:process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import {
  AppServer,
  Database,
  JsonLog,
  Migrator,
  Router,
  Settings,
  viewer,
} from "../bun/mod.ts";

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

test("Settings reads each name", () => {
  equal({ ...Settings.fromEnv((name) => env[name]) }, read);
});

test("Migrator applies each file once and rolls back a failed file", () => {
  const root = mkdtempSync(tmpdir() + "/app-");
  const folder = root + "/migrations";
  mkdirSync(folder);
  const write = (name: string, sql: string) =>
    writeFileSync(`${folder}/${name}`, sql);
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
  rmSync(root, { recursive: true });
});

test("Database sets the pragmas", () => {
  const root = mkdtempSync(tmpdir() + "/app-");
  const db = new Database(root + "/app.db").open();
  const pragma = (name: string) =>
    Object.values(db.prepare(`PRAGMA ${name}`).get()!)[0];
  equal(pragma("journal_mode"), "wal");
  equal(pragma("synchronous"), 1);
  equal(pragma("foreign_keys"), 1);
  equal(pragma("busy_timeout"), 5000);
  db.close();
  rmSync(root, { recursive: true });
});

test("JsonLog writes a line, hides a secret, and cuts an activity", () => {
  const lines: string[] = [];
  const log = new JsonLog({ write: (line) => lines.push(line) });
  log.info("order.add", { msg: "added", n: 1, auth: { Token: "t" } });
  log.debug("order.read");
  log.error("order.fail", { error: new Error("bad"), password: "p" });
  log.activity("é".repeat(201));
  const [info, error, activity, ...rest] = lines.map((line) =>
    JSON.parse(line)
  );
  equal(
    [info.level, info.event, info.msg, info.n, info.auth, info.trace],
    ["info", "order.add", "added", 1, { Token: "‹hidden›" }, undefined],
  );
  equal(
    [error.level, error.err, error.password],
    ["error", "Error: bad", "‹hidden›"],
  );
  ok(error.stack.includes("Error: bad"));
  equal(activity, { activity: "é".repeat(200) });
  equal(rest, []);
});

test("AppServer gives each request its trace and one request line", async () => {
  const lines: Record<string, unknown>[] = [];
  const log = new JsonLog({ write: (line) => lines.push(JSON.parse(line)) });
  const deep = async (path: string) => {
    // The first request waits for the second.
    await new Promise((done) => setTimeout(done, path === "/a" ? 40 : 1));
    log.debug("deep.step", { path });
    log.info("deep.done", { path });
  };
  const router = new Router().route(
    { method: "GET", path: "/items/:id", id: "get_item", title: "Get" },
    () => new Response("ok"),
  );
  const server = new AppServer(
    { ...read, base: "/apps/shop/" },
    async (req, path) => {
      if (path === "/boom") throw new Error("boom");
      await deep(path);
      return await router.handle(req, path) ?? new Response("ok");
    },
    log,
    "/healthz",
    router,
  ).serve();
  const { port } = server.addr;
  const get = async (path: string, headers: Record<string, string>) => {
    const res = await fetch(`http://127.0.0.1:${port}/apps/shop${path}`, {
      headers,
    });
    await res.text();
    return res.status;
  };
  equal(
    await Promise.all([
      get("/a", { "X-Trebi-Trace": "tr_a" }),
      get("/b", { "X-Trebi-Trace": "tr_b", "X-Trebi-Detail": "1" }),
    ]),
    [200, 200],
  );
  equal(await get("/items/rec_01jabcdefg", {}), 200);
  equal(await get("/boom", { "X-Trebi-Trace": "tr_c" }), 500);
  equal(await get("/x/42", {}), 200);
  await server.shutdown();

  const of = (event: string) => lines.filter((line) => line.event === event);
  equal(
    of("deep.done").slice(0, 2).map((l) => [l.path, l.trace]),
    [["/b", "tr_b"], ["/a", "tr_a"]],
  );
  equal(of("deep.step").map((l) => l.path), ["/b"]);
  equal(
    of("request").map((l) => [l.level, l.route, l.status, l.trace]),
    [
      ["info", "/b", 200, "tr_b"],
      ["info", "/a", 200, "tr_a"],
      ["info", "/items/:id", 200, undefined],
      ["error", "/boom", 500, "tr_c"],
      ["info", "/x/:id", 200, undefined],
    ],
  );
  ok(String(of("request")[3]!.stack).includes("Error: boom"));
});

test("AppServer serves as a process and stops on SIGTERM", async () => {
  const fixture = fileURLToPath(new URL("./serve_fixture.ts", import.meta.url));
  const child = spawn(process.execPath, [fixture], { env, stdio: ["ignore", "pipe", "inherit"] });
  let out = "";
  while (out.split("\n").length < 3) {
    const [chunk] = await once(child.stdout, "data");
    out += chunk;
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
  equal((await once(child, "exit"))[0], 0);
});

test("Router matches a route, and lists the operations", async () => {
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
      {
        method: "DELETE",
        path: "/items/:id/:part",
        id: "drop_item",
        title: "Drop",
        params: { id: "The id of the item" },
      },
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
  equal(await call("DELETE", "/items/a%20b/top"), [200, "drop"]);
  equal(await call("POST", "/find", '{"n":1}'), [200, "find"]);
  equal((await call("POST", "/find", "{"))![0], 400);
  equal(await call("PUT", "/items"), undefined);
  equal(seen, [{ q: "a" }, { id: "a b", part: "top" }, { n: 1 }]);

  const { paths } = router.operations();
  equal(Object.keys(paths), ["/items", "/items/{id}/{part}", "/find", "/ws"]);
  equal(paths["/items"]!.get!.parameters, [
    { name: "q", in: "query", required: true, schema: { type: "string" } },
  ]);
  equal(paths["/items/{id}/{part}"]!.delete!.parameters, [
    {
      name: "id",
      in: "path",
      required: true,
      description: "The id of the item",
      schema: { type: "string" },
    },
    { name: "part", in: "path", required: true, schema: { type: "string" } },
  ]);
  equal(paths["/ws"]!.get!["x-trebi-hidden"], "a WebSocket");
  equal(paths["/find"]!.post!["x-trebi-effect"], "read");
});

test("viewer reads the headers of Trebi", () => {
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
