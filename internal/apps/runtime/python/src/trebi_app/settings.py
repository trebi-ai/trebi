"""The settings of the app: the values that Trebi gives, read one time."""

from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path
from typing import Self


@dataclass(frozen=True)
class Settings:
    """The values that Trebi gives to the app."""

    data_dir: Path
    db_path: Path
    base: str
    port: int
    check: bool
    app_url: str
    app_id: str

    @classmethod
    def from_env(cls, env: Mapping[str, str]) -> Self:
        """Read the settings from the variables of Trebi and from PORT."""
        return cls(
            data_dir=Path(env.get("TREBI_APP_DATA", "")),
            db_path=Path(env.get("TREBI_APP_DB", "")),
            base=env.get("TREBI_APP_BASE", ""),
            port=int(env.get("PORT", "0")),
            check=env.get("TREBI_APP_CHECK", "") == "1",
            app_url=env.get("TREBI_APP_URL", ""),
            app_id=env.get("TREBI_APP_ID", ""),
        )
