package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
)

// A Shard is one file of a dataset db (danbooru2026_to_db, hydrus_to_db):
// the store's schema, filled in bulk by one writer. A dataset is written as
// several shards at once, one per core, each covering its own part of the
// input, so every picture is in exactly one shard.
//
// It can be stopped at any point and resumed: every batch commits in one
// transaction together with a progress mark (where in the input the next
// batch starts), so a restart picks up after the last committed batch and
// never writes a picture twice. There is no full-text index, and the
// browsing indexes (said_val, said_prov) are built by Finish only when
// Browse is set: a dataset db is for merging, which needs neither, and
// for a billion rows they cost tens of GB.
type Shard struct {
	DB     *sql.DB
	Browse bool // Finish builds the browsing indexes
	path   string
	prov   int64
	tx     *sql.Tx
	img    *sql.Stmt
	md5    *sql.Stmt
	said   *sql.Stmt
	val    *sql.Stmt
	valIDs map[string]int64 // interned values (committed ones only, see Commit)
	fresh  map[string]int64 // interned in the open batch
	seen   []uint64         // Row.ValID values already in vals, as a bitset
	alias  map[int64]int64  // a Row.ValID whose text another id already has -> that id
}

var deferredIndexes = []string{"said_val", "said_prov"}

// OpenShard opens (or creates) a shard, with prov as the provenance of
// everything it holds.
func OpenShard(path string, prov Provenance) (*Shard, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(abs)+
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(30000)&_pragma=cache_size(-262144)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS bulk_progress (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Shard{DB: db, path: path, valIDs: map[string]int64{}, fresh: map[string]int64{}, alias: map[int64]int64{}}
	if done, _ := s.get("done"); done != "1" {
		for _, ix := range deferredIndexes {
			if _, err := db.Exec("DROP INDEX IF EXISTS " + ix); err != nil {
				db.Close()
				return nil, err
			}
		}
	}
	st := &Store{DB: db, provs: map[string]int64{}}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, err
	}
	if s.prov, err = st.provenanceID(tx, prov); err != nil {
		tx.Rollback()
		db.Close()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		db.Close()
		return nil, err
	}
	return s, s.begin()
}

func (s *Shard) get(key string) (string, error) {
	var v string
	q := s.DB.QueryRow
	if s.tx != nil { // the one connection is in the batch's transaction
		q = s.tx.QueryRow
	}
	err := q(`SELECT value FROM bulk_progress WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// Progress is the mark of the last committed batch ("" before the first),
// and whether the shard is complete.
func (s *Shard) Progress() (mark string, done bool, err error) {
	if mark, err = s.get("mark"); err != nil {
		return "", false, err
	}
	d, err := s.get("done")
	return mark, d == "1", err
}

func (s *Shard) begin() error {
	var err error
	if s.tx, err = s.DB.Begin(); err != nil {
		return err
	}
	if s.img, err = s.tx.Prepare(`INSERT INTO images(hash, bytes, mime, width, height) VALUES (unhex(?), ?, ?, ?, ?)`); err != nil {
		return err
	}
	if s.md5, err = s.tx.Prepare(`INSERT OR REPLACE INTO image_md5(image_id, md5) VALUES (?, unhex(?))`); err != nil {
		return err
	}
	if s.val, err = s.tx.Prepare(`INSERT INTO vals(id, field, key, value) VALUES (?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET field = field RETURNING id`); err != nil {
		return err
	}
	s.said, err = s.tx.Prepare(`INSERT OR IGNORE INTO said(image_id, val_id, provenance_id, confidence) VALUES (?, ?, ?, ?)`)
	return err
}

// valID is the row's value's id, writing the value if it is new.
func (s *Shard) valID(r Row) (int64, error) {
	if r.ValID > 0 {
		w, b := r.ValID/64, uint(r.ValID%64)
		if w < int64(len(s.seen)) && s.seen[w]>>b&1 == 1 {
			if a, ok := s.alias[r.ValID]; ok {
				return a, nil
			}
			return r.ValID, nil
		}
		// two of the dataset's ids can spell the same value ("blue sky" and
		// "blue_sky" both become blue_sky): the first one written keeps it
		var id int64
		if err := s.val.QueryRow(r.ValID, r.Field, r.Key, r.Value).Scan(&id); err != nil {
			return 0, err
		}
		for int64(len(s.seen)) <= w {
			s.seen = append(s.seen, make([]uint64, len(s.seen)+1024)...)
		}
		s.seen[w] |= 1 << b
		if id != r.ValID {
			s.alias[r.ValID] = id
		}
		return id, nil
	}
	k := r.Field + "\x00" + r.Key + "\x00" + r.Value
	if id, ok := s.valIDs[k]; ok {
		return id, nil
	}
	if id, ok := s.fresh[k]; ok {
		return id, nil
	}
	var id int64
	if err := s.val.QueryRow(nil, r.Field, r.Key, r.Value).Scan(&id); err != nil {
		return 0, err
	}
	s.fresh[k] = id
	return id, nil
}

// Add writes one picture and its rows into the current batch. sha256 or
// md5 may be "" (not known); bytes, width and height 0 (not known).
func (s *Shard) Add(sha256, md5, mime string, bytes, width, height int64, rows []Row) error {
	r, err := s.img.Exec(nullable(sha256), nullable(bytes), nullable(mime), nullable(width), nullable(height))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil // the same picture twice in the input: the first stays
		}
		return err
	}
	id, _ := r.LastInsertId()
	if md5 != "" {
		if _, err := s.md5.Exec(id, strings.ToLower(md5)); err != nil {
			return err
		}
	}
	for _, row := range rows {
		vid, err := s.valID(row)
		if err != nil {
			return err
		}
		if _, err := s.said.Exec(id, vid, s.prov, row.Confidence); err != nil {
			return err
		}
	}
	return nil
}

// Commit ends the batch: its pictures and the progress mark, at once.
func (s *Shard) Commit(mark string) error {
	if _, err := s.tx.Exec(`INSERT OR REPLACE INTO bulk_progress VALUES ('mark', ?)`, mark); err != nil {
		return err
	}
	if err := s.tx.Commit(); err != nil {
		return err
	}
	for k, id := range s.fresh {
		s.valIDs[k] = id
	}
	clear(s.fresh)
	return s.begin()
}

// Finish marks the shard complete and builds the deferred indexes.
func (s *Shard) Finish() error {
	if err := s.tx.Commit(); err != nil {
		return err
	}
	s.tx = nil
	stmts := []string{`ANALYZE`, `INSERT OR REPLACE INTO bulk_progress VALUES ('done', '1')`}
	if s.Browse {
		stmts = append([]string{`CREATE INDEX IF NOT EXISTS said_val ON said(val_id)`,
			`CREATE INDEX IF NOT EXISTS said_prov ON said(provenance_id)`}, stmts...)
	}
	for _, stmt := range stmts {
		if _, err := s.DB.Exec(stmt); err != nil {
			return fmt.Errorf("%s: %w", s.path, err)
		}
	}
	return nil
}

// Close ends the shard; an open batch is rolled back (and redone on resume).
func (s *Shard) Close() error {
	if s.tx != nil {
		s.tx.Rollback()
	}
	return s.DB.Close()
}
