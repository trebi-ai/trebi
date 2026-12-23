import process from "node:process";
import type { JsonLog } from "./logs.ts";
import type { Router } from "./operations.ts";
import type { Settings } from "./settings.ts";

/** Answers a request. path is the part under the base of the app. */
export type Handler = (
  req: Request,
  path: string,
) => Response | Promise<Response>;

/** The running service. */
export interface AppListener {
  readonly addr: { readonly port: number };
  shutdown(): Promise<void>;
}

// The one use of Bun in the package. Another runtime changes only this.
interface BunServer {
  readonly port: number;
  stop(): Promise<void>;
}

interface BunHost {
  serve(options: {
    hostname: string;
    port: number;
    idleTimeout: number;
    fetch(req: Request): Promise<Response>;
  }): BunServer;
}

/** The service of the app on 127.0.0.1 and on the port of Trebi. */
export class AppServer {
  constructor(
    private readonly settings: Settings,
    private readonly handler: Handler,
    private readonly log: JsonLog,
    private readonly health: string = "/healthz",
    private readonly router?: Router,
  ) {}

  serve(): AppListener {
    const host = (globalThis as unknown as { Bun: BunHost }).Bun;
    const bun = host.serve({
      hostname: "127.0.0.1",
      port: this.settings.port,
      idleTimeout: 0, // a long stream stays open
      fetch: (req) => this.log.inRequest(req, () => this.logged(req)),
    });
    this.log.info("server.listen", { port: bun.port });
    const server: AppListener = {
      addr: { port: bun.port },
      shutdown: () => bun.stop(),
    };
    addEventListener("error", (event) => {
      this.log.error("error.uncaught", { error: event.error });
    });
    addEventListener("unhandledrejection", (event) => {
      this.log.error("error.uncaught", { error: event.reason });
    });
    process.on("SIGTERM", () => {
      // An open stream must not hold the stop.
      setTimeout(() => process.exit(0), 2000);
      server.shutdown().then(() => process.exit(0));
    });
    return server;
  }

  /** Answers, then writes the request line. */
  private async logged(req: Request): Promise<Response> {
    const start = performance.now();
    const { pathname } = new URL(req.url);
    const base = this.settings.base.replace(/\/$/, "");
    const path = pathname.startsWith(base + "/")
      ? pathname.slice(base.length)
      : undefined;
    let response: Response;
    let fault: unknown;
    try {
      response = path === undefined
        ? Response.json({ error: "not found" }, { status: 404 })
        : await this.answer(req, path);
    } catch (error) {
      fault = error;
      response = Response.json({ error: "internal error" }, { status: 500 });
    }
    const { status } = response;
    this.log[status >= 500 ? "error" : "info"]("request", {
      method: req.method,
      route: this.router?.pattern(req.method, path ?? pathname) ??
        // A part with a digit that is long, or only digits, is an id.
        (path ?? pathname).replace(
          /\/(\d+|(?=[^/]*\d)[\w-]{8,})(?=\/|$)/g,
          "/:id",
        ),
      status,
      ms: Math.round(performance.now() - start),
      ...(fault === undefined ? {} : { error: fault }),
    });
    return response;
  }

  private answer(req: Request, path: string): Response | Promise<Response> {
    if (path === this.health) return Response.json({ ok: true });
    // The app address never forwards _trebi/, so only Trebi asks this path.
    if (this.router && path === "/_trebi/operations") {
      return Response.json(this.router.operations());
    }
    return this.handler(req, path);
  }
}
