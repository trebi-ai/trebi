"""Who makes a request. Trebi sets it, so read no network login header."""

from collections.abc import Mapping
from dataclasses import dataclass
from typing import Protocol
from urllib.parse import unquote


class _Request(Protocol):
    @property
    def headers(self) -> Mapping[str, str]: ...


@dataclass(frozen=True)
class Viewer:
    person: str  # "" for a guest and on a machine with no admin
    role: str  # "admin", "member", or "guest"
    via: str  # "local", "network", or "phone"
    guest: bool


def viewer(request: _Request) -> Viewer:
    """The viewer of request. A request that names no role is of a guest."""
    headers = request.headers
    role = headers.get("X-Trebi-Role", "")
    guest = role not in ("admin", "member")
    return Viewer(
        person=unquote(headers.get("X-Trebi-Person", "")),
        role="guest" if guest else role,
        via=headers.get("X-Trebi-Via", ""),
        guest=guest,
    )
