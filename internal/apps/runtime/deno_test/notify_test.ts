import { deepStrictEqual as equal, rejects } from "node:assert";
import { notify, NotifyError } from "../deno/mod.ts";

Deno.test("notify posts the notice with the app token", async () => {
  const seen: unknown[] = [];
  const server = Deno.serve({ hostname: "127.0.0.1", port: 0, onListen() {} }, async (req) => {
    const body = await req.json();
    seen.push([new URL(req.url).pathname, req.headers.get("authorization"), body]);
    if (body.title === "many") {
      const error = { code: "rate_limited", message: "wait", details: { retry_after_ms: 5000 } };
      return Response.json({ error }, { status: 429 });
    }
    return Response.json({ items: ["01A"] });
  });
  Deno.env.set("TREBI_URL", `http://127.0.0.1:${server.addr.port}`);
  Deno.env.set("TREBI_APP_ID", "art_1");
  Deno.env.set("TREBI_APP_TOKEN", "app-token");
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
    Deno.env.delete("TREBI_APP_TOKEN");
    await rejects(notify({ to: ["owner"], title: "Oil" }), NotifyError);
  } finally {
    for (const name of ["TREBI_URL", "TREBI_APP_ID", "TREBI_APP_TOKEN"]) Deno.env.delete(name);
    await server.shutdown();
  }
});
