import process from "node:process";

type Get = (name: string) => string | undefined;

/** The values that Trebi gives to the app. */
export class Settings {
  readonly dataDir: string;
  readonly dbPath: string;
  readonly base: string;
  readonly port: number;
  readonly check: boolean;
  readonly appUrl: string;
  readonly appId: string;

  private constructor(get: Get) {
    this.dataDir = get("TREBI_APP_DATA") ?? "";
    this.dbPath = get("TREBI_APP_DB") ?? "";
    this.base = get("TREBI_APP_BASE") ?? "";
    this.port = Number(get("PORT") ?? "0");
    this.check = get("TREBI_APP_CHECK") === "1";
    this.appUrl = get("TREBI_APP_URL") ?? "";
    this.appId = get("TREBI_APP_ID") ?? "";
  }

  /** Reads each value by its name: the sandbox blocks a read of all names. */
  static fromEnv(get: Get = (name) => process.env[name]): Settings {
    return new Settings(get);
  }
}
