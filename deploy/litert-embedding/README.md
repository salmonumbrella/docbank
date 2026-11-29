# Local photo embedding bridge

This bridge runs the pinned EmbeddingGemma 2 Text Vision 440M model on macOS arm64 CPU. It accepts one Docbank v2 image or query request at a time. It reads the bearer token from the environment variable named in the Docbank profile; use a randomly generated secret and keep it private. The example listens on `127.0.0.1:30006` and requires consent through Docbank's normal processing flow.

The example intentionally leaves `min_query_similarity` unset. Meaning search therefore falls back until a deployment-specific threshold has been substantiated. A threshold measured on drawings does not establish photo retrieval quality.

From this directory, with Python 3.13 and uv installed, acquire the pinned artifacts online:

```sh
set -e
uv venv --python 3.13 .venv
uv pip install --python .venv/bin/python --require-hashes --no-deps -r requirements.lock
curl --proto '=https' -fL -o model.litertlm.partial 'https://huggingface.co/litert-community/embeddinggemma-2-text-vision-440m-litert-lm/resolve/538e6574db281b4fe17993a3212f10c73bd678c6/embeddinggemma-2-text-vision-440m.litertlm'
printf '%s  %s\n' 92dcbea108899e5d6e30d919b0744f90d9967e80c67a4ab5503ac16d54f62eb0 model.litertlm.partial | shasum -a 256 -c -
mv model.litertlm.partial model.litertlm
```

Copy `docbank-photos.toml` into the daemon's configuration, adapting the other existing configuration as needed. Set `DOCBANK_PHOTO_LOCAL_TOKEN` to the same secret in the daemon and sidecar environments. Then start the sidecar offline:

```sh
sandbox-exec -f offline.sb .venv/bin/python server.py --config docbank-photos.toml --profile images --model model.litertlm --state-dir runtime-cache
```

The sandbox profile permits inbound loopback on port 30006 and denies other network access. Change the profile if changing the configured endpoint. The server checks the model size and SHA-256, runtime version, profile and token before listening. It never downloads a model. Queries arrive already formatted by Docbank and are embedded verbatim.

The frozen synthetic calibration in `calibration.json` failed its separation rule on this model and runtime. It measured a 0.009850 gap against the required 0.03; the holdout was not scored and no floor was selected. Re-run `DOCBANK_TEST_LITERT_CALIBRATE=1 go test -tags fts5 ./cmd/docbank -run '^TestLocalPhotoCalibration$' -v -count=1` from the repository root with this sidecar running after any model or runtime change. The example is not evidence of performance on photographs; unrelated photos may have higher similarity than these drawings.

Without a similarity floor, Meaning search falls back to metadata with `similarity_floor_unset`. An operator may explicitly set `min_query_similarity` under `[embedding_profiles.images.runtime]` after evaluating their own data; that enables Meaning and Hybrid ranking subject to the existing consent and provider availability checks. The operator-chosen value is not validated by the synthetic calibration above.

On macOS arm64, the pinned model was exercised through the actual bridge and a synthetic daemon vault using both CGO and pure-Go SQLite. The offline workers persisted image vectors after consent; the shipped configuration reported `similarity_floor_unset`. Disposable test configurations with floors of `-1` and `1` exercised ranking, hybrid fallback, consent and sidecar-unavailable routes; those values test wiring only and are not recommended thresholds. The offline provider and indexing can serve an operator who evaluates and configures a floor, but this example does not provide out-of-box Meaning search.

To reproduce the daemon scenario from the repository root, set `DOCBANK_TEST_LITERT_LIVE=1`, `DOCBANK_TEST_LITERT_OWN=1`, `DOCBANK_TEST_LITERT_PYTHON` to the virtual environment's Python, `DOCBANK_TEST_LITERT_MODEL` to the pinned model, and `DOCBANK_TEST_LITERT_GATE` to a load-gating executable. Run `go test -tags fts5 ./cmd/docbank -run '^TestLocalPhotoSyntheticDaemon$' -v -count=1`; repeat with `CGO_ENABLED=0`. The test creates synthetic data and cleans up its daemon and sidecar.
