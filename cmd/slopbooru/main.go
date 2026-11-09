// slopbooru: a booru over an image recognition db, and the command that
// fills it.
//
//	slopbooru [serve] --db results.db --images DIR   browse it (internal/booru)
//	slopbooru classify --images DIR                  ask models about pictures (internal/classify)
//	slopbooru danbooru2026_to_db --json F --out DIR  a Danbooru dump as a slopbooru db (internal/datasets)
//	slopbooru hydrus_to_db --hydrus DIR --out DIR    a Hydrus tag repository, likewise
//	slopbooru merge_db my.db OTHER...                copy what OTHER says about my.db's pictures (internal/merge)
package main

import (
	"os"

	"slopbooru/internal/booru"
	"slopbooru/internal/classify"
	"slopbooru/internal/datasets"
	"slopbooru/internal/merge"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "classify":
			classify.Main(args[1:])
			return
		case "danbooru2026_to_db":
			datasets.DanbooruMain(args[1:])
			return
		case "hydrus_to_db":
			datasets.HydrusMain(args[1:])
			return
		case "merge_db":
			merge.Main(args[1:])
			return
		case "serve":
			args = args[1:]
		}
	}
	booru.Main(args)
}
