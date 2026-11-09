// Package merge copies what other slopbooru dbs say about a db's pictures
// into it (`slopbooru merge_db`): a dataset converted by
// danbooru2026_to_db or hydrus_to_db, another corpus's results, anything
// with the store's schema.
//
// A picture is matched by sha256, or, when the other db knows only md5
// (Danbooru), by md5: worked out from the picture's file once and kept in
// image_md5. The matched picture's rows are copied with their
// provenances. Each provenance's rows replace the ones an earlier merge
// copied, so merging again is safe and brings in what changed.
package merge

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"slopbooru/internal/cli"
	"slopbooru/internal/store"
)

// Picture is one image in the db.
type Picture struct {
	ID     int64
	SHA256 string
	MD5    string // "" if not known (see EnsureMD5)
}

// Pictures lists every image with a sha256, and its md5 when known.
func Pictures(st *store.Store) ([]Picture, error) {
	rows, err := st.DB.Query(`SELECT i.id, i.sha256, COALESCE(lower(hex(m.md5)), '') FROM images i
		LEFT JOIN image_md5 m ON m.image_id = i.id WHERE i.hash IS NOT NULL ORDER BY i.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Picture
	for rows.Next() {
		var p Picture
		if err := rows.Scan(&p.ID, &p.SHA256, &p.MD5); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// hashes reads a file once for both digests.
func hashes(path string) (sha, md string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	s, m := sha256.New(), md5.New()
	if _, err := io.Copy(io.MultiWriter(s, m), f); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(s.Sum(nil)), hex.EncodeToString(m.Sum(nil)), nil
}

// EnsureMD5 works out the md5 of every image that has none yet, from its
// file, and records it. The files are found at the paths the db recorded,
// then, for what is still missing, by content under dir (if not ""). A
// file counts only if its sha256 is the image's. Returns how many images
// still have no md5.
func EnsureMD5(st *store.Store, dir string, jobs int) (int, error) {
	pics, err := Pictures(st)
	if err != nil {
		return 0, err
	}
	missing := map[string]int64{} // sha256 -> image id
	for _, p := range pics {
		if p.MD5 == "" {
			missing[p.SHA256] = p.ID
		}
	}
	if len(missing) == 0 {
		return 0, nil
	}
	cli.Logf("md5: %d picture(s) of %d need one", len(missing), len(pics))
	record := func(id int64, md string) error {
		_, err := st.DB.Exec(`INSERT INTO image_md5(image_id, md5) VALUES (?, unhex(?))
			ON CONFLICT(image_id) DO UPDATE SET md5 = excluded.md5`, id, md)
		return err
	}
	type cand struct{ sha, path string }
	var cands []cand
	rows, err := st.DB.Query(`SELECT i.sha256, p.path FROM image_paths p JOIN images i ON i.id = p.image_id
		WHERE NOT EXISTS (SELECT 1 FROM image_md5 m WHERE m.image_id = i.id)`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.sha, &c.path); err != nil {
			rows.Close()
			return 0, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	var paths []string
	for _, c := range cands {
		paths = append(paths, c.path)
	}
	if dir != "" {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && !strings.Contains(filepath.Base(p), ".db") {
				paths = append(paths, p)
			}
			return nil
		})
	}
	type found struct{ sha, md string }
	work, results := make(chan string), make(chan found)
	if jobs < 1 {
		jobs = runtime.NumCPU()
	}
	var wg sync.WaitGroup
	for range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range work {
				if sha, md, err := hashes(p); err == nil {
					results <- found{sha, md}
				}
			}
		}()
	}
	go func() {
		for _, p := range paths {
			work <- p
		}
		close(work)
		wg.Wait()
		close(results)
	}()
	last, done := time.Now(), 0
	for f := range results {
		done++
		if id, ok := missing[f.sha]; ok {
			if err := record(id, f.md); err != nil {
				return 0, err
			}
			delete(missing, f.sha)
		}
		if time.Since(last) > 10*time.Second {
			last = time.Now()
			cli.Logf("md5: %d of %d file(s) read, %d picture(s) still need one", done, len(paths), len(missing))
		}
	}
	return len(missing), nil
}

// a source is one other db: a file, or a directory of shards
type source struct {
	name     string
	dbs      []*sql.DB
	needsMD5 bool                         // it has pictures known only by md5
	provs    []map[int64]store.Provenance // per db: provenance id -> provenance
	bySHA    []*sql.Stmt
	byMD5    []*sql.Stmt
	annByImg []*sql.Stmt
}

func openSource(path string) (*source, error) {
	files := []string{path}
	if st, err := os.Stat(path); err != nil {
		return nil, err
	} else if st.IsDir() {
		files, _ = filepath.Glob(filepath.Join(path, "*.db"))
		sort.Strings(files)
		if len(files) == 0 {
			return nil, fmt.Errorf("%s: no .db files", path)
		}
	}
	s := &source{name: path}
	for _, f := range files {
		abs, _ := filepath.Abs(f)
		db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(abs)+"?mode=ro")
		if err != nil {
			return nil, err
		}
		s.dbs = append(s.dbs, db)
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM images WHERE hash IS NULL LIMIT 1)`).Scan(&n); err != nil {
			return nil, fmt.Errorf("%s: not a slopbooru db: %w", f, err)
		}
		s.needsMD5 = s.needsMD5 || n > 0
		provs, err := readProvenances(db)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		s.provs = append(s.provs, provs)
		for _, q := range []struct {
			into *[]*sql.Stmt
			sql  string
		}{
			{&s.bySHA, `SELECT id FROM images WHERE hash = unhex(?)`},
			{&s.byMD5, `SELECT image_id FROM image_md5 WHERE md5 = unhex(?) ORDER BY image_id LIMIT 1`},
			{&s.annByImg, `SELECT provenance_id, field, key, value, confidence, detail FROM annotations WHERE image_id = ?`},
		} {
			st, err := db.Prepare(q.sql)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", f, err)
			}
			*q.into = append(*q.into, st)
		}
	}
	return s, nil
}

func (s *source) close() {
	for _, db := range s.dbs {
		db.Close()
	}
}

func decodeJSON(text string) (any, error) {
	d := json.NewDecoder(bytes.NewReader([]byte(text)))
	d.UseNumber() // keep numbers as written: the params are part of a provenance's identity
	var v any
	err := d.Decode(&v)
	return v, err
}

func readProvenances(db *sql.DB) (map[int64]store.Provenance, error) {
	rows, err := db.Query(`SELECT id, model, COALESCE(mode, ''), model_path, runner_path, engine, closure_id, params FROM provenances`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type raw struct {
		p       store.Provenance
		closure sql.NullInt64
	}
	all := map[int64]raw{}
	for rows.Next() {
		var id int64
		var r raw
		var params string
		if err := rows.Scan(&id, &r.p.Model, &r.p.Mode, &r.p.ModelPath, &r.p.RunnerPath, &r.p.Engine, &r.closure, &params); err != nil {
			return nil, err
		}
		if r.p.Params, err = decodeJSON(params); err != nil {
			return nil, fmt.Errorf("provenance %d: params: %w", id, err)
		}
		all[id] = r
	}
	rows.Close()
	out := map[int64]store.Provenance{}
	for id, r := range all {
		if r.closure.Valid {
			ps, err := db.Query(`SELECT sp.path FROM closure_paths cp JOIN store_paths sp ON sp.id = cp.store_path_id
				WHERE cp.closure_id = ? ORDER BY sp.path`, r.closure.Int64)
			if err != nil {
				return nil, err
			}
			for ps.Next() {
				var p string
				if err := ps.Scan(&p); err != nil {
					ps.Close()
					return nil, err
				}
				r.p.Closure = append(r.p.Closure, p)
			}
			ps.Close()
		}
		out[id] = r.p
	}
	return out, nil
}

// find is the picture's db index and image id in the source, or -1.
func (s *source) find(p Picture) (int, int64, error) {
	for i := range s.dbs {
		var id int64
		err := s.bySHA[i].QueryRow(p.SHA256).Scan(&id)
		if err == nil {
			return i, id, nil
		}
		if err != sql.ErrNoRows {
			return -1, 0, err
		}
		if p.MD5 == "" {
			continue
		}
		err = s.byMD5[i].QueryRow(p.MD5).Scan(&id)
		if err == nil {
			return i, id, nil
		}
		if err != sql.ErrNoRows {
			return -1, 0, err
		}
	}
	return -1, 0, nil
}

// MergeDB copies what each of others (a db, or a directory of shards) says
// about st's pictures into st. dir is where st's picture files are, for
// the md5s a Danbooru source needs ("" to use only the recorded paths).
func MergeDB(st *store.Store, others []string, dir string) error {
	var srcs []*source
	defer func() {
		for _, s := range srcs {
			s.close()
		}
	}()
	md5Needed := false
	for _, o := range others {
		s, err := openSource(o)
		if err != nil {
			return err
		}
		srcs = append(srcs, s)
		md5Needed = md5Needed || s.needsMD5
	}
	if md5Needed {
		left, err := EnsureMD5(st, dir, 0)
		if err != nil {
			return err
		}
		if left > 0 {
			cli.Logf("md5: %d picture(s) have no file to read it from; they can only match by sha256 (give --images DIR)", left)
		}
	}
	pics, err := Pictures(st)
	if err != nil {
		return err
	}
	for _, s := range srcs {
		matched, rowsCopied := 0, 0
		for _, p := range pics {
			i, id, err := s.find(p)
			if err != nil {
				return err
			}
			if i < 0 {
				continue
			}
			rows, err := s.annByImg[i].Query(id)
			if err != nil {
				return err
			}
			byProv := map[int64][]store.Row{}
			for rows.Next() {
				var pid int64
				var r store.Row
				var conf sql.NullFloat64
				var detail sql.NullString
				if err := rows.Scan(&pid, &r.Field, &r.Key, &r.Value, &conf, &detail); err != nil {
					rows.Close()
					return err
				}
				if conf.Valid {
					r.Confidence = conf.Float64
				}
				if detail.Valid {
					if r.Detail, err = decodeJSON(detail.String); err != nil {
						rows.Close()
						return err
					}
				}
				byProv[pid] = append(byProv[pid], r)
			}
			rows.Close()
			for pid, rs := range byProv {
				prov, ok := s.provs[i][pid]
				if !ok {
					return fmt.Errorf("%s: annotations name provenance %d, which it does not have", s.name, pid)
				}
				if err := st.WriteRows(store.Image{SHA256: p.SHA256}, prov, rs); err != nil {
					return err
				}
				rowsCopied += len(rs)
			}
			matched++
		}
		cli.Logf("%s: %d of %d picture(s) matched, %d row(s) copied", s.name, matched, len(pics), rowsCopied)
	}
	return nil
}
