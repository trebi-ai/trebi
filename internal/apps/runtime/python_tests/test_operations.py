from trebi_app import operation, operations_doc


def test_operations_doc_inlines_refs_and_drops_hidden_routes() -> None:
    item = {"type": "object", "properties": {"next": {"$ref": "#/components/schemas/Item"}}}
    body = {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Item"}}}}
    openapi = {
        "openapi": "3.1.0",
        "paths": {
            "/apps/shop/api/items": {
                "post": {
                    "operationId": "add_item",
                    "summary": "Add",
                    "tags": ["x"],
                    "requestBody": body,
                    "responses": {"201": body, "422": body},
                    "parameters": [{"name": "h", "in": "header", "schema": {}}],
                    **operation("destructive"),
                },
                "get": {"operationId": "socket", **operation(hidden="a WebSocket")},
            },
        },
        "components": {"schemas": {"Item": item}},
    }
    want = {"type": "object", "properties": {"next": {}}}
    content = {"application/json": {"schema": want}}
    assert operations_doc(openapi) == {
        "openapi": "3.1.0",
        "paths": {
            "/api/items": {
                "post": {
                    "operationId": "add_item",
                    "summary": "Add",
                    "x-trebi-effect": "destructive",
                    "requestBody": {"required": True, "content": content},
                    "responses": {"200": {"description": "OK", "content": content}},
                }
            }
        },
    }
