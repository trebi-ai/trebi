import { AppServer, JsonLog, Settings } from "../deno/mod.ts";

const settings = Settings.fromEnv();
const log = new JsonLog();
log.info("settings", { ...settings });
new AppServer(settings, (_req, path) => Response.json({ path }), log).serve();
