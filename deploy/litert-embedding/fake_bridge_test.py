"""Model-free sidecar process for the Go wire conformance test."""
import json
import sys

import server


class Fake:
    def embed(self, value):
        if isinstance(value, str):
            if value != "task: search result | query: synthetic query":
                raise ValueError("unexpected query")
        elif not value.startswith(b"\xff\xd8"):
            raise ValueError("unexpected image")
        return [1.0] + [0.0] * 767

with server.LoopbackServer(("127.0.0.1", 0), server.Handler) as http:
    print(http.server_address[1], flush=True)
    http.cfg = json.loads(sys.stdin.readline())
    http.token = "synthetic-token"
    http.engine = Fake()
    http.serve_forever()
