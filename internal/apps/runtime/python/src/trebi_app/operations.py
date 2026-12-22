"""The list of operations of a service, from the OpenAPI that FastAPI makes."""

import re
from collections.abc import Mapping
from typing import Literal, cast

Effect = Literal["read", "write", "destructive"]

_METHODS = ("get", "put", "post", "delete", "patch")
_KEYS = ("operationId", "summary", "description", "x-trebi-effect")
_JSON = "application/json"
# FastAPI routes hold the base of the app, and api.json must not.
_BASE = re.compile(r"^/apps/[^/]+")


def operation(effect: Effect | None = None, hidden: str | None = None) -> dict[str, object]:
    """Make the openapi_extra of a route.

    hidden says why the route is not for the AI.
    """
    extra: dict[str, object] = {}
    if effect is not None:
        extra["x-trebi-effect"] = effect
    if hidden is not None:
        extra["x-trebi-hidden"] = hidden
    return extra


def operations_doc(openapi: Mapping[str, object]) -> dict[str, object]:
    """Make the subset of api.json from the full OpenAPI of FastAPI."""
    components = _map(_map(openapi.get("components")).get("schemas"))
    paths: dict[str, object] = {}
    for path, item in _map(openapi.get("paths")).items():
        methods = {
            method: _operation(_map(op), components)
            for method, op in _map(item).items()
            if method in _METHODS and "x-trebi-hidden" not in _map(op)
        }
        if methods:
            paths[_BASE.sub("", path)] = methods
    return {"openapi": "3.1.0", "paths": paths}


def _operation(op: Mapping[str, object], components: Mapping[str, object]) -> dict[str, object]:
    out: dict[str, object] = {key: op[key] for key in _KEYS if key in op}
    parameters = [
        {
            key: _inline(value, components, ())
            for key, value in _map(parameter).items()
            if key in ("name", "in", "required", "schema", "description")
        }
        for parameter in cast("list[object]", op.get("parameters", []))
        if _map(parameter).get("in") in ("path", "query")
    ]
    if parameters:
        out["parameters"] = parameters
    body = _schema(op.get("requestBody"))
    if body is not None:
        out["requestBody"] = {
            "required": True,
            "content": {_JSON: {"schema": _inline(body, components, ())}},
        }
    for status, response in _map(op.get("responses")).items():
        schema = _schema(response)
        if status.startswith("2") and schema is not None:
            content = {_JSON: {"schema": _inline(schema, components, ())}}
            out["responses"] = {"200": {"description": "OK", "content": content}}
            break
    return out


def _schema(message: object) -> object:
    return _map(_map(_map(message).get("content")).get(_JSON)).get("schema")


def _map(value: object) -> Mapping[str, object]:
    return cast("Mapping[str, object]", value) if isinstance(value, Mapping) else {}


def _inline(value: object, components: Mapping[str, object], seen: tuple[str, ...]) -> object:
    """Put each referenced schema in place. A schema that holds itself ends as any value."""
    if isinstance(value, list):
        return [_inline(item, components, seen) for item in cast("list[object]", value)]
    if not isinstance(value, Mapping):
        return value
    node = cast("Mapping[str, object]", value)
    ref = node.get("$ref")
    if isinstance(ref, str):
        name = ref.rsplit("/", 1)[-1]
        rest = {key: item for key, item in node.items() if key != "$ref"}
        target = {} if name in seen else _map(components.get(name))
        return _inline({**target, **rest}, components, (*seen, name))
    return {key: _inline(item, components, seen) for key, item in node.items()}
