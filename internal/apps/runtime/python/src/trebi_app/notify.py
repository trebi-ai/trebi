"""Notices of the app to people. The manifest declares capabilities.notify."""

import json
import os
from collections.abc import Sequence
from urllib.error import HTTPError
from urllib.parse import quote
from urllib.request import ProxyHandler, Request, build_opener

# Trebi is on this machine: no proxy reaches it.
_OPENER = build_opener(ProxyHandler({}))


class NotifyError(Exception):
    """A notice that Trebi did not take. retry_after_ms is set for too many notices."""

    def __init__(self, code: str, message: str, retry_after_ms: int | None = None) -> None:
        super().__init__(message)
        self.code = code
        self.retry_after_ms = retry_after_ms


def notify(
    to: Sequence[str],
    title: str,
    body: str | None = None,
    key: str | None = None,
    link: str | None = None,
    urgent: bool = False,
) -> list[str]:
    """Send a notice and return the ids of the Inbox items.

    to holds owner, admins, members, everyone, or person names.
    """
    url, app_id, token = (os.environ.get(n) for n in ("TREBI_URL", "TREBI_APP_ID", "TREBI_APP_TOKEN"))
    if not url or not app_id or not token:
        raise NotifyError("unavailable", "Trebi takes no notice from this app now")
    notice = {"to": list(to), "title": title, "body": body, "key": key, "link": link, "urgent": urgent}
    request = Request(
        f"{url.rstrip('/')}/v1/apps/{quote(app_id, safe='')}/notify",
        data=json.dumps({k: v for k, v in notice.items() if v is not None}).encode(),
        headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"},
    )
    try:
        with _OPENER.open(request, timeout=30) as reply:
            return json.load(reply)["items"]
    except HTTPError as e:
        error = json.load(e)["error"]
        retry = (error.get("details") or {}).get("retry_after_ms")
        raise NotifyError(error["code"], error["message"], retry) from e
