// The routes of the service, and the list of operations that Trebi and the AI read.

export type Effect = "read" | "write" | "destructive";

export type JsonSchema = Record<string, unknown>;

export interface RouteSpec {
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  /** The path under the base of the app, with `:name` parameters. */
  path: string;
  /** `^[a-z][a-z0-9_]{0,47}$` */
  id: string;
  title: string;
  description?: string;
  /** The default: GET reads, DELETE is destructive, each other method writes. */
  effect?: Effect;
  /** The query for GET and DELETE, the JSON body for each other method. */
  input?: JsonSchema;
  output?: JsonSchema;
  /** What each parameter of the path is, by name. */
  params?: Record<string, string>;
  /** Why only the page uses the route. Agents cannot see or call a hidden route. */
  hidden?: string;
}

/** The OpenAPI 3.1 subset of api.json. */
export interface OperationsDoc {
  openapi: "3.1.0";
  paths: Record<string, Record<string, Record<string, unknown>>>;
}

type RouteHandler = (
  req: Request,
  params: Record<string, string>,
  input: unknown,
) => Response | Promise<Response>;

const inQuery = (method: string) => method === "GET" || method === "DELETE";
const json = (schema: JsonSchema) => ({
  content: { "application/json": { schema } },
});

export class Router {
  private readonly routes: {
    spec: RouteSpec;
    pattern: URLPattern;
    handler: RouteHandler;
  }[] = [];

  route(spec: RouteSpec, handler: RouteHandler): this {
    const pattern = new URLPattern({ pathname: spec.path });
    this.routes.push({ spec, pattern, handler });
    return this;
  }

  /** The answer of the route of the method and the path, or undefined. */
  async handle(req: Request, path: string): Promise<Response | undefined> {
    const url = new URL(req.url);
    for (const { spec, pattern, handler } of this.routes) {
      const match = spec.method === req.method &&
        pattern.exec({ pathname: path });
      if (!match) continue;
      const params: Record<string, string> = {};
      for (const [name, value] of Object.entries(match.pathname.groups)) {
        params[name] = decodeURIComponent(value ?? "");
      }
      let input: unknown;
      if (inQuery(spec.method)) {
        const query: Record<string, string | string[]> = {};
        for (const name of url.searchParams.keys()) {
          const all = url.searchParams.getAll(name);
          query[name] = all.length > 1 ? all : all[0]!;
        }
        input = query;
      } else {
        const body = await req.text();
        try {
          input = body === "" ? undefined : JSON.parse(body);
        } catch {
          return Response.json({ error: "the body is not JSON" }, {
            status: 400,
          });
        }
      }
      return await handler(req, params, input);
    }
    return undefined;
  }

  /** The path of the route of the method and the path, as route() got it. */
  pattern(method: string, path: string): string | undefined {
    return this.routes.find((r) =>
      r.spec.method === method && r.pattern.test({ pathname: path })
    )?.spec.path;
  }

  operations(): OperationsDoc {
    const doc: OperationsDoc = { openapi: "3.1.0", paths: {} };
    for (const { spec } of this.routes) {
      const parameters: unknown[] = [];
      const path = spec.path.replace(/:(\w+)/g, (_, name) => {
        const description = spec.params?.[name];
        parameters.push({
          name,
          in: "path",
          required: true,
          ...(description && { description }),
          schema: { type: "string" },
        });
        return `{${name}}`;
      });
      const op: Record<string, unknown> = {
        operationId: spec.id,
        summary: spec.title,
      };
      if (spec.description) op.description = spec.description;
      if (spec.effect) op["x-trebi-effect"] = spec.effect;
      if (spec.hidden !== undefined) op["x-trebi-hidden"] = spec.hidden;
      if (spec.input && inQuery(spec.method)) {
        const required = (spec.input.required ?? []) as string[];
        const properties = (spec.input.properties ?? {}) as JsonSchema;
        for (const [name, schema] of Object.entries(properties)) {
          parameters.push({
            name,
            in: "query",
            required: required.includes(name),
            schema,
          });
        }
      } else if (spec.input) {
        op.requestBody = { required: true, ...json(spec.input) };
      }
      if (parameters.length) op.parameters = parameters;
      if (spec.output) {
        op.responses = {
          "200": { description: "OK", ...json(spec.output) },
        };
      }
      (doc.paths[path] ??= {})[spec.method.toLowerCase()] = op;
    }
    return doc;
  }
}
