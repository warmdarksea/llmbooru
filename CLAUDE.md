# llmbooru

One Go module (`module llmbooru`), one binary, two jobs:

- `llmbooru [serve]`: the booru, a browser over the recognition sqlite db
  (`internal/booru`).
- `llmbooru classify`: asks models about pictures through any
  OpenAI-compatible server and writes the answers into that db
  (`internal/classify`, classify.toml built in).

Layout: `cmd/llmbooru` only picks one of the two. `internal/index` finds
pictures by content (both jobs use it), `internal/sqliteuri` opens dbs on
any OS, `internal/cli` is the brand,
version and log lines (`-X llmbooru/internal/cli.Brand=...`), the rest
of `internal/` is classify's helpers (store writer, reply parsers,
images). `test/` is the end-to-end tester (`test/llmcheck`) and the
fixture it and the booru's tests share. Unit tests sit beside their
package, as Go wants. Nothing but docs and nix files in the root.

Static Go, cgo off, released as zips (binary + classify.toml) for
linux/windows amd64 (`nix-build -A release`, the build workflow; arm64
targets still build). Both jobs run everywhere: classify is
an HTTP client.

`fleet/` is the models the built-in classify.toml names, as gpu-timeshare
models (gpu-timeshare is its own repository: the queue, scheduler and cache
that used to be imgrec here). Nix-only: the engine is a virtualenv of cuda
wheels that only nix keeps reproducible. nornpkgs (the user's NixOS config)
packages the booru, gpu-timeshare and the fleet.

## The split (the user's design)

- **serving** a model is the fleet's (and gpu-timeshare's): weights,
  engine, vllm's settings, its share of the card, the pixai server;
- **asking** it is classify.toml's: prompt, system prompt, schema, params,
  max_pixels (downscaling happens here, before sending), kind (how the
  answer is read), needs (llamaguard reads gemma's description).

A picture travels in the request, as a data: URL: never a path.

## nix

`default.nix` takes `system`, `pkgs` and `fetchHuggingFace` (nornpkgs'
`lib/models.nix` fetcher, already bound to a pkgs). The defaults pin the
nixpkgs and nornpkgs revisions the engine and the models were first built
with: **the engine (`vllm-env`) and the weights must keep their store
paths** -- the weights' path is in gpu-timeshare's cache keys and the
store's provenances, and a path that moves means a 75 GB re-download.
Check `nix eval --raw -f . vllm-env.outPath` (bkhbyhhz...-vllm-env) and
`fleet.weights.<m>.outPath` after touching `fleet/` or the pins.

- `fleet/engine.nix`: every runtime fix the wheels need on nix, each found
  on a real card and commented with what broke without it (relaxWheels,
  dropStrays, hummingNvrtc, the nvidia lib dirs on LD_LIBRARY_PATH, CUDA_*
  unset, no double patching of ptxas). Don't "simplify" them away. After a
  lock bump, `nix-build -A fleet.engine.vllm-env --keep-going` lists every
  wheel relaxWheels needs, in one pass. `fleet/engine/pyproject.toml` keeps
  its llm-qwen name on purpose (renaming relocks and rebuilds for nothing).
- `fleet/default.nix`: per model, the vllm flags (`settings`, hashed into
  the fingerprint, so into gpu-timeshare's cache key) and `gpu`/`seqs`
  (vllm's memory fraction: each model has the card to itself).
- Big model downloads: prime the store with a resumable download (curl -C -
  per file, `nix store add --mode nar`) -- never tofu-fetch multi-GB models.
- Files nix builds from must be git-added (flake-style source filtering in
  callers); `default.nix`'s `src` fileset names what the Go build reads
  (go.mod, go.sum, cmd/, internal/, test/: everything embedded lives there).

## invariants

- **The schema exists twice here** (`test/fixture/schema*.sql` for the
  booru's tests, `internal/store/schema*.sql` for the writer). Change them
  together. llm-qwen's `src/py-pipeline/schema*.sql` is the old layout now:
  its Python writer and booru can't read an llmbooru db any more.
- **The layout is for billions of rows** (the user's call, 2026-11-09,
  before converting the Hydrus PTR): values are interned (`vals`: each
  field/key/value once; `said`: integer rows, `WITHOUT ROWID`, clustered by
  image, ~16 bytes against ~77), and `annotations` is a view with
  INSTEAD OF triggers so plain SQL still reads and writes it (no `ON
  CONFLICT` on it: the trigger upserts). Hashes are bytes: `images.hash`
  (32), `image_md5.md5` (16); `images.sha256` is a VIRTUAL hex column,
  stored nowhere and indexed nowhere: look up by `hash = unhex(?)`. FTS
  indexes `vals`, not rows. An old-layout db is refused (`store.Outdated`),
  not migrated (the user has none worth keeping).
- `danbooru2026_to_db`, `hydrus_to_db` (`internal/datasets`) write shards
  (`store.Shard`): one writer per core, each over its own part of the
  input, each resumable (a batch and its progress mark commit together).
  Hydrus values keep Hydrus's tag ids as `vals.id` (no string map per
  shard; `Shard.alias` for two ids that spell one value). `merge_db`
  (`internal/merge`) copies a picture's rows from any llmbooru db or
  shard directory, matched by sha256 or md5.
- classify's own tables (`classify_*`) sit beside the store's in the same
  db; the booru reads none of them. **No model reply is kept** (the
  user's call, 2026-11-12: the db holds what's in the schema, nothing
  else): remembering replies is the backend's, gpu-timeshare caches them.
  `classify_done` (image_id, question sha, context sha, as bytes) only
  marks what's answered, so a re-run skips it; re-reading answers after a
  parser fix is deleting the markers and running again. A db that still
  has `classify_answers`/`classify_failures` (older versions) is refused
  (`errKeptReplies`); it is converted by a script outside the repo.
- The question is the model's whole config entry (plus the backend url):
  changing any of it asks again, and the store keeps the new rows beside
  the old (provenance = model + mode + params).
- Except `max_tokens` (the user's rule): an answer that ended by itself
  (`finish_reason` stop) is marked under the question's key *without*
  max_tokens and matches any limit; one cut off (`length`) is marked under
  the full key and matches only its own limit (`questionKeys`). The
  store's replace rule ignores `params.max_tokens` likewise
  (`sameQuestion`), so a longer answer supersedes a cut-off one.
- A failure is the store's `failures` row (the error, saying "cut off"
  when it was) and no marker: it is asked again. A batch line that never
  ran (`batch_cancelled`, `batch_expired`) is not a failure: it is asked
  again too.
- gemma's schema needs `confidence` before `description` (sorted keys):
  in the other order it degenerates into ", " strings (on the card,
  2026-11-08). classify sends schemas with sorted keys regardless.
- The booru serves files only by image id, never by a request path; sort
  orders are fixed fragments picked by key.
- Booru edits (`--edit`) are a provenance (`model = 'manual'`); removals are
  manual rows at confidence 0, read through `visible`.

## tests

`go test ./...` (classify against a fake OpenAI backend in both modes; no
GPU), `nix-build -A tests.all` (unit, static, linux and windows-under-wine
llmcheck). llmcheck crawls ~600 pages of each fixture db: every page must
render whole with its sidebar.

On the real card: `gpu-timeshare serve --config $(nix-build -A fleet.timeshare-toml)`
(gpu-timeshare, with the whole GPU), then `llmbooru classify` against it.
