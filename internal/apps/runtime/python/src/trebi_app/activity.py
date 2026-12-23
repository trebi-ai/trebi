"""The activity of the app: the lines that Trebi shows to a person."""

import json
import sys
from typing import TextIO


class Activity:
    """Write the activity lines of the app."""

    def __init__(self, out: TextIO = sys.stdout) -> None:
        self.out = out

    def note(self, text: str) -> None:
        """Write one line for the activity of the app. It is at most 200 characters."""
        self.out.write(json.dumps({"activity": text[:200]}) + "\n")
        self.out.flush()
