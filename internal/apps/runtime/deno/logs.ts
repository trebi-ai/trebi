import { AsyncLocalStorage } from "node:async_hooks";

type Fields = Record<string, unknown>;
type Level = "debug" | "info" | "warn" | "error";

const SECRET = /password|secret|token|authorization|cookie|api_key/i;
const requests = new AsyncLocalStorage<{ trace: string; detail: boolean }>();

/** Writes one JSON object per line, with the trace of the request. */
export class JsonLog {
  constructor(
    private readonly out: { write(line: string): void } = {
      // deno-lint-ignore no-console
      write: (line) => console.log(line),
    },
  ) {}

  /** Runs fn so that each line that it writes has the trace of req. */
  inRequest<T>(req: Request, fn: () => T): T {
    return requests.run({
      trace: req.headers.get("X-Trebi-Trace") ?? "",
      detail: req.headers.get("X-Trebi-Detail") === "1",
    }, fn);
  }

  /** Writes only for a request with detailed logs. */
  debug(event: string, fields?: Fields): void {
    if (requests.getStore()?.detail) this.record("debug", event, fields);
  }

  info(event: string, fields?: Fields): void {
    this.record("info", event, fields);
  }

  warn(event: string, fields?: Fields): void {
    this.record("warn", event, fields);
  }

  error(event: string, fields?: Fields): void {
    this.record("error", event, fields);
  }

  /** Writes one line for the activity of the app. A person sees it. */
  activity(text: string): void {
    this.out.write(
      JSON.stringify({ activity: [...text].slice(0, 200).join("") }),
    );
  }

  private record(level: Level, event: string, fields: Fields = {}): void {
    const line: Fields = {};
    for (const [key, value] of Object.entries(fields)) {
      if (value instanceof Error && !SECRET.test(key)) {
        line.err = String(value);
        line.stack = value.stack;
      } else {
        line[key] = value;
      }
    }
    Object.assign(line, {
      ts: new Date().toISOString(),
      level,
      event,
      trace: requests.getStore()?.trace || undefined,
    });
    this.out.write(JSON.stringify(line, (key, value) => {
      if (SECRET.test(key)) return "‹hidden›";
      return typeof value === "bigint" ? String(value) : value;
    }));
  }
}
