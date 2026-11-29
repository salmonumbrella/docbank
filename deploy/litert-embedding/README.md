# Local photo embedding bridge

This sidecar lets Docbank index photo previews and embed Photos search queries
on the same machine, with no hosted provider. It runs the pinned EmbeddingGemma
2 Text Vision 440M model on CPU and answers Docbank's v2 image bridge
(`/docbank-embedding/v2/embeddings`) on a loopback port. It has been tested
only on macOS arm64 CPU.

What this pinned example delivers is offline indexing: photo previews are
embedded and stored without leaving the machine. Meaning search does not rank
by those vectors yet. It stays on metadata fallback (`similarity_floor_unset`)
until maintainers qualify a `min_query_similarity` floor for this model and
runtime. The procedure ships no default floor and no score viewer, so it does
not give you a way to calibrate a floor on your own photos.

## Pinned artifacts

| Artifact | Pin | License |
| --- | --- | --- |
| Model | `litert-community/embeddinggemma-2-text-vision-440m-litert-lm@538e6574db281b4fe17993a3212f10c73bd678c6`, file `embeddinggemma-2-text-vision-440m.litertlm`, 387710976 bytes, SHA-256 `92dcbea108899e5d6e30d919b0744f90d9967e80c67a4ab5503ac16d54f62eb0` | Apache-2.0 |
| Runtime | `litert-lm-api==0.20.0`, hash-locked in `requirements.lock` | Apache-2.0 |

`pin.json` holds the same values. Before listening, the server checks:

- the model's size and SHA-256;
- the installed runtime version;
- that the profile is an image bridge with `trust_boundary = "local_process"`,
  a literal loopback endpoint, exactly one matching host in `allowed_cidrs`,
  disabled proxy, and the pinned `model_revision`;
- that the bearer token is present.

It never downloads a model, and it refuses to start if any check fails.

## Install

Do this once, online. From this directory, with Python 3.13 and `uv` installed:

```sh
set -e
uv venv --python 3.13 .venv
uv pip install --python .venv/bin/python --require-hashes --no-deps -r requirements.lock
curl --proto '=https' -fL -o model.litertlm.partial 'https://huggingface.co/litert-community/embeddinggemma-2-text-vision-440m-litert-lm/resolve/538e6574db281b4fe17993a3212f10c73bd678c6/embeddinggemma-2-text-vision-440m.litertlm'
printf '%s  %s\n' 92dcbea108899e5d6e30d919b0744f90d9967e80c67a4ab5503ac16d54f62eb0 model.litertlm.partial | shasum -a 256 -c -
mv model.litertlm.partial model.litertlm
```

Everything after this step runs offline.

## Configure Docbank

1. Add the tables from `docbank-photos.toml` to the daemon's `config.toml`,
   keeping the rest of your configuration.
2. Choose a private random bearer token and export it as
   `DOCBANK_PHOTO_LOCAL_TOKEN` in the environment of both the daemon and the
   sidecar. Docbank sends it on every request, and the sidecar rejects requests
   without it.

Keep `max_batch_items = 1`; the sidecar refuses any other batch size.

The sample's `descriptor_fingerprint` matches the sample exactly. If you change
the endpoint, limits, timeouts, or model input, daemon startup fails with
`expected descriptor_fingerprint = "<value>"`. Copy that value into the profile
and restart the daemon.

## Start the sidecar offline

Pass the same configuration file the daemon reads, so both use one profile:

```sh
sandbox-exec -f offline.sb .venv/bin/python server.py --config /path/to/config.toml --profile images --model model.litertlm --state-dir runtime-cache
```

The server prints `ready` once it is listening. `offline.sb` allows inbound
connections on `localhost:30006` and denies all other network access.
`--state-dir` must be private to your user, and the server creates it with mode
`0700`.

Keep the sample endpoint `http://127.0.0.1:30006` unless that port is taken. To
use another port, change it in three places:

1. The inbound rule in `offline.sb`.
2. The profile's `endpoint`. If you also change the host, change
   `allowed_cidrs` to match it.
3. The profile's `descriptor_fingerprint`, set to the value the daemon prints
   at startup.

The sidecar handles one image or query per request. Queries arrive already
formatted by Docbank (`task: search result | query: …`, from the profile's
`model_input.query` template), and the sidecar embeds them without changes.

The model accepts at most 1,024 tokens, and the bridge never truncates. An
unusually long query can pass that limit once formatted, and the bridge then
returns an error instead of a vector. If that happens, shorten the query. The
bridge accepts formatted query text up to 36 KiB, which covers Docbank's
longest query plus the template. Docbank's own request limits still apply
separately.

## Index photos and grant consent

1. Start or restart the daemon with the new configuration.
2. Import photos: `docbank photos import <folder> / --json`. The import runs in
   the background and prints its `operation_id`.
3. Run `docbank jobs show <operation_id> --json` until its `state` is
   `completed` and it includes a receipt. `failed` or `cancelled` means the
   import stopped.
4. Wait for each photo's grid preview. The daemon builds these in the
   background, and no command is needed to start them. To check, call
   `POST /api/v1/photos/assets/query` with
   `{"query":{"mode":"lexical","text":""},"page_size":10}`, as described in
   [Browse photo assets over HTTP](../../docs/usage/photos.md#browse-photo-assets-over-http),
   with the daemon's `X-Api-Key` header
   ([HTTP API](../../docs/architecture/http-api.md#shape)).
   Each photo is ready when its `items[].previews.grid.state` is `ready`. If a
   photo is not on the first page, send the response's `next_cursor` back as
   `cursor` to read the next page.
   `failed` or `unsupported` means that photo will not be embedded. Do not use
   the plan's `rendition_ineligible_reason` as a readiness check, because this
   image-only profile leaves it empty even before the preview exists.
5. Preview the provider disclosure for a photo whose grid preview is ready:
   `docbank processing plan /<photo>.jpg --profile photos --json`.
6. Grant consent with the `fingerprint` from that latest plan:
   `docbank processing build /<photo>.jpg --profile photos --plan-fingerprint <fingerprint> --consent`.

If `build` returns `422` with `preview_missing`, that photo's grid preview is
not ready yet. Wait until step 4 shows `ready`, then run `processing plan` again
and build with the new fingerprint.

The reviewed build starts processing only the photo you selected, and its
receipt covers only that photo. Your consent applies to the `photos` profile
across this vault, so the daemon's background discovery queues the other
eligible photos on a later scan and sends their stripped previews to the
sidecar. Leave the daemon running while it indexes the remaining photos. If the sidecar
stops, the daemon keeps running. With the sample configuration, which has no
floor, Photos search keeps reporting `similarity_floor_unset`. Only once you
have set a floor does a stopped sidecar show `provider_unavailable` instead.

## Set a similarity floor

Meaning and Hybrid photo search rank by vector similarity only when the image
profile has a floor. If you already have a floor that was evaluated for this
pinned model and runtime, add it under the runtime table and restart the
daemon:

```toml
[embedding_profiles.images.runtime]
# Use only an already evaluated value; this file ships none.
min_query_similarity = <your evaluated value>
```

Changing the floor needs no reindexing and changes no fingerprint. Without a
floor, Meaning search returns metadata matches with `similarity_floor_unset`.
See [Image/text retrieval](../../docs/configuration.md#imagetext-retrieval).

This deployment recommends no floor. The frozen synthetic calibration in
`calibration.json` failed its separation rule on this model and runtime:

- For each answerable query, the run took its best-matching image's score.
  The lowest of those scores (0.697637) was only 0.009850 above the highest
  non-matching score (0.687787). The rule requires a gap of 0.03. Non-matching
  scores include every score for the 3 queries that have no matching drawing.
- All scores came from vectors the pinned model produced for synthetic
  drawings.
- The held-out queries were not scored, and no floor was selected.
- The run embedded 14 drawings in 6 classes and 15 queries: 12 with a matching
  drawing and 3 with none. It took 12.94 s on macOS arm64 CPU. This one small
  run is not a throughput measurement.

The calibration used drawings, not photographs. Unrelated photos may score
higher than these drawings did.

The calibration can be re-run to reproduce this pinned run. It cannot
evaluate a different model or runtime, because the server refuses anything
other than the pinned files.

The test reads the unmodified `docbank-photos.toml` and uses the bearer token
`synthetic-token`, so it needs its own throwaway sidecar on port 30006. Stop
any other sidecar on that port first. From the repository root, after
[installing](#install) into this directory:

```sh
state="$(mktemp -d)"
DOCBANK_PHOTO_LOCAL_TOKEN=synthetic-token sandbox-exec -f deploy/litert-embedding/offline.sb \
  deploy/litert-embedding/.venv/bin/python deploy/litert-embedding/server.py \
  --config deploy/litert-embedding/docbank-photos.toml --profile images \
  --model deploy/litert-embedding/model.litertlm --state-dir "$state/sidecar" &
sidecar=$!
```

Wait until the sidecar prints `ready`, then run the test and clean up:

```sh
DOCBANK_TEST_LITERT_CALIBRATE=1 go test -tags fts5 ./cmd/docbank -run '^TestLocalPhotoCalibration$' -v -count=1
kill -INT "$sidecar"; wait "$sidecar"; rm -rf "$state"
```

Never use `synthetic-token` for a real deployment.

## What has been verified

These results are from macOS arm64 CPU, using the pinned model and runtime:

- The sidecar served real image and query vectors to Docbank's bridge client.
- A synthetic daemon vault was exercised with both CGO and pure-Go SQLite.
- After consent, the offline workers stored image vectors.
- The shipped configuration reported `similarity_floor_unset`.
- Disposable test configurations with floors of `-1` and `1` reached Meaning
  and Hybrid ranking, the Hybrid metadata fallback, `consent_required`, and
  `provider_unavailable` after the sidecar stopped. Those floors check route
  wiring only. They are not recommended values and say nothing about search
  quality.

To reproduce the daemon scenario, run this from the repository root:

```sh
go test -tags fts5 ./cmd/docbank -run '^TestLocalPhotoSyntheticDaemon$' -v -count=1
```

Set these first:

| Variable | Value |
| --- | --- |
| `DOCBANK_TEST_LITERT_LIVE` | `1` |
| `DOCBANK_TEST_LITERT_OWN` | `1` |
| `DOCBANK_TEST_LITERT_PYTHON` | the virtual environment's Python |
| `DOCBANK_TEST_LITERT_MODEL` | the pinned model file |
| `DOCBANK_TEST_LITERT_GATE` | a load-gating executable |

Repeat the run with `CGO_ENABLED=0`. The test creates only synthetic data, and it
stops its daemon and sidecar when it finishes.

## Limits

- Tested only on macOS arm64 CPU. The `offline.sb` sandbox is macOS-specific.
- Inference runs on CPU, one request at a time. The sidecar accepts up to four
  connections. A connection fails if a single socket read or write waits 30
  seconds without any data moving. That limit is not a deadline for the whole
  request, and it does not cover the time spent on inference. The sidecar has no
  idle exit and no background CPU budget.
- The sidecar embeds images and search queries only. It does not embed document
  text, and its vectors are not shared with any text embedding profile.
