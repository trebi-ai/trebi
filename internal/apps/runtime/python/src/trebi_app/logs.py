"""The logs of the service: one JSON object per line on the standard output."""

import functools
import json
import logging
import re
import sys
import threading
import time
import traceback
from collections.abc import Awaitable, Callable, Mapping, MutableMapping
from contextvars import ContextVar
from datetime import UTC, datetime
from types import TracebackType
from typing import Any, Self, TextIO, cast

_SECRET = re.compile("password|secret|token|authorization|cookie|api_key", re.IGNORECASE)
# The trace and the detail flag of the request.
_REQUEST: ContextVar[tuple[str, bool]] = ContextVar("trebi_request", default=("", False))
# A part of a path that is only digits, or is long and has a digit, is an id.
_ID = re.compile(r"/(\d+|(?=[^/]*\d)[\w-]{8,})(?=/|$)")
# The base of the app is not part of a route.
_BASE = re.compile(r"^/apps/[^/]+")

Scope = MutableMapping[str, Any]
Message = MutableMapping[str, Any]
Receive = Callable[[], Awaitable[Message]]
Send = Callable[[Message], Awaitable[None]]
App = Callable[[Scope, Receive, Send], Awaitable[None]]


class Log:
    """Write one JSON object per line, with the trace of the request."""

    def __init__(self, out: TextIO | None = None) -> None:
        self.out = out

    @classmethod
    @functools.cache
    def get(cls) -> Self:
        """Give the log of the app.

        The first call also takes the loggers of Python and the uncaught errors.
        """
        log = cls()
        log._capture()
        return log

    def debug(self, event: str, fields: Mapping[str, object] | None = None) -> None:
        """Write only for a request with detailed logs."""
        if _REQUEST.get()[1]:
            self._write("debug", event, fields)

    def info(self, event: str, fields: Mapping[str, object] | None = None) -> None:
        """Write a line of the level info."""
        self._write("info", event, fields)

    def warn(self, event: str, fields: Mapping[str, object] | None = None) -> None:
        """Write a line of the level warn."""
        self._write("warn", event, fields)

    def error(self, event: str, fields: Mapping[str, object] | None = None) -> None:
        """Write a line of the level error."""
        self._write("error", event, fields)

    def _write(self, level: str, event: str, fields: Mapping[str, object] | None) -> None:
        line: dict[str, object] = {}
        for key, value in (fields or {}).items():
            if isinstance(value, BaseException) and not _SECRET.search(key):
                line["err"] = f"{type(value).__name__}: {value}"
                line["stack"] = "".join(traceback.format_exception(value))
            else:
                line[key] = value
        line = cast("dict[str, object]", _hide(line))
        line["ts"] = datetime.now(UTC).isoformat(timespec="milliseconds")
        line["level"] = level
        line["event"] = event
        if trace := _REQUEST.get()[0]:
            line["trace"] = trace
        out = self.out or sys.stdout
        out.write(json.dumps(line, default=str) + "\n")
        out.flush()

    def _capture(self) -> None:
        root = logging.getLogger()
        root.handlers = [_Handler(self)]
        root.setLevel(logging.INFO)
        for name in ("uvicorn", "uvicorn.error"):
            logger = logging.getLogger(name)
            logger.handlers = []
            logger.propagate = True
        # The request lines replace the access log.
        access = logging.getLogger("uvicorn.access")
        access.handlers = []
        access.propagate = False
        sys.excepthook = self._uncaught
        threading.excepthook = lambda args: self._uncaught(
            args.exc_type, args.exc_value, args.exc_traceback
        )

    def _uncaught(
        self,
        kind: type[BaseException],
        error: BaseException | None,
        trace: TracebackType | None,
    ) -> None:
        self.error("error.uncaught", {"error": (error or kind()).with_traceback(trace)})


class TraceMiddleware:
    """Give each request its trace, and write one line for it. Plain ASGI."""

    def __init__(self, app: App) -> None:
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        """Run the request with the trace and the detail flag of Trebi."""
        if scope["type"] not in ("http", "websocket"):
            await self.app(scope, receive, send)
            return
        headers = dict(scope["headers"])
        token = _REQUEST.set(
            (
                headers.get(b"x-trebi-trace", b"").decode("latin-1"),
                headers.get(b"x-trebi-detail") == b"1",
            )
        )
        start = time.monotonic()
        status = 500

        async def answer(message: Message) -> None:
            nonlocal status
            if message["type"] == "http.response.start":
                status = message["status"]
            await send(message)

        fault: BaseException | None = None
        try:
            await self.app(scope, receive, answer)
        except Exception as error:
            fault, status = error, 500
            # The server logs it again. The handler drops that record.
            setattr(error, "trebi_logged", True)  # noqa: B010
            raise
        finally:
            if scope["type"] == "http":
                self._line(scope, status, time.monotonic() - start, fault)
            _REQUEST.reset(token)

    def _line(self, scope: Scope, status: int, seconds: float, fault: BaseException | None) -> None:
        route = getattr(scope.get("route"), "path", None)
        fields: dict[str, object] = {
            "method": scope["method"],
            "route": _BASE.sub("", route or _ID.sub("/:id", scope["path"])),
            "status": status,
            "ms": round(seconds * 1000),
        }
        if fault is not None:
            fields["error"] = fault
        log = Log.get()
        (log.error if status >= 500 else log.info)("request", fields)


class _Handler(logging.Handler):
    """Write each record of the loggers of Python in the form of the log."""

    def __init__(self, log: Log) -> None:
        super().__init__()
        self.log = log

    def emit(self, record: logging.LogRecord) -> None:
        error = record.exc_info[1] if record.exc_info else None
        if getattr(error, "trebi_logged", False):
            return
        fields: dict[str, object] = {"logger": record.name, "msg": record.getMessage()}
        if error is not None:
            fields["error"] = error
        if record.levelno >= logging.ERROR:
            self.log.error("log.record", fields)
        elif record.levelno >= logging.WARNING:
            self.log.warn("log.record", fields)
        else:
            self.log.info("log.record", fields)


def _hide(value: object) -> object:
    """Hide each value whose key looks like a secret."""
    if isinstance(value, Mapping):
        return {
            str(k): "‹hidden›" if _SECRET.search(str(k)) else _hide(v) for k, v in value.items()
        }
    if isinstance(value, list | tuple):
        return [_hide(item) for item in value]
    return value
