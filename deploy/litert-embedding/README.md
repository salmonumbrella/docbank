# Local photo embedding bridge

This sidecar lets Docbank index photo previews and embed Photos search queries
on the same machine, with no hosted provider. It runs the pinned EmbeddingGemma
2 Text Vision 440M model on CPU and answers Docbank's v2 image bridge
(`/docbank-embedding/v2/embeddings`) on a loopback port. It has been qualified
on macOS arm64 only.

The sample configuration leaves `min_query_similarity` unset, so Meaning search
falls back to metadata until you set a floor you have evaluated yourself. See
[Set a similarity floor](#set-a-similarity-floor).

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
connections on `localhost:30006` and denies all other network access. If you
change the endpoint port, change the profile too. `--state-dir` must be private
to your user, and the server creates it with mode `0700`.

The sidecar handles one image or query per request. Queries arrive already
formatted by Docbank (`task: search result | query: …`, from the profile's
`model_input.query` template), and the sidecar embeds them without changes.

## Index photos and grant consent

1. Start or restart the daemon with the new configuration.
2. Import photos: `docbank photos import <folder> /`.
3. Preview the provider disclosure for one imported photo:
   `docbank processing plan /<photo>.jpg --profile photos --json`.
4. Grant consent with the plan's `fingerprint`:
   `docbank processing build /<photo>.jpg --profile photos --plan-fingerprint <fingerprint> --consent`.

After consent, the daemon's background workers send each eligible photo's
stripped preview to the sidecar and store the returned vectors. If the sidecar
stops, Photos search falls back to metadata with `provider_unavailable`, and the
daemon keeps running.

## Set a similarity floor

Meaning and Hybrid photo search rank by vector similarity only when the image
profile has a floor. To enable it, add a value under the runtime table and
restart the daemon:

```toml
[embedding_profiles.images.runtime]
# Choose from your own evaluation; this file ships no value.
min_query_similarity = <your evaluated value>
```

Changing the floor needs no reindexing and changes no fingerprint. Without a
floor, Meaning search returns metadata matches with `similarity_floor_unset`.
See [Image/text retrieval](../../docs/configuration.md#imagetext-retrieval).

This deployment recommends no floor. The frozen synthetic calibration in
`calibration.json` failed its separation rule on this model and runtime:

- The gap between the best matching score and the highest non-matching score
  was 0.009850, against a required 0.03.
- The held-out queries were not scored, and no floor was selected.

The calibration used drawings, not photographs. Unrelated photos may score
higher than these drawings did.

To re-run the calibration with this sidecar running, for example after a model
or runtime change, run from the repository root:

```sh
DOCBANK_TEST_LITERT_CALIBRATE=1 go test -tags fts5 ./cmd/docbank -run '^TestLocalPhotoCalibration$' -v -count=1
```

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

- Qualified only on macOS arm64 CPU. The `offline.sb` sandbox is macOS-specific.
- Inference runs on CPU, one request at a time. The sidecar has no idle exit and
  no background CPU budget.
- The sidecar embeds images and search queries only. It does not embed document
  text, and its vectors are not shared with any text embedding profile.
