// Notices of the app to people. The manifest declares capabilities.notify.
import process from "node:process";

export interface Notice {
  /** `owner`, `admins`, `members`, `everyone`, or person names. */
  to: string[];
  title: string;
  body?: string;
  /** A second notice with the same key updates the open item. */
  key?: string;
  /** A path under the app, such as `#/service/1`. */
  link?: string;
  urgent?: boolean;
}

export class NotifyError extends Error {
  constructor(
    readonly code: string,
    message: string,
    /** Set when the app sent too many notices. */
    readonly retryAfterMs?: number,
  ) {
    super(message);
    this.name = "NotifyError";
  }
}

/** Sends a notice and returns the ids of the Inbox items. */
export async function notify(notice: Notice): Promise<string[]> {
  const url = process.env.TREBI_URL;
  const id = process.env.TREBI_APP_ID;
  const token = process.env.TREBI_APP_TOKEN;
  if (!url || !id || !token) {
    throw new NotifyError("unavailable", "Trebi takes no notice from this app now");
  }
  const res = await fetch(new URL(`/v1/apps/${encodeURIComponent(id)}/notify`, url), {
    method: "POST",
    headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
    body: JSON.stringify(notice),
  });
  const reply = await res.json();
  if (!res.ok) {
    throw new NotifyError(
      reply.error.code,
      reply.error.message,
      reply.error.details?.retry_after_ms,
    );
  }
  return reply.items;
}
