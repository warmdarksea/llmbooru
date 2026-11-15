package datasets

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"slopbooru/internal/cli"
	"slopbooru/internal/store"
)

// Hydrus keeps a client's tags in three sqlite files (client.master.db:
// hashes, tags, namespaces, subtags; client.mappings.db: which file has
// which tag, per service; client.caches.db: the sibling and parent
// lookups) and its services in client.db. A tag repository's current tags
// are current_mappings_<service id> (tag_id, hash_id), with an index by
// hash_id; a hash is a file's sha256, as 32 bytes.

// HydrusProvenance is the provenance of every hydrus_to_db row.
func HydrusProvenance(name, service string) store.Provenance {
	return store.Provenance{Model: name, Mode: "dataset",
		Params: map[string]any{"dataset": name, "service": service, "matched_by": "sha256",
			"siblings": true, "parents": true}}
}

// Hydrus namespaces, as slopbooru's fields; any other namespace stays in
// the value of a tag ("person:...", "medium:...").
var namespaceFields = map[string]string{"": "tag", "character": "subject", "series": "source",
	"creator": "artist", "meta": "meta", "rating": "rating"}

func openRO(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	abs, _ := filepath.Abs(path)
	return sql.Open("sqlite", "file:"+filepath.ToSlash(abs)+"?mode=ro&immutable=1")
}

// hydrusService finds the tag repository's service id: by name if given,
// else the only tag repository there is.
func hydrusService(dir, name string) (int, string, error) {
	db, err := openRO(filepath.Join(dir, "client.db"))
	if err != nil {
		return 0, "", err
	}
	defer db.Close()
	const tagRepository = 0 // hydrus's service type
	q := `SELECT service_id, name FROM services WHERE service_type = ?`
	args := []any{tagRepository}
	if name != "" {
		q, args = `SELECT service_id, name FROM services WHERE name = ?`, []any{name}
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	var ids []int
	var names []string
	for rows.Next() {
		var id int
		var n string
		if err := rows.Scan(&id, &n); err != nil {
			return 0, "", err
		}
		ids, names = append(ids, id), append(names, n)
	}
	if len(ids) != 1 {
		return 0, "", fmt.Errorf("%s: %d tag repositories match (%s); name one with --service", dir, len(ids), strings.Join(names, ", "))
	}
	return ids[0], names[0], nil
}

// tagTable is every tag's field and value, by tag_id, built once and
// shared by the shards: tens of millions of tags, a few GB.
type tagTable struct {
	field []uint8  // index into fieldNames
	value []string // slopbooru's spelling: spaces as underscores
	ideal map[int32]int32
	anc   map[int32][]int32
}

var fieldNames = []string{"tag", "subject", "source", "artist", "meta", "rating"}

func loadTags(master, caches *sql.DB, service int) (*tagTable, error) {
	var maxNS, maxSub, maxTag int64
	for _, q := range []struct {
		sql string
		v   *int64
	}{{"SELECT COALESCE(MAX(namespace_id), 0) FROM namespaces", &maxNS},
		{"SELECT COALESCE(MAX(subtag_id), 0) FROM subtags", &maxSub},
		{"SELECT COALESCE(MAX(tag_id), 0) FROM tags", &maxTag}} {
		if err := master.QueryRow(q.sql).Scan(q.v); err != nil {
			return nil, err
		}
	}
	ns := make([]string, maxNS+1)
	rows, err := master.Query("SELECT namespace_id, namespace FROM namespaces")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var n string
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return nil, err
		}
		ns[id] = n
	}
	rows.Close()
	cli.Logf("hydrus: reading %d subtags", maxSub)
	sub := make([]string, maxSub+1)
	if rows, err = master.Query("SELECT subtag_id, subtag FROM subtags"); err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var s string
		if err := rows.Scan(&id, &s); err != nil {
			rows.Close()
			return nil, err
		}
		sub[id] = strings.ReplaceAll(s, " ", "_")
	}
	rows.Close()
	cli.Logf("hydrus: reading %d tags", maxTag)
	t := &tagTable{field: make([]uint8, maxTag+1), value: make([]string, maxTag+1),
		ideal: map[int32]int32{}, anc: map[int32][]int32{}}
	fieldIdx := map[string]uint8{}
	for i, f := range fieldNames {
		fieldIdx[f] = uint8(i)
	}
	if rows, err = master.Query("SELECT tag_id, namespace_id, subtag_id FROM tags"); err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, n, s int64
		if err := rows.Scan(&id, &n, &s); err != nil {
			rows.Close()
			return nil, err
		}
		space := ""
		if n >= 0 && n < int64(len(ns)) {
			space = ns[n]
		}
		if f, ok := namespaceFields[space]; ok {
			t.field[id], t.value[id] = fieldIdx[f], sub[s]
		} else {
			t.field[id], t.value[id] = fieldIdx["tag"], strings.ReplaceAll(space, " ", "_")+":"+sub[s]
		}
	}
	rows.Close()
	if rows, err = caches.Query(fmt.Sprintf("SELECT bad_tag_id, ideal_tag_id FROM actual_tag_siblings_lookup_cache_%d", service)); err != nil {
		return nil, err
	}
	for rows.Next() {
		var b, i int32
		if err := rows.Scan(&b, &i); err != nil {
			rows.Close()
			return nil, err
		}
		t.ideal[b] = i
	}
	rows.Close()
	if rows, err = caches.Query(fmt.Sprintf("SELECT child_tag_id, ancestor_tag_id FROM actual_tag_parents_lookup_cache_%d", service)); err != nil {
		return nil, err
	}
	for rows.Next() {
		var c, a int32
		if err := rows.Scan(&c, &a); err != nil {
			rows.Close()
			return nil, err
		}
		t.anc[c] = append(t.anc[c], a)
	}
	rows.Close()
	cli.Logf("hydrus: %d siblings, %d tags with parents", len(t.ideal), len(t.anc))
	return t, nil
}

// rows is what a file's tags say, as hydrus displays them: each tag as
// its sibling's ideal, plus the ideal's parents.
func (t *tagTable) rows(tags []int32) []store.Row {
	seen := map[int32]bool{}
	var out []store.Row
	add := func(id int32) {
		if seen[id] || int(id) >= len(t.value) || t.value[id] == "" {
			return
		}
		seen[id] = true
		r := one(fieldNames[t.field[id]], t.value[id])
		r.ValID = int64(id) // vals.id is hydrus's tag_id: no interning by text
		out = append(out, r)
	}
	for _, tag := range tags {
		if i, ok := t.ideal[tag]; ok {
			tag = i
		}
		add(tag)
		for _, a := range t.anc[tag] {
			add(a)
		}
	}
	return out
}

// HydrusToDB converts a Hydrus tag repository (dir is the client's db
// directory) into jobs shards in out. Each shard takes a range of
// hash_ids; only files with at least one current tag are written.
func HydrusToDB(dir, out, name, service string, jobs int) error {
	sid, sname, err := hydrusService(dir, service)
	if err != nil {
		return err
	}
	master, err := openRO(filepath.Join(dir, "client.master.db"))
	if err != nil {
		return err
	}
	defer master.Close()
	caches, err := openRO(filepath.Join(dir, "client.caches.db"))
	if err != nil {
		return err
	}
	defer caches.Close()
	var maxHash int64
	if err := master.QueryRow("SELECT COALESCE(MAX(hash_id), 0) FROM hashes").Scan(&maxHash); err != nil {
		return err
	}
	tags, err := loadTags(master, caches, sid)
	if err != nil {
		return err
	}
	var c counters
	table := fmt.Sprintf("current_mappings_%d", sid)
	return runShards(out, jobs, HydrusProvenance(name, sname), &c, func(sh *store.Shard, i int, mark string) error {
		lo, hi := maxHash*int64(i)/int64(jobs), maxHash*int64(i+1)/int64(jobs) // (lo, hi]
		if mark != "" {
			if lo, err = strconv.ParseInt(mark, 10, 64); err != nil {
				return err
			}
		}
		mp, err := openRO(filepath.Join(dir, "client.mappings.db"))
		if err != nil {
			return err
		}
		defer mp.Close()
		ms, err := openRO(filepath.Join(dir, "client.master.db"))
		if err != nil {
			return err
		}
		defer ms.Close()
		hashOf, err := ms.Prepare("SELECT hash FROM hashes WHERE hash_id = ?")
		if err != nil {
			return err
		}
		defer hashOf.Close()
		rows, err := mp.Query(fmt.Sprintf(`SELECT hash_id, tag_id FROM %s INDEXED BY %s_hash_id_tag_id_index
			WHERE hash_id > ? AND hash_id <= ? ORDER BY hash_id, tag_id`, table, table), lo, hi)
		if err != nil {
			return err
		}
		defer rows.Close()
		cur, n := int64(-1), 0
		var curTags []int32
		flush := func() error {
			if cur < 0 {
				return nil
			}
			var h []byte
			if err := hashOf.QueryRow(cur).Scan(&h); err != nil {
				return fmt.Errorf("hash_id %d: %w", cur, err)
			}
			rs := tags.rows(curTags)
			if err := sh.Add(hex.EncodeToString(h), "", "", 0, 0, 0, rs); err != nil {
				return err
			}
			c.pictures.Add(1)
			c.rows.Add(int64(len(rs)))
			n++
			if n >= batch {
				n = 0
				return commit(sh, strconv.FormatInt(cur, 10))
			}
			return nil
		}
		for rows.Next() {
			var h int64
			var t int32
			if err := rows.Scan(&h, &t); err != nil {
				return err
			}
			if h != cur {
				if err := flush(); err != nil {
					return err
				}
				cur, curTags = h, curTags[:0]
			}
			curTags = append(curTags, t)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := flush(); err != nil {
			return err
		}
		return commit(sh, strconv.FormatInt(hi, 10))
	})
}
