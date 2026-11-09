-- llm-qwen image recognition store.
--
-- two ideas carry the whole schema:
--
--   images are content-addressed. the id is a plain integer, but identity is
--   sha256 of the bytes, so the same picture found under three paths is one
--   image with three rows in image_paths.
--
--   every statement a model made is one row in annotations, keyed by a
--   provenance: "which model, built from exactly which nix store paths".
--   so a tag is a (provenance, value, confidence) triple, a description is a
--   (provenance, value, confidence) triple, and anything can be traced back
--   to the closure that produced it -- down to the weights' store path.
--
-- nothing here is model-specific: adding an eighth model adds rows, never
-- columns.

-- hash is the sha256 as 32 bytes, the one stored copy; sha256 is its hex,
-- computed when read. Look a picture up by hash (WHERE hash = unhex(?)):
-- sha256 has no index. hash is NULL only in a dataset db that knows just
-- the md5 (danbooru), and bytes where a dataset does not record the size.
CREATE TABLE IF NOT EXISTS images (
  id         INTEGER PRIMARY KEY,
  hash       BLOB    UNIQUE,
  bytes      INTEGER,
  mime       TEXT,
  width      INTEGER,
  height     INTEGER,
  first_seen TEXT    NOT NULL DEFAULT (datetime('now')),
  sha256     TEXT    GENERATED ALWAYS AS (iif(hash IS NULL, NULL, lower(hex(hash)))) VIRTUAL
);

-- where the bytes were found. many paths per image; a path is unique per
-- image but the same path may later hold different content (then it moves
-- to the new image's row set).
CREATE TABLE IF NOT EXISTS image_paths (
  image_id  INTEGER NOT NULL REFERENCES images(id) ON DELETE CASCADE,
  path      TEXT    NOT NULL,
  last_seen TEXT    NOT NULL DEFAULT (datetime('now')),
  PRIMARY KEY (image_id, path)
);
CREATE INDEX IF NOT EXISTS image_paths_path ON image_paths(path);

-- an image's md5 (16 bytes), for datasets that name pictures by it
-- (danbooru): worked out from the file when a merge first needs it, so
-- each file is read once
CREATE TABLE IF NOT EXISTS image_md5 (
  image_id INTEGER PRIMARY KEY REFERENCES images(id) ON DELETE CASCADE,
  md5      BLOB    NOT NULL
);
CREATE INDEX IF NOT EXISTS image_md5_md5 ON image_md5(md5);

-- ---- provenance: the nix store path tree behind a value ------------------

-- store paths are interned: the fleet's closures are thousands of paths
-- each and overlap almost completely (one python, one cuda, one engine).
CREATE TABLE IF NOT EXISTS store_paths (
  id   INTEGER PRIMARY KEY,
  path TEXT NOT NULL UNIQUE
);

-- a closure is identified by the sha256 of its sorted path list, so two
-- provenances built from the same tree share one closure row.
CREATE TABLE IF NOT EXISTS closures (
  id       INTEGER PRIMARY KEY,
  sha256   TEXT    NOT NULL UNIQUE,
  n_paths  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS closure_paths (
  closure_id    INTEGER NOT NULL REFERENCES closures(id) ON DELETE CASCADE,
  store_path_id INTEGER NOT NULL REFERENCES store_paths(id),
  PRIMARY KEY (closure_id, store_path_id)
);

-- model_path is the weights checkout, runner_path the launcher that drove
-- it, engine the vllm that executed it -- a store path in the bundled
-- flavour, a mutable ./build venv in the unbundled one (recorded verbatim,
-- so an impure run is visible as such rather than silently indistinguishable).
-- params is json: prompt, image budget, whatever shaped the request.
CREATE TABLE IF NOT EXISTS provenances (
  id          INTEGER PRIMARY KEY,
  model       TEXT NOT NULL,
  mode        TEXT,
  model_path  TEXT NOT NULL DEFAULT '',
  runner_path TEXT NOT NULL DEFAULT '',
  engine      TEXT NOT NULL DEFAULT '',
  closure_id  INTEGER REFERENCES closures(id),
  params      TEXT NOT NULL DEFAULT '{}',
  created     TEXT NOT NULL DEFAULT (datetime('now')),
  UNIQUE (model, mode, model_path, runner_path, engine, closure_id, params)
);
CREATE INDEX IF NOT EXISTS provenances_model ON provenances(model);

-- ---- the annotations ----------------------------------------------------

-- An annotation is one value a provenance gave one image. field is the
-- kind of statement: tag, description, text, rating, subject, emotion,
-- dimensionality, source, artist, meta. key names the sub-entity a value
-- is about ('' for the image as a whole, a subject's name for its
-- emotion). confidence is 0..1 where the model offers one and null where
-- it does not; detail is json (ocr boxes, the full per-class score
-- vector, ...).
--
-- Stored in two tables, because a dataset brings billions of them: each
-- distinct (field, key, value) once, in vals, and each annotation as
-- integers, in said -- clustered by image, about 16 bytes a row against
-- 77 with the text in every row and again in its index. `annotations` is
-- the view of the two together, with triggers, so a query (or an INSERT)
-- written for one table still works.
CREATE TABLE IF NOT EXISTS vals (
  id    INTEGER PRIMARY KEY,
  field TEXT NOT NULL,
  key   TEXT NOT NULL DEFAULT '',
  value TEXT NOT NULL,
  UNIQUE (field, key, value)
);
CREATE TABLE IF NOT EXISTS said (
  image_id      INTEGER NOT NULL REFERENCES images(id) ON DELETE CASCADE,
  val_id        INTEGER NOT NULL REFERENCES vals(id),
  provenance_id INTEGER NOT NULL REFERENCES provenances(id),
  confidence    REAL,
  detail        TEXT,
  PRIMARY KEY (image_id, val_id, provenance_id)
) WITHOUT ROWID;
-- for browsing: the images with a value, and a provenance's rows (a
-- dataset db leaves them out unless asked, see store.Shard)
CREATE INDEX IF NOT EXISTS said_val  ON said(val_id);
CREATE INDEX IF NOT EXISTS said_prov ON said(provenance_id);

CREATE VIEW IF NOT EXISTS annotations AS
SELECT s.image_id, s.provenance_id, v.field, v.key, v.value, s.confidence, s.detail, s.val_id
FROM said s JOIN vals v ON v.id = s.val_id;

CREATE TRIGGER IF NOT EXISTS annotations_insert INSTEAD OF INSERT ON annotations BEGIN
  INSERT OR IGNORE INTO vals(field, key, value) VALUES (new.field, COALESCE(new.key, ''), new.value);
  INSERT INTO said(image_id, val_id, provenance_id, confidence, detail)
    VALUES (new.image_id,
            (SELECT id FROM vals WHERE field = new.field AND key = COALESCE(new.key, '') AND value = new.value),
            new.provenance_id, new.confidence, new.detail)
    ON CONFLICT(image_id, val_id, provenance_id) DO UPDATE SET confidence = excluded.confidence, detail = excluded.detail;
END;
CREATE TRIGGER IF NOT EXISTS annotations_delete INSTEAD OF DELETE ON annotations BEGIN
  DELETE FROM said WHERE image_id = old.image_id AND val_id = old.val_id AND provenance_id = old.provenance_id;
END;
CREATE TRIGGER IF NOT EXISTS annotations_update INSTEAD OF UPDATE ON annotations BEGIN
  DELETE FROM said WHERE image_id = old.image_id AND val_id = old.val_id AND provenance_id = old.provenance_id;
  INSERT OR IGNORE INTO vals(field, key, value) VALUES (new.field, COALESCE(new.key, ''), new.value);
  INSERT INTO said(image_id, val_id, provenance_id, confidence, detail)
    VALUES (new.image_id,
            (SELECT id FROM vals WHERE field = new.field AND key = COALESCE(new.key, '') AND value = new.value),
            new.provenance_id, new.confidence, new.detail)
    ON CONFLICT(image_id, val_id, provenance_id) DO UPDATE SET confidence = excluded.confidence, detail = excluded.detail;
END;

-- a model that ran and produced nothing usable is itself a fact worth
-- keeping: the browser shows it, and it keeps "no tags" distinguishable
-- from "never asked".
CREATE TABLE IF NOT EXISTS failures (
  image_id      INTEGER NOT NULL REFERENCES images(id) ON DELETE CASCADE,
  provenance_id INTEGER NOT NULL REFERENCES provenances(id),
  error         TEXT,
  at            TEXT NOT NULL DEFAULT (datetime('now')),
  PRIMARY KEY (image_id, provenance_id)
);

-- full text search over every value lives in schema_fts.sql: it needs an
-- sqlite built with FTS5, and the browser falls back to LIKE without it.

-- ---- convenience --------------------------------------------------------

-- flat join for ad-hoc sqlite3 sessions:
--   select model, value, confidence from annotation_rows
--   where field='subject' and sha256 like 'a1b2%' order by confidence desc;
CREATE VIEW IF NOT EXISTS annotation_rows AS
SELECT a.val_id, a.image_id, i.sha256, p.model, p.mode, a.field, a.key,
       a.value, a.confidence, a.detail, p.id AS provenance_id
FROM annotations a
JOIN images      i ON i.id = a.image_id
JOIN provenances p ON p.id = a.provenance_id;

-- how much each model had to say, and how sure it was:
--   select * from model_field_stats;
CREATE VIEW IF NOT EXISTS model_field_stats AS
SELECT p.model, a.field, COUNT(*) AS n,
       COUNT(a.confidence) AS n_with_confidence,
       ROUND(AVG(a.confidence), 3) AS mean_confidence
FROM annotations a JOIN provenances p ON p.id = a.provenance_id
GROUP BY p.model, a.field;
