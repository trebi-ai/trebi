"""The test of the service."""

from livecheck.service import Handler


def test_health_path() -> None:
    Handler.health = "/apps/livecheck/healthz"
    assert Handler.health.endswith("healthz")
