type Fields = Record<string, unknown>;

/** Writes one JSON object per line. */
export class JsonLog {
  constructor(
    private readonly out: { write(line: string): void } = {
      write: (line) => console.log(line),
    },
  ) {}

  info(msg: string, fields?: Fields): void {
    this.record("INFO", msg, fields);
  }

  error(msg: string, fields?: Fields): void {
    this.record("ERROR", msg, fields);
  }

  /** Writes one line for the activity of the app. A person sees it. */
  activity(text: string): void {
    this.line({ activity: [...text].slice(0, 200).join("") });
  }

  private record(level: string, message: string, fields?: Fields): void {
    this.line({ ...fields, time: new Date().toISOString(), level, message });
  }

  private line(value: Fields): void {
    this.out.write(JSON.stringify(value));
  }
}
