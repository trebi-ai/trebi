import asyncio
import json
import logging
import sys
import threading
from collections.abc import Iterator
from typing import Any

import pytest
from trebi_app import Log, TraceMiddleware
from trebi_app.logs import Message, Scope


@pytest.fixture
def lines(capsys: pytest.CaptureFixture[str]) -> Iterator[Any]:
    root = logging.getLogger()
    saved = (root.handlers, root.level, sys.excepthook, threading.excepthook)
    Log.get.cache_clear()
    Log.get()
    yield lambda: [json.loads(line) for line in capsys.readouterr().out.splitlines()]
    root.handlers, root.level, sys.excepthook, threading.excepthook = saved
    Log.get.cache_clear()


def test_log_writes_a_line_and_hides_a_secret(lines: Any) -> None:
    Log.get().info("order.add", {"msg": "added", "n": 1, "auth": {"Token": "t"}})
    Log.get().debug("order.read")
    Log.get().error("order.fail", {"error": ValueError("bad"), "api_key": "k"})
    logging.getLogger("shop").warning("low")
    info, error, record = lines()
    assert [info[k] for k in ("level", "event", "msg", "n")] == ["info", "order.add", "added", 1]
    assert info["auth"] == {"Token": "‹hidden›"}
    assert "trace" not in info
    assert (error["err"], error["api_key"]) == ("ValueError: bad", "‹hidden›")
    assert "ValueError: bad" in error["stack"]
    assert (record["level"], record["event"], record["msg"]) == ("warn", "log.record", "low")


async def _app(scope: Scope, receive: Any, send: Any) -> None:
    path = scope["path"]
    if path.endswith("/boom"):
        raise RuntimeError("boom")
    # The first request waits for the second.
    await asyncio.sleep(0.04 if path.endswith("/a") else 0.001)
    Log.get().debug("deep.step", {"path": path})
    Log.get().info("deep.done", {"path": path})
    await send({"type": "http.response.start", "status": 200, "headers": []})


async def _get(path: str, headers: dict[str, str]) -> None:
    async def receive() -> Message:
        return {"type": "http.request"}

    async def send(message: Message) -> None:
        pass

    raw = [(k.encode(), v.encode()) for k, v in headers.items()]
    scope = {"type": "http", "method": "GET", "path": path, "headers": raw}
    await TraceMiddleware(_app)(scope, receive, send)


def test_middleware_gives_each_request_its_trace_and_one_line(lines: Any) -> None:
    async def run() -> None:
        await asyncio.gather(
            _get("/apps/shop/a", {"x-trebi-trace": "tr_a"}),
            _get("/apps/shop/b", {"x-trebi-trace": "tr_b", "x-trebi-detail": "1"}),
        )
        await _get("/apps/shop/items/rec_01jabcdefg", {})
        with pytest.raises(RuntimeError):
            await _get("/apps/shop/boom", {"x-trebi-trace": "tr_c"})

    asyncio.run(run())
    got = lines()
    done = [(line["path"], line.get("trace")) for line in got if line["event"] == "deep.done"]
    assert done[:2] == [("/apps/shop/b", "tr_b"), ("/apps/shop/a", "tr_a")]
    assert [line["path"] for line in got if line["event"] == "deep.step"] == ["/apps/shop/b"]
    requests = [line for line in got if line["event"] == "request"]
    assert [(r["level"], r["route"], r["status"], r.get("trace")) for r in requests] == [
        ("info", "/b", 200, "tr_b"),
        ("info", "/a", 200, "tr_a"),
        ("info", "/items/:id", 200, None),
        ("error", "/boom", 500, "tr_c"),
    ]
    assert "RuntimeError: boom" in requests[3]["stack"]
