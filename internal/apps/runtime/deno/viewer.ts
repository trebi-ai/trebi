/** Who makes a request. Trebi sets it, so read no network login header. */
export interface Viewer {
  /** The Trebi person, or "" for a guest and on a machine with no admin. */
  person: string;
  role: "admin" | "member" | "guest";
  /** "local", "network", or "phone". */
  via: string;
  guest: boolean;
}

/** The viewer of req. A request that names no role is of a guest. */
export function viewer(req: Request): Viewer {
  const h = req.headers;
  const role = h.get("X-Trebi-Role");
  const known = role === "admin" || role === "member";
  return {
    person: decodeURIComponent(h.get("X-Trebi-Person") ?? ""),
    role: known ? role : "guest",
    via: h.get("X-Trebi-Via") ?? "",
    guest: !known,
  };
}
