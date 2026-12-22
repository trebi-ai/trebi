import type { JsonLog } from "./logs.ts";
import type { Router } from "./operations.ts";
import type { Settings } from "./settings.ts";

/** Answers a request. path is the part under the base of the app. */
export type Handler = (
  req: Request,
  path: string,
) => Response | Promise<Response>;

/** The service of the app on 127.0.0.1 and on the port of Trebi. */
export class AppServer {
  constructor(
    private readonly settings: Settings,
    private readonly handler: Handler,
    private readonly log: JsonLog,
    private readonly health: string = "/healthz",
    private readonly router?: Router,
  ) {}

  serve(): Deno.HttpServer {
    const server = Deno.serve({
      hostname: "127.0.0.1",
      port: this.settings.port,
      onListen: ({ port }) => this.log.info("listening", { port }),
      onError: (error) => {
        this.log.error("request failed", { error: String(error) });
        return Response.json({ error: "internal error" }, { status: 500 });
      },
    }, (req) => this.answer(req));
    Deno.addSignalListener("SIGTERM", () => {
      // An open stream must not hold the stop.
      setTimeout(() => Deno.exit(0), 2000);
      server.shutdown().then(() => Deno.exit(0));
    });
    return server;
  }

  private answer(req: Request): Response | Promise<Response> {
    const base = this.settings.base.replace(/\/$/, "");
    const { pathname } = new URL(req.url);
    if (!pathname.startsWith(base + "/")) {
      return Response.json({ error: "not found" }, { status: 404 });
    }
    const path = pathname.slice(base.length);
    if (path === this.health) return Response.json({ ok: true });
    // The app address never forwards _trebi/, so only Trebi asks this path.
    if (this.router && path === "/_trebi/operations") {
      return Response.json(this.router.operations());
    }
    return this.handler(req, path);
  }
}
