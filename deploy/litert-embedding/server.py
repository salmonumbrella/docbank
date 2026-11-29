"""Bounded local Docbank v2 image embedding bridge."""

import argparse
import hashlib
import hmac
import importlib.metadata
import ipaddress
import json
import math
import os
import re
import socket
import socketserver
import threading
import tomllib
from email import policy
from email.parser import BytesParser
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
PIN = json.loads((HERE / "pin.json").read_text())
ORDERS = {
    "root": (
        "contract_version",
        "descriptor_fingerprint",
        "policy_fingerprint",
        "authorization",
        "inputs",
        "request_checksum",
    ),
    "auth": (
        "provider_id",
        "descriptor_fingerprint",
        "policy_fingerprint",
        "max_batch_items",
        "max_input_bytes",
        "max_response_bytes",
        "disclose_filename",
    ),
    "input": (
        "index",
        "key",
        "role",
        "kind",
        "byte_length",
        "sha256",
        "text",
        "upload",
        "file_part",
        "file_index",
    ),
    "upload": (
        "filename",
        "media_family",
        "media_type",
        "byte_length",
        "sha256",
        "capability_record_checksum",
        "provider_metadata_checksum",
        "input_kind",
    ),
}
HEX = re.compile(r"[0-9a-f]{64}\Z")
KEY = re.compile(r"[A-Za-z0-9._-]{1,128}\Z")


class Reject(Exception):
    def __init__(self, status=400):
        self.status = status


def pairs(items):
    result = {}
    for key, value in items:
        if key in result:
            raise Reject()
        result[key] = value
    return result


def ordered(obj, kind, required):
    if (
        not isinstance(obj, dict)
        or not set(required) <= obj.keys()
        or not set(obj) <= set(ORDERS[kind])
    ):
        raise Reject()
    if list(obj) != [name for name in ORDERS[kind] if name in obj]:
        raise Reject()


def canonical(obj):
    return json.dumps(
        obj, ensure_ascii=False, separators=(",", ":"), allow_nan=False
    ).encode("utf-8")


def digest(data):
    return hashlib.sha256(data).hexdigest()


def origin(raw):
    try:
        u = urlsplit(raw)
        addr = ipaddress.ip_address(u.hostname)
        if (
            u.scheme != "http"
            or not addr.is_loopback
            or getattr(addr, "ipv4_mapped", None)
            or "%" in u.netloc
            or u.username is not None
            or u.password is not None
            or u.path
            or u.query
            or u.fragment
            or "?" in raw
            or "#" in raw
            or not u.port
        ):
            raise ValueError()
        return str(addr), u.port
    except (ValueError, TypeError):
        raise ValueError(
            "endpoint must be a literal loopback HTTP origin with port"
        ) from None


def jpeg_size(data):
    if len(data) < 4 or data[:2] != b"\xff\xd8" or data[-2:] != b"\xff\xd9":
        raise Reject()
    i = 2
    while i < len(data) - 2:
        if data[i] != 0xFF:
            raise Reject()
        while i < len(data) and data[i] == 0xFF:
            i += 1
        if i >= len(data):
            raise Reject()
        marker = data[i]
        i += 1
        if marker == 0xDA:
            break
        if marker in (0xD8, 0xD9) or 0xD0 <= marker <= 0xD7 or marker == 1:
            raise Reject()
        if i + 2 > len(data):
            raise Reject()
        length = int.from_bytes(data[i : i + 2], "big")
        if length < 2 or i + length > len(data):
            raise Reject()
        if marker in (
            0xC0,
            0xC1,
            0xC2,
            0xC3,
            0xC5,
            0xC6,
            0xC7,
            0xC9,
            0xCA,
            0xCB,
            0xCD,
            0xCE,
            0xCF,
        ):
            if length < 8:
                raise Reject()
            height, width = (
                int.from_bytes(data[i + 3 : i + 5], "big"),
                int.from_bytes(data[i + 5 : i + 7], "big"),
            )
            if not (1 <= width <= 512 and 1 <= height <= 512):
                raise Reject()
            return
        i += length
    raise Reject()


def validate_manifest(raw, headers, files, cfg):
    try:
        if len(raw) > 65536:
            raise Reject(413)
        m = json.loads(
            raw.decode("utf-8"),
            object_pairs_hook=pairs,
            parse_constant=lambda _: (_ for _ in ()).throw(Reject()),
        )
        ordered(m, "root", ORDERS["root"])
        a = m["authorization"]
        ordered(a, "auth", ORDERS["auth"])
        if not isinstance(m["inputs"], list) or len(m["inputs"]) != 1:
            raise Reject()
        item = m["inputs"][0]
        ordered(item, "input", ORDERS["input"][:6])
        if canonical(m) != raw:
            raise Reject()
        checksum = m["request_checksum"]
        identity = dict(m)
        del identity["request_checksum"]
        if (
            not isinstance(checksum, str)
            or not HEX.fullmatch(checksum)
            or digest(canonical(identity)) != checksum
            or headers.get("Idempotency-Key") != checksum
            or headers.get("Docbank-Request-Checksum") != checksum
        ):
            raise Reject()
        if (
            m["contract_version"] != "docbank-embedding/v2"
            or m["descriptor_fingerprint"] != cfg["descriptor_fingerprint"]
            or a["provider_id"] != cfg["descriptor_id"]
            or a["descriptor_fingerprint"] != m["descriptor_fingerprint"]
            or a["policy_fingerprint"] != m["policy_fingerprint"]
        ):
            raise Reject(403)
        if not all(
            isinstance(m[x], str) and HEX.fullmatch(m[x])
            for x in ("descriptor_fingerprint", "policy_fingerprint")
        ):
            raise Reject()
        if type(a["disclose_filename"]) is not bool or any(
            type(a[x]) is not int or a[x] < 1
            for x in ("max_batch_items", "max_input_bytes", "max_response_bytes")
        ):
            raise Reject()
        if (
            type(item["index"]) is not int
            or item["index"] != 0
            or not isinstance(item["key"], str)
            or not KEY.fullmatch(item["key"])
            or type(item["byte_length"]) is not int
            or item["byte_length"] < 1
            or not isinstance(item["sha256"], str)
            or not HEX.fullmatch(item["sha256"])
        ):
            raise Reject()
        if len(item["key"].encode()) + 4 * 768 > min(
            a["max_response_bytes"], cfg["max_response_bytes"]
        ):
            raise Reject(413)
        if item["role"] == "query" and item["kind"] == "query_text":
            if (
                set(item) != set(ORDERS["input"][:7])
                or files
                or not isinstance(item["text"], str)
            ):
                raise Reject()
            payload = item["text"].encode("utf-8")
            # 8,192 four-byte query runes plus the validated 4 KiB template.
            if len(payload) > 36 * 1024:
                raise Reject(413)
            content = item["text"]
        elif item["role"] == "document" and item["kind"] == "image":
            if (
                set(item) != set(ORDERS["input"][:6] + ORDERS["input"][7:])
                or len(files) != 1
                or item["file_part"] != "file"
                or type(item["file_index"]) is not int
                or item["file_index"] != 0
            ):
                raise Reject()
            upload = item["upload"]
            ordered(upload, "upload", ORDERS["upload"])
            if (
                upload["filename"] != ""
                or upload["media_family"] != "image"
                or upload["media_type"] != "image/jpeg"
                or upload["input_kind"] != "derived_upload"
                or (
                    type(upload["byte_length"]) is not int
                    or upload["byte_length"] != item["byte_length"]
                )
                or upload["sha256"] != item["sha256"]
                or not all(
                    isinstance(upload[x], str) and HEX.fullmatch(upload[x])
                    for x in (
                        "capability_record_checksum",
                        "provider_metadata_checksum",
                    )
                )
            ):
                raise Reject()
            payload = files[0]
            if len(payload) > 2097152:
                raise Reject(413)
            jpeg_size(payload)
            content = payload
        else:
            raise Reject()
        if (
            len(payload) != item["byte_length"]
            or len(payload) > min(a["max_input_bytes"], cfg["max_input_bytes"])
            or digest(payload) != item["sha256"]
        ):
            raise Reject()
        return m, item, content
    except (ValueError, TypeError, KeyError, UnicodeError, RecursionError):
        raise Reject() from None


def vector(values):
    values = [float(value) for value in values]
    if (
        len(values) != 768
        or any(not math.isfinite(x) for x in values)
        or abs(math.sqrt(sum(x * x for x in values)) - 1) > 0.0001
    ):
        raise ValueError("invalid embedding")
    return values


def parts(body, content_type):
    if not content_type or "\r" in content_type or "\n" in content_type:
        raise Reject()
    message = BytesParser(policy=policy.default).parsebytes(
        b"Content-Type: "
        + content_type.encode("ascii")
        + b"\r\nMIME-Version: 1.0\r\n\r\n"
        + body
    )
    if (
        message.defects
        or message.get_content_type() != "multipart/form-data"
        or not message.is_multipart()
    ):
        raise Reject()
    boundary = message.get_boundary()
    if (
        not boundary
        or not body.startswith(("--" + boundary + "\r\n").encode())
        or not body.endswith(("--" + boundary + "--\r\n").encode())
    ):
        raise Reject()
    result = list(message.iter_parts())
    if len(result) not in (1, 2) or any(
        part.defects
        or part.is_multipart()
        or part.get("Content-Transfer-Encoding") is not None
        for part in result
    ):
        raise Reject()
    for part in result:
        if (
            len(part.items()) != 2
            or len(part.get_all("Content-Disposition", [])) != 1
            or len(part.get_all("Content-Type", [])) != 1
        ):
            raise Reject()
    first = result[0]
    if (
        first.get_content_disposition() != "form-data"
        or first.get_param("name", header="content-disposition") != "manifest"
        or first.get_filename() is not None
        or len(first.get_params(header="content-disposition")) != 2
        or first.get_content_type() != "application/vnd.docbank.embedding-manifest+json"
        or first.get_param("version") != "2"
        or len(first.get_params()) != 2
    ):
        raise Reject()
    files = []
    if len(result) == 2:
        part = result[1]
        if (
            part.get_content_disposition() != "form-data"
            or part.get_param("name", header="content-disposition") != "file"
            or part.get_filename() != ""
            or len(part.get_params(header="content-disposition")) != 3
            or part.get("Content-Type") != "image/jpeg"
        ):
            raise Reject()
        files.append(part.get_payload(decode=True))
    return first.get_payload(decode=True), files


class LoopbackServer(socketserver.ThreadingMixIn, HTTPServer):
    # Bound idle peers and wait for all handlers before the engine is closed.
    daemon_threads = False
    block_on_close = True

    def __init__(self, *args, **kwargs):
        self.slots = threading.BoundedSemaphore(4)
        self.inference_lock = threading.Lock()
        super().__init__(*args, **kwargs)

    def process_request(self, request, client_address):
        if not self.slots.acquire(blocking=False):
            self.shutdown_request(request)
            return
        try:
            super().process_request(request, client_address)
        except BaseException:
            self.slots.release()
            raise

    def process_request_thread(self, request, client_address):
        try:
            super().process_request_thread(request, client_address)
        finally:
            self.slots.release()

    def server_bind(self):
        # HTTPServer.server_bind performs reverse DNS, which is unnecessary offline.
        socketserver.TCPServer.server_bind(self)
        self.server_name, self.server_port = self.server_address[:2]


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def setup(self):
        super().setup()
        self.connection.settimeout(30)

    def fail(self, status):
        self.send_response(status)
        self.send_header("Content-Length", "0")
        self.send_header("Connection", "close")
        self.end_headers()
        self.close_connection = True

    def do_POST(self):
        try:
            if self.path != "/docbank-embedding/v2/embeddings":
                raise Reject(404)
            if len(
                self.headers.get_all("Authorization", [])
            ) != 1 or not hmac.compare_digest(
                self.headers.get("Authorization", "").encode("utf-8"),
                ("Bearer " + self.server.token).encode("utf-8"),
            ):
                raise Reject(401)
            if (
                self.headers.get_all("Transfer-Encoding", [])
                or len(self.headers.get_all("Content-Length", [])) != 1
            ):
                raise Reject()
            length_text = self.headers["Content-Length"]
            if (
                not length_text.isascii()
                or not length_text.isdecimal()
                or len(length_text) > 10
            ):
                raise Reject()
            length = int(length_text)
            if length > min(3145728, self.server.cfg["max_request_bytes"]):
                raise Reject(413)
            for name in ("Content-Type", "Idempotency-Key", "Docbank-Request-Checksum"):
                if len(self.headers.get_all(name, [])) != 1:
                    raise Reject()
            body = self.rfile.read(length)
            if len(body) != length:
                raise Reject()
            manifest, files = parts(body, self.headers["Content-Type"])
            m, item, content = validate_manifest(
                manifest, self.headers, files, self.server.cfg
            )
            try:
                with self.server.inference_lock:
                    values = vector(self.server.engine.embed(content))
            except Exception:  # noqa: BLE001 - Fail closed without logging request data.
                self.fail(500)
                return
            result = {
                "contract_version": m["contract_version"],
                "descriptor_fingerprint": m["descriptor_fingerprint"],
                "policy_fingerprint": m["policy_fingerprint"],
                "request_checksum": m["request_checksum"],
                "vectors": [{"key": item["key"], "index": 0, "values": values}],
            }
            data = canonical(result)
            if len(data) > min(65536, self.server.cfg["max_response_bytes"]):
                raise Reject(413)
            self.send_response(200)
            self.send_header(
                "Content-Type",
                "application/vnd.docbank.embedding-result+json;version=2",
            )
            self.send_header("Content-Length", str(len(data)))
            self.send_header("Connection", "close")
            self.close_connection = True
            self.end_headers()
            self.wfile.write(data)
        except Reject as exc:
            self.fail(exc.status)
        except (TimeoutError, ValueError, UnicodeError):
            self.fail(400)
        except Exception:  # noqa: BLE001 - Fail closed without logging request data.
            self.fail(500)


class Engine:
    def __init__(self, model, state):
        import litert_lm as lm

        self.lm = lm
        self.options = lm.EmbeddingOptions(
            normalize=True, output_size=768, vision_tokens_per_image=70
        )
        self.owner = lm.EmbeddingEngine(
            model_path=str(model),
            backend=lm.Backend.CPU(thread_count=2),
            vision_backend=lm.Backend.CPU(thread_count=2),
            vision_tokens_per_image=70,
            cache_dir=str(state),
        )
        self.engine = self.owner.__enter__()

    def embed(self, content):
        if isinstance(content, bytes):
            content = self.lm.Content.ImageBytes(content)
        return self.engine.compute_embedding(content, self.options).embedding

    def close(self):
        self.owner.__exit__(None, None, None)


def load_config(path, name):
    with open(path, "rb") as f:
        config = tomllib.load(f)
    profile = config["embedding_profiles"][name]
    runtime = profile["runtime"]
    host, port = origin(runtime["endpoint"])
    network = ipaddress.ip_network(host + ("/32" if ":" not in host else "/128"))
    if (
        profile["input_kind"] != "image"
        or profile["dimensions"] != 768
        or profile["trust_boundary"] != "local_process"
        or runtime["adapter_contract"] != "docbank-standard-embedding-bridge/v2"
        or runtime["model_revision"] != PIN["revision"]
        or runtime["proxy_mode"] != "disabled"
        or runtime["allowed_cidrs"] != [str(network)]
        or runtime.get("spki_sha256", [])
    ):
        raise ValueError("profile does not match the local pinned image bridge")
    if not HEX.fullmatch(profile["descriptor_fingerprint"]) or not KEY.fullmatch(
        profile["descriptor_id"]
    ):
        raise ValueError("invalid profile identity")
    binding = profile["credential_binding"]
    if not binding.startswith("credential:"):
        raise ValueError("named credential required")
    token = os.environ.get(
        config["credential_bindings"][binding.removeprefix("credential:")][
            "environment_variable"
        ],
        "",
    )
    if (
        not token
        or len(token) > 65536
        or any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in token)
    ):
        raise ValueError("missing or invalid bearer token")
    cfg = {
        key: profile[key]
        for key in (
            "descriptor_id",
            "descriptor_fingerprint",
            "max_input_bytes",
            "max_response_bytes",
        )
    }
    cfg["max_request_bytes"] = runtime["max_request_bytes"]
    if profile["max_batch_items"] != 1 or any(
        type(cfg[k]) is not int or cfg[k] < 1
        for k in ("max_input_bytes", "max_response_bytes", "max_request_bytes")
    ):
        raise ValueError("invalid profile limits")
    return host, port, token, cfg


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", required=True)
    parser.add_argument("--profile", required=True)
    parser.add_argument("--model", required=True)
    parser.add_argument("--state-dir", required=True)
    args = parser.parse_args()
    host, port, token, cfg = load_config(args.config, args.profile)
    model = Path(args.model)
    if model.stat().st_size != PIN["size"]:
        raise ValueError("model size mismatch")
    hasher = hashlib.sha256()
    with model.open("rb") as f:
        for block in iter(lambda: f.read(1024 * 1024), b""):
            hasher.update(block)
    if (
        hasher.hexdigest() != PIN["sha256"]
        or importlib.metadata.version("litert-lm-api") != PIN["runtime"]
    ):
        raise ValueError("model or runtime pin mismatch")
    state = Path(args.state_dir)
    state.mkdir(mode=0o700, parents=True, exist_ok=True)
    if state.stat().st_mode & 0o077:
        raise ValueError("state directory must be private")
    engine = Engine(model, state)
    try:
        vector(engine.embed("synthetic startup check"))

        class Server(LoopbackServer):
            address_family = socket.AF_INET6 if ":" in host else socket.AF_INET

        with Server((host, port), Handler) as server:
            server.token, server.cfg, server.engine = token, cfg, engine
            print("ready", flush=True)
            server.serve_forever()
    finally:
        engine.close()


if __name__ == "__main__":
    main()
