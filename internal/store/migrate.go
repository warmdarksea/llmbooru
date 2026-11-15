package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
)

// Outdated says, without changing anything, whether the db at path is in
// the layout from before interned values (an annotations table) and
// binary hashes (images.sha256 as text). There is no migration: classify
// into a new db instead.
func Outdated(path string) (bool, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(abs)+"?mode=ro")
	if err != nil {
		return false, err
	}
	defer db.Close()
	return outdated(db)
}

func outdated(db *sql.DB) (bool, error) {
	var n int
	err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM sqlite_master WHERE name = 'annotations' AND type = 'table')
		+ (SELECT COUNT(*) FROM sqlite_master WHERE name = 'images')
		- (SELECT COUNT(*) FROM pragma_table_xinfo('images') WHERE name = 'hash')`).Scan(&n)
	return n > 0, err
}

// ErrOutdated is Open's error for a db in the old layout.
var ErrOutdated = fmt.Errorf("the db is in slopbooru's old layout (annotations as a table, hashes as text): make a new one")
