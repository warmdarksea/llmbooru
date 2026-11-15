package datasets

import (
	"flag"
	"runtime"

	"slopbooru/internal/cli"
)

// DanbooruMain is `slopbooru danbooru2026_to_db`.
func DanbooruMain(args []string) {
	fs := flag.NewFlagSet(cli.Brand+" danbooru2026_to_db", flag.ExitOnError)
	src := fs.String("json", "", "the Danbooru metadata dump: one JSON array, one post per line (required)")
	out := fs.String("out", "", "the directory to write the shards to (required)")
	name := fs.String("name", "danbooru2026", "the dataset's name: its provenance")
	jobs := fs.Int("jobs", runtime.NumCPU(), "shards written at once; a resumed run must use the same number")
	fs.BoolVar(&Browse, "browse-indexes", false, "also build the indexes for browsing it in the booru (tens of GB for a big dataset)")
	fs.Parse(args)
	if *src == "" || *out == "" {
		fs.Usage()
		cli.Die("--json and --out are required")
	}
	cli.Logf("%s: %s -> %s, %d shards (stop it any time; run it again to go on)", *name, *src, *out, *jobs)
	if err := DanbooruToDB(*src, *out, *name, *jobs); err != nil {
		cli.Die("%v", err)
	}
	cli.Logf("%s: done", *name)
}

// HydrusMain is `slopbooru hydrus_to_db`.
func HydrusMain(args []string) {
	fs := flag.NewFlagSet(cli.Brand+" hydrus_to_db", flag.ExitOnError)
	dir := fs.String("hydrus", "", "the Hydrus client's db directory: client.db, client.master.db, client.mappings.db, client.caches.db (required)")
	out := fs.String("out", "", "the directory to write the shards to (required)")
	name := fs.String("name", "hydrus-ptr", "the dataset's name: its provenance")
	service := fs.String("service", "", "the tag repository's name (default: the only one)")
	jobs := fs.Int("jobs", runtime.NumCPU(), "shards written at once; a resumed run must use the same number")
	fs.BoolVar(&Browse, "browse-indexes", false, "also build the indexes for browsing it in the booru (tens of GB for a big dataset)")
	fs.Parse(args)
	if *dir == "" || *out == "" {
		fs.Usage()
		cli.Die("--hydrus and --out are required")
	}
	cli.Logf("%s: %s -> %s, %d shards (stop it any time; run it again to go on)", *name, *dir, *out, *jobs)
	if err := HydrusToDB(*dir, *out, *name, *service, *jobs); err != nil {
		cli.Die("%v", err)
	}
	cli.Logf("%s: done", *name)
}
