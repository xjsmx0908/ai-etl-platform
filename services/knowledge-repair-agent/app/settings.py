import os
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import urlsplit


def _secret(name: str) -> str:
    path = os.getenv(f"{name}_FILE", "").strip()
    if path:
        try:
            value = Path(path).read_text(encoding="utf-8").strip()
        except OSError as exc:
            raise ValueError(f"Cannot read {name}_FILE") from exc
        if value:
            return value
    return os.getenv(name, "").strip()


def _url(name: str) -> str:
    value = os.getenv(name, "").strip().rstrip("/")
    parts = urlsplit(value)
    if (
        parts.scheme not in {"http", "https"}
        or not parts.hostname
        or parts.username is not None
        or parts.password is not None
        or parts.query
        or parts.fragment
    ):
        raise ValueError(f"{name} must be an HTTP(S) service URL")
    return value


def _integer(name: str, default: int, maximum: int) -> int:
    raw = os.getenv(name, "").strip()
    try:
        value = int(raw) if raw else default
    except ValueError:
        value = 0
    if not 1 <= value <= maximum:
        raise ValueError(f"{name} must be between 1 and {maximum}")
    return value


@dataclass(frozen=True)
class Settings:
    internal_token: str = field(repr=False)
    model: str
    model_url: str
    tool_url: str
    model_api_key: str = field(default="", repr=False)
    timeout_seconds: float = 75
    max_concurrent_runs: int = 2
    model_disable_thinking: bool = False

    @classmethod
    def from_env(cls) -> "Settings":
        token = _secret("KNOWLEDGE_REPAIR_TOKEN")
        model = os.getenv("KNOWLEDGE_REPAIR_MODEL", "").strip()
        if not token or not token.isascii() or any(char.isspace() for char in token):
            raise ValueError("KNOWLEDGE_REPAIR_TOKEN must be a nonempty ASCII token")
        if not model:
            raise ValueError("KNOWLEDGE_REPAIR_MODEL is required")
        disable_thinking = os.getenv("KNOWLEDGE_REPAIR_MODEL_DISABLE_THINKING", "false").strip().lower()
        if disable_thinking not in {"true", "false"}:
            raise ValueError("KNOWLEDGE_REPAIR_MODEL_DISABLE_THINKING must be true or false")
        model_url = _url("KNOWLEDGE_REPAIR_MODEL_BASE_URL")
        if not model_url.endswith("/chat/completions"):
            model_url += "/chat/completions"
        query_api_url = _url("KNOWLEDGE_REPAIR_QUERY_API_URL")
        return cls(
            internal_token=token,
            model=model,
            model_url=model_url,
            tool_url=query_api_url + "/internal/knowledge-repair/tool",
            model_api_key=_secret("KNOWLEDGE_REPAIR_MODEL_API_KEY"),
            timeout_seconds=_integer("KNOWLEDGE_REPAIR_TIMEOUT_SECONDS", 75, 180),
            max_concurrent_runs=_integer("KNOWLEDGE_REPAIR_MAX_CONCURRENT_RUNS", 2, 8),
            model_disable_thinking=disable_thinking == "true",
        )
