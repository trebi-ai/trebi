"""The logs of the service: one JSON object per line on the standard output."""

import json
import logging
import sys
from datetime import UTC, datetime
from typing import TextIO


class JsonFormatter(logging.Formatter):
    """Write each record of the log as one JSON object."""

    def format(self, record: logging.LogRecord) -> str:
        """Give the time, the level, the logger, and the message of the record."""
        time = datetime.fromtimestamp(record.created, UTC).isoformat(timespec="milliseconds")
        return json.dumps(
            {
                "time": time,
                "level": record.levelname,
                "logger": record.name,
                "message": record.getMessage(),
            }
        )


class LogSetup:
    """Put the JSON formatter on the root logger. The loggers of uvicorn use it too."""

    def __init__(self, out: TextIO = sys.stdout, level: int = logging.INFO) -> None:
        self.out = out
        self.level = level

    def install(self) -> None:
        """Replace the handlers of the root logger and of the loggers of uvicorn."""
        handler = logging.StreamHandler(self.out)
        handler.setFormatter(JsonFormatter())
        root = logging.getLogger()
        root.handlers = [handler]
        root.setLevel(self.level)
        for name in ("uvicorn", "uvicorn.error", "uvicorn.access"):
            logger = logging.getLogger(name)
            logger.handlers = []
            logger.propagate = True
