import { deepStrictEqual as equal, rejects } from "node:assert";
import { once } from "node:events";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import process from "node:process";
import { test } from "node:test";
import { json } from "node:stream/consumers";
import { notify, NotifyError } from "../bun/mod.ts";

test("notify posts the notice with the app token", async () => {
  const seen: unknown[] = [];
  const server = createServer(async (req, res) => {
    const body = await json(req) as { title: string };
    seen.push([req.url, req.headers.authorization, body]);
    const error = { code: "rate_limited", message: "wait", details: { retry_after_ms: 5000 } };
    const many = body.title === "many";
    res.writeHead(many ? 429 : 200, { "content-type": "application/json" });
    res.end(JSON.stringify(many ? { error } : { items: ["01A"] }));
  });
  await once(server.listen(0, "127.0.0.1"), "listening");
  process.env.TREBI_URL = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  process.env.TREBI_APP_ID = "art_1";
  process.env.TREBI_APP_TOKEN = "app-token";
  try {
    equal(await notify({ to: ["owner"], title: "Oil", urgent: true }), ["01A"]);
    equal(seen, [[
      "/v1/apps/art_1/notify",
      "Bearer app-token",
      { to: ["owner"], title: "Oil", urgent: true },
    ]]);
    await rejects(
      notify({ to: ["owner"], title: "many" }),
      (e) => e instanceof NotifyError && e.code === "rate_limited" && e.retryAfterMs === 5000,
    );
    delete process.env.TREBI_APP_TOKEN;
    await rejects(notify({ to: ["owner"], title: "Oil" }), NotifyError);
  } finally {
    for (const name of ["TREBI_URL", "TREBI_APP_ID", "TREBI_APP_TOKEN"]) delete process.env[name];
    server.close();
  }
});
