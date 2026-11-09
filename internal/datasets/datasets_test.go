package datasets

import (
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"slopbooru/internal/merge"
	"slopbooru/internal/store"
)

// a dump like Danbooru's: one JSON array, one post per line
func writeDump(t *testing.T, path string, n int, extra string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("[\n")
	for i := 1; i <= n; i++ {
		md := fmt.Sprintf("%032x", i)
		if i == 7 {
			b.WriteString(`	{"id":7,"md5":null,"rating":"g","tag_string_general":"no_md5"},` + "\n")
			continue
		}
		fmt.Fprintf(&b, `	{"id":%d,"md5":"%s","rating":"%s","image_width":10,"image_height":20,"file_ext":"png","file_size":99,`+
			`"tag_string_general":"1girl tag_%d","tag_string_character":"char_%d","tag_string_copyright":"series_%d",`+
			`"tag_string_artist":"artist_%d","tag_string_meta":"highres","media_asset":{"variants":[{"x":1}]}}`,
			i, md, string("gsqe"[i%4]), i, i, i, i)
		if i < n || extra != "" {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	if extra != "" {
		b.WriteString("\t" + extra + "\n")
	}
	b.WriteString("]\n")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// every row of every shard, as text: what a conversion produced
func dump(t *testing.T, dir string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.db"))
	var out []string
	for _, f := range files {
		db, err := sql.Open("sqlite", "file:"+f+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(`SELECT COALESCE(i.sha256, ''), COALESCE(lower(hex(m.md5)), ''), a.field, a.value, a.confidence
			FROM annotations a JOIN images i ON i.id = a.image_id LEFT JOIN image_md5 m ON m.image_id = i.id`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s, m, f, v string
			var c float64
			rows.Scan(&s, &m, &f, &v, &c)
			out = append(out, fmt.Sprintf("%s %s %s=%s %g", s, m, f, v, c))
		}
		rows.Close()
		var done string
		db.QueryRow(`SELECT value FROM bulk_progress WHERE key = 'done'`).Scan(&done)
		if done != "1" {
			t.Errorf("%s: not finished", f)
		}
		db.Close()
	}
	sort.Strings(out)
	return out
}

func TestDanbooruShardsAndResume(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "dump.json")
	writeDump(t, src, 40, "")
	batch = 3

	if err := DanbooruToDB(src, filepath.Join(dir, "whole"), "danbooru2026", 3); err != nil {
		t.Fatal(err)
	}
	whole := dump(t, filepath.Join(dir, "whole"))
	// 39 posts with an md5 (7 has none), 7 rows each (5 tags + rating + post)
	if len(whole) != 39*8 {
		t.Fatalf("%d rows, want %d", len(whole), 39*8)
	}
	for _, want := range []string{"subject=char_5", "source=series_5", "artist=artist_5", "meta=highres",
		"rating=sensitive", "post=5", "tag=tag_5"} {
		found := false
		for _, r := range whole {
			found = found || strings.Contains(r, fmt.Sprintf("%032x", 5)) && strings.Contains(r, want+" 1")
		}
		if !found {
			t.Errorf("no %q at confidence 1 for post 5", want)
		}
	}

	// killed after every other commit, restarted until done: the same rows
	commits := 0
	testStop = func() bool { commits++; return commits%2 == 1 }
	defer func() { testStop = nil }()
	out := filepath.Join(dir, "resumed")
	for runs := 0; ; runs++ {
		err := DanbooruToDB(src, out, "danbooru2026", 3)
		if err == nil {
			break
		}
		if !strings.Contains(err.Error(), "stopped") || runs > 100 {
			t.Fatal(err)
		}
	}
	if got := dump(t, out); strings.Join(got, "\n") != strings.Join(whole, "\n") {
		t.Fatalf("a resumed conversion differs: %d rows, want %d", len(got), len(whole))
	}
	// and another --jobs can't reuse the shards
	testStop = nil
	if err := DanbooruToDB(src, out, "danbooru2026", 4); err == nil || !strings.Contains(err.Error(), "--jobs 3") {
		t.Fatalf("another split reused the shards: %v", err)
	}
}

// a Hydrus client db directory with the real schema, and these tags on the
// file with sha256 sha: "blue sky" (sibling of "blue_sky_(bad)"),
// character:"hakurei reimu" (whose parent is series:"touhou"), creator:x,
// person:"some one" (a namespace slopbooru has no field for)
func writeHydrus(t *testing.T, dir, sha string) {
	t.Helper()
	exec := func(file string, stmts ...string) {
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, s := range stmts {
			if _, err := db.Exec(s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	exec("client.db", `CREATE TABLE services (service_id INTEGER PRIMARY KEY, service_key BLOB_BYTES UNIQUE, service_type INTEGER, name TEXT, dictionary_string TEXT)`,
		`INSERT INTO services VALUES (9, x'01', 5, 'my tags', ''), (14, x'02', 0, 'public tag repository', '')`)
	exec("client.master.db",
		`CREATE TABLE hashes ( hash_id INTEGER PRIMARY KEY, hash BLOB_BYTES UNIQUE )`,
		`CREATE TABLE tags ( tag_id INTEGER PRIMARY KEY, namespace_id INTEGER, subtag_id INTEGER )`,
		`CREATE TABLE namespaces ( namespace_id INTEGER PRIMARY KEY, namespace TEXT UNIQUE )`,
		`CREATE TABLE subtags ( subtag_id INTEGER PRIMARY KEY, subtag TEXT UNIQUE )`,
		`INSERT INTO hashes VALUES (1, x'`+strings.Repeat("ab", 32)+`'), (500, x'`+sha+`'), (900, x'`+strings.Repeat("cd", 32)+`')`,
		`INSERT INTO namespaces VALUES (1, ''), (2, 'character'), (3, 'series'), (4, 'creator'), (5, 'person')`,
		`INSERT INTO subtags VALUES (1, 'blue sky'), (2, 'blue_sky_(bad)'), (3, 'hakurei reimu'), (4, 'touhou'), (5, 'x'), (6, 'some one')`,
		`INSERT INTO tags VALUES (10, 1, 1), (11, 1, 2), (12, 2, 3), (13, 3, 4), (14, 4, 5), (15, 5, 6)`)
	exec("client.mappings.db",
		`CREATE TABLE current_mappings_14 ( tag_id INTEGER, hash_id INTEGER, PRIMARY KEY ( tag_id, hash_id ) ) WITHOUT ROWID`,
		`CREATE UNIQUE INDEX current_mappings_14_hash_id_tag_id_index ON current_mappings_14 (hash_id, tag_id)`,
		`INSERT INTO current_mappings_14 VALUES (11, 500), (12, 500), (14, 500), (15, 500), (10, 1), (13, 900)`)
	exec("client.caches.db",
		`CREATE TABLE actual_tag_siblings_lookup_cache_14 ( bad_tag_id INTEGER PRIMARY KEY, ideal_tag_id INTEGER )`,
		`CREATE TABLE actual_tag_parents_lookup_cache_14 ( child_tag_id INTEGER, ancestor_tag_id INTEGER, PRIMARY KEY ( child_tag_id, ancestor_tag_id ) )`,
		`INSERT INTO actual_tag_siblings_lookup_cache_14 VALUES (11, 10)`,
		`INSERT INTO actual_tag_parents_lookup_cache_14 VALUES (12, 13)`)
}

// the whole path: both datasets converted, then merged into a corpus db
// whose one picture is post 5 on Danbooru (by md5) and a PTR file (by sha256)
func TestMergeDB(t *testing.T) {
	dir := t.TempDir()
	pics := filepath.Join(dir, "pictures")
	os.MkdirAll(pics, 0o755)
	content := []byte("not really a png")
	picture := filepath.Join(pics, "a.png")
	os.WriteFile(picture, content, 0o644)
	s, m := sha256.Sum256(content), md5.Sum(content)
	sha, md := hex.EncodeToString(s[:]), hex.EncodeToString(m[:])

	batch = 2
	src := filepath.Join(dir, "dump.json")
	writeDump(t, src, 10, `{"id":11,"md5":"`+md+`","rating":"e","tag_string_general":"smile","tag_string_character":"","tag_string_copyright":"","tag_string_artist":"","tag_string_meta":""}`)
	if err := DanbooruToDB(src, filepath.Join(dir, "danbooru"), "danbooru2026", 2); err != nil {
		t.Fatal(err)
	}
	hy := filepath.Join(dir, "hydrus")
	os.MkdirAll(hy, 0o755)
	writeHydrus(t, hy, sha)
	if err := HydrusToDB(hy, filepath.Join(dir, "ptr"), "hydrus-ptr", "", 3); err != nil {
		t.Fatal(err)
	}

	mine := filepath.Join(dir, "results.db")
	st, err := store.Open(mine)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// a picture the corpus knows, with no recorded path: the md5 comes from --images
	if err := st.WriteRows(store.Image{SHA256: sha, Bytes: int64(len(content))}, store.Provenance{Model: "pixai"},
		[]store.Row{{Field: "tag", Value: "from_pixai"}}); err != nil {
		t.Fatal(err)
	}
	rows := func() []string {
		r, err := st.DB.Query(`SELECT p.model, a.field, a.value, COALESCE(a.confidence, -1) FROM annotations a
			JOIN provenances p ON p.id = a.provenance_id ORDER BY 1, 2, 3`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var out []string
		for r.Next() {
			var p, f, v string
			var c float64
			r.Scan(&p, &f, &v, &c)
			out = append(out, fmt.Sprintf("%s %s=%s %g", p, f, v, c))
		}
		return out
	}
	for range 2 { // and again: nothing changes
		if err := merge.MergeDB(st, []string{filepath.Join(dir, "danbooru"), filepath.Join(dir, "ptr")}, pics); err != nil {
			t.Fatal(err)
		}
		got := strings.Join(rows(), "\n")
		want := strings.Join([]string{
			"danbooru2026 post=11 1",
			"danbooru2026 rating=explicit 1",
			"danbooru2026 tag=smile 1",
			"hydrus-ptr artist=x 1",
			"hydrus-ptr source=touhou 1",         // the parent of character:hakurei reimu
			"hydrus-ptr subject=hakurei_reimu 1", // spaces as underscores
			"hydrus-ptr tag=blue_sky 1",          // the sibling's ideal, not blue_sky_(bad)
			"hydrus-ptr tag=person:some_one 1",   // a namespace with no field of its own
			"pixai tag=from_pixai -1",
		}, "\n")
		if got != want {
			t.Fatalf("after merging:\n%s\nwant:\n%s", got, want)
		}
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM image_md5 WHERE md5 = unhex(?)`, md).Scan(&n)
	if n != 1 {
		t.Error("the picture's md5 was not recorded")
	}
}
