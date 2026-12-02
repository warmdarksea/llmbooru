// llmbooru: a booru over an image recognition db, and the command that
// fills it.
//
//	llmbooru [serve] --db results.db --images DIR   browse it (internal/booru)
//	llmbooru classify --images DIR                  ask models about pictures (internal/classify)
//	llmbooru danbooru2026_to_db --json F --out DIR  a Danbooru dump as an llmbooru db (internal/datasets)
//	llmbooru hydrus_to_db --hydrus DIR --out DIR    a Hydrus tag repository, likewise
//	llmbooru merge_db my.db OTHER...                copy what OTHER says about my.db's pictures (internal/merge)
package main

import (
	"os"

	"llmbooru/internal/booru"
	"llmbooru/internal/classify"
	"llmbooru/internal/datasets"
	"llmbooru/internal/merge"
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
