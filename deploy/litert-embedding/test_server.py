import hashlib
import http.client
import json
import socket
import threading
import unittest
from pathlib import Path

import server


class Fake:
    def __init__(self):
        self.calls = []

    def embed(self, value):
        self.calls.append(value)
        return [1.0] + [0.0] * 767


class ProtocolTest(unittest.TestCase):
    def setUp(self):
        self.engine = Fake()
        self.http = server.LoopbackServer(("127.0.0.1", 0), server.Handler)
        self.http.token = "synthetic-token"
        self.http.cfg = {
            "descriptor_id": "synthetic.model",
            "descriptor_fingerprint": "a" * 64,
            "max_input_bytes": 2097152,
            "max_response_bytes": 65536,
            "max_request_bytes": 3145728,
        }
        self.http.engine = self.engine
        self.thread = threading.Thread(target=self.http.serve_forever)
        self.thread.start()
        self.addCleanup(self.thread.join)
        self.addCleanup(self.http.server_close)
        self.addCleanup(self.http.shutdown)

    def request(
        self,
        text="task: search result | query: red apple",
        alter=None,
        token="synthetic-token",
    ):
        raw = text.encode()
        m = {
            "contract_version": "docbank-embedding/v2",
            "descriptor_fingerprint": "a" * 64,
            "policy_fingerprint": "b" * 64,
            "authorization": {
                "provider_id": "synthetic.model",
                "descriptor_fingerprint": "a" * 64,
                "policy_fingerprint": "b" * 64,
                "max_batch_items": 1,
                "max_input_bytes": 2097152,
                "max_response_bytes": 65536,
                "disclose_filename": False,
            },
            "inputs": [
                {
                    "index": 0,
                    "key": "q",
                    "role": "query",
                    "kind": "query_text",
                    "byte_length": len(raw),
                    "sha256": hashlib.sha256(raw).hexdigest(),
                    "text": text,
                }
            ],
        }
        if alter:
            alter(m)
        checksum = server.digest(server.canonical(m))
        m["request_checksum"] = checksum
        manifest = server.canonical(m)
        body = (
            b'--abc\r\nContent-Disposition: form-data; name="manifest"\r\nContent-Type: application/vnd.docbank.embedding-manifest+json;version=2\r\n\r\n'
            + manifest
            + b"\r\n--abc--\r\n"
        )
        if token == "synthetic-token" and alter is None:
            parsed, files = server.parts(body, "multipart/form-data; boundary=abc")
            server.validate_manifest(
                parsed,
                {"Idempotency-Key": checksum, "Docbank-Request-Checksum": checksum},
                files,
                self.http.cfg,
            )
        conn = http.client.HTTPConnection(*self.http.server_address, timeout=5)
        self.addCleanup(conn.close)
        conn.request(
            "POST",
            "/docbank-embedding/v2/embeddings",
            body,
            {
                "Content-Type": "multipart/form-data; boundary=abc",
                "Authorization": "Bearer " + token,
                "Idempotency-Key": checksum,
                "Docbank-Request-Checksum": checksum,
            },
        )
        response = conn.getresponse()
        data = response.read()
        conn.close()
        return response.status, data

    def test_query_is_verbatim(self):
        status, data = self.request()
        self.assertEqual(status, 200)
        self.assertEqual(self.engine.calls, ["task: search result | query: red apple"])
        self.assertEqual(len(json.loads(data)["vectors"][0]["values"]), 768)

    def test_rendered_unicode_query_budget(self):
        query = "task: search result | query: " + "猫" * 8192
        status, _ = self.request(text=query, alter=lambda _: None)
        self.assertEqual(status, 200)
        self.assertEqual(self.engine.calls, [query])
        limit = "x" * 4096 + "😀" * 8192
        status, _ = self.request(text=limit, alter=lambda _: None)
        self.assertEqual(status, 200)
        self.assertEqual(self.engine.calls, [query, limit])
        status, _ = self.request(text="x" * (36 * 1024 + 1), alter=lambda _: None)
        self.assertEqual(status, 413)
        self.assertEqual(self.engine.calls, [query, limit])

    def test_idle_peer_does_not_block_valid_request(self):
        idle = socket.create_connection(self.http.server_address, timeout=5)
        self.addCleanup(idle.close)
        idle.sendall(b"P")
        status, _ = self.request()
        self.assertEqual(status, 200)

    def test_inference_is_serial_and_close_waits(self):
        entered = threading.Event()
        release = threading.Event()
        second = threading.Event()
        accepted = threading.Event()
        calls = []
        original_process = self.http.process_request
        connections = []

        def process(request, address):
            original_process(request, address)
            connections.append(request)
            if len(connections) == 2:
                accepted.set()

        self.http.process_request = process

        def embed(value):
            calls.append(value)
            if len(calls) == 1:
                entered.set()
                if not release.wait(5):
                    raise TimeoutError()
            else:
                second.set()
            return [1.0] + [0.0] * 767

        self.engine.embed = embed
        results = []
        first = threading.Thread(target=lambda: results.append(self.request()[0]))
        other = threading.Thread(target=lambda: results.append(self.request()[0]))
        first.start()
        self.assertTrue(entered.wait(5))
        other.start()
        self.assertTrue(accepted.wait(5))
        self.assertFalse(second.wait(0.2))
        self.http.shutdown()
        closed = threading.Event()
        closer = threading.Thread(target=lambda: (self.http.server_close(), closed.set()))
        closer.start()
        try:
            self.assertFalse(closed.wait(0.2))
        finally:
            release.set()
            first.join(5)
            other.join(5)
            closer.join(5)
        self.assertTrue(closed.is_set())
        self.assertTrue(second.is_set())
        self.assertEqual(sorted(results), [200, 200])

    def test_denied_without_inference(self):
        for alter, token, expected in (
            (None, "wrong", 401),
            (
                lambda m: m["authorization"].update(provider_id="other"),
                "synthetic-token",
                403,
            ),
            (lambda m: m["inputs"][0].update(byte_length=999), "synthetic-token", 400),
            (
                lambda m: m["authorization"].update(max_response_bytes=1),
                "synthetic-token",
                413,
            ),
            (lambda m: m["inputs"].append(m["inputs"][0]), "synthetic-token", 400),
            (lambda m: m["inputs"][0].update(role="document"), "synthetic-token", 400),
            (lambda m: m["inputs"][0].update(sha256="c" * 64), "synthetic-token", 400),
        ):
            status, data = self.request(alter=alter, token=token)
            self.assertEqual(status, expected)
            self.assertEqual(data, b"")
        self.assertEqual(self.engine.calls, [])

    def test_canonical_and_shape_rejections(self):
        a = {
            "provider_id": "synthetic.model",
            "descriptor_fingerprint": "a" * 64,
            "policy_fingerprint": "b" * 64,
            "max_batch_items": 1,
            "max_input_bytes": 100,
            "max_response_bytes": 65536,
            "disclose_filename": False,
        }
        item = {
            "index": 0,
            "key": "q",
            "role": "query",
            "kind": "query_text",
            "byte_length": 1,
            "sha256": server.digest(b"x"),
            "text": "x",
        }
        m = {
            "contract_version": "docbank-embedding/v2",
            "descriptor_fingerprint": "a" * 64,
            "policy_fingerprint": "b" * 64,
            "authorization": a,
            "inputs": [item],
        }
        checksum = server.digest(server.canonical(m))
        m["request_checksum"] = checksum
        headers = {"Idempotency-Key": checksum, "Docbank-Request-Checksum": checksum}
        valid = server.canonical(m)
        self.assertEqual(
            server.validate_manifest(valid, headers, [], self.http.cfg)[2], "x"
        )
        for raw in (
            b" " + valid,
            valid + b"x",
            valid.replace(b'"index":0', b'"index":0,"index":0'),
            valid.replace(b'"kind":"query_text"', b'"kind":"query_text","path":"x"'),
        ):
            with self.assertRaises(server.Reject):
                server.validate_manifest(raw, headers, [], self.http.cfg)
        with self.assertRaises(server.Reject):
            server.validate_manifest(
                valid, {**headers, "Idempotency-Key": "0" * 64}, [], self.http.cfg
            )
        with self.assertRaises(server.Reject):
            server.validate_manifest(valid, headers, [b"unexpected"], self.http.cfg)
        self.assertEqual(self.engine.calls, [])

    def test_jpeg_bounds(self):
        def jpeg(width, height):
            return (
                b"\xff\xd8\xff\xc0\x00\x08\x08"
                + height.to_bytes(2, "big")
                + width.to_bytes(2, "big")
                + b"\x01\xff\xd9"
            )

        server.jpeg_size(jpeg(512, 512))
        for data in (b"not a jpeg", jpeg(513, 1), jpeg(1, 0), jpeg(1, 1)[:-2]):
            with self.assertRaises(server.Reject):
                server.jpeg_size(data)

    def test_invalid_engine_result_is_500(self):
        self.engine.embed = lambda _: [float("nan")] * 768
        status, data = self.request()
        self.assertEqual(status, 500)
        self.assertEqual(data, b"")

    def test_exact_authorized_vector_budget(self):
        status, data = self.request(
            alter=lambda m: m["authorization"].update(max_response_bytes=3073)
        )
        self.assertEqual(status, 200)
        self.assertEqual(len(json.loads(data)["vectors"][0]["values"]), 768)

    def test_vectors_and_origins_fail_closed(self):
        for v in ([0.0] * 768, [float("nan")] * 768, [1.0]):
            with self.assertRaises(ValueError):
                server.vector(v)
        for value in (
            "http://localhost:1",
            "http://127.0.0.1:0",
            "http://127.0.0.1:1/",
            "https://127.0.0.1:1",
        ):
            with self.assertRaises(ValueError):
                server.origin(value)

    def test_schema_checksum_vectors(self):
        path = (
            Path(__file__).resolve().parents[2]
            / "document/embeddingbridge/embedding-request-v2.schema.json"
        )
        vectors = json.loads(path.read_text())["x-docbank-canonicalization"][
            "checksum_vectors"
        ]
        for case in vectors:
            self.assertEqual(
                server.digest(case["canonical_manifest"].encode()), case["sha256"]
            )
            self.assertEqual(
                server.canonical(json.loads(case["canonical_manifest"])),
                case["canonical_manifest"].encode(),
            )


if __name__ == "__main__":
    unittest.main()
