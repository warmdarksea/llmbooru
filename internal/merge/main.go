package merge

import (
	"flag"
	"fmt"
	"os"

	"slopbooru/internal/cli"
	"slopbooru/internal/store"
)

// Main is `slopbooru merge_db my.db OTHER...`.
func Main(args []string) {
	fs := flag.NewFlagSet(cli.Brand+" merge_db", flag.ExitOnError)
	images := fs.String("images", "", "where my.db's picture files are, to work out md5s a Danbooru source needs (default: the paths my.db recorded)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s merge_db [--images DIR] my.db OTHER...\n\n"+
			"Copies what each OTHER (a slopbooru db, or a directory of shards from\n"+
			"danbooru2026_to_db or hydrus_to_db) says about my.db's pictures into my.db.\n\n", cli.Brand)
		fs.PrintDefaults()
	}
	// flags may come after the dbs too
	var pos []string
	for len(args) > 0 {
		fs.Parse(args)
		args = fs.Args()
		if len(args) > 0 {
			pos, args = append(pos, args[0]), args[1:]
		}
	}
	if len(pos) < 2 {
		fs.Usage()
		os.Exit(2)
	}
	st, err := store.Open(pos[0])
	if err != nil {
		cli.Die("%s: %v", pos[0], err)
	}
	defer st.Close()
	if err := MergeDB(st, pos[1:], *images); err != nil {
		cli.Die("%v", err)
	}
}
