-- full text index over every value, whatever field it came from: one
-- search box that hits descriptions, ocr'd text, tags and character names
-- alike. applied on top of schema.sql only when sqlite has FTS5 -- without
-- it the browser falls back to LIKE scans, which is fine at this scale and
-- merely slower.
--
-- it indexes the vocabulary (vals), not the rows: each distinct value
-- once, however many images have it. the browser finds the values, then
-- the rows with them (said_val). tokenchars keeps booru-style tags
-- ('cardcaptor_sakura', 'kero_(cardcaptor_sakura)') searchable as one
-- word and as their parts.

CREATE VIRTUAL TABLE IF NOT EXISTS annotations_fts USING fts5(
  value,
  field UNINDEXED,
  content='vals',
  content_rowid='id',
  tokenize="unicode61 remove_diacritics 2 tokenchars '_-'"
);

CREATE TRIGGER IF NOT EXISTS vals_ai AFTER INSERT ON vals BEGIN
  INSERT INTO annotations_fts(rowid, value, field) VALUES (new.id, new.value, new.field);
END;
CREATE TRIGGER IF NOT EXISTS vals_ad AFTER DELETE ON vals BEGIN
  INSERT INTO annotations_fts(annotations_fts, rowid, value, field) VALUES ('delete', old.id, old.value, old.field);
END;
CREATE TRIGGER IF NOT EXISTS vals_au AFTER UPDATE ON vals BEGIN
  INSERT INTO annotations_fts(annotations_fts, rowid, value, field) VALUES ('delete', old.id, old.value, old.field);
  INSERT INTO annotations_fts(rowid, value, field) VALUES (new.id, new.value, new.field);
END;
