package datasets

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"slopbooru/internal/store"
)

// DanbooruProvenance is the provenance of every danbooru2026_to_db row.
func DanbooruProvenance(name string) store.Provenance {
	return store.Provenance{Model: name, Mode: "dataset",
		Params: map[string]any{"dataset": name, "matched_by": "md5"}}
}

// the part of a post that is kept
type post struct {
	ID        int64   `json:"id"`
	MD5       *string `json:"md5"`
	Rating    *string `json:"rating"`
	General   string  `json:"tag_string_general"`
	Character string  `json:"tag_string_character"`
	Copyright string  `json:"tag_string_copyright"`
	Artist    string  `json:"tag_string_artist"`
	Meta      string  `json:"tag_string_meta"`
	FileExt   *string `json:"file_ext"`
	FileSize  int64   `json:"file_size"`
	Width     int64   `json:"image_width"`
	Height    int64   `json:"image_height"`
}

// danbooru's rating letters, as the fleet's taggers name them
var ratings = map[string]string{"g": "safe", "s": "sensitive", "q": "questionable", "e": "explicit"}

var extMimes = map[string]string{"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif",
	"webp": "image/webp", "avif": "image/avif", "mp4": "video/mp4", "webm": "video/webm", "zip": "application/zip"}

func (p *post) rows() []store.Row {
	var out []store.Row
	for _, f := range []struct{ field, tags string }{
		{"tag", p.General}, {"subject", p.Character}, {"source", p.Copyright},
		{"artist", p.Artist}, {"meta", p.Meta},
	} {
		for _, t := range strings.Fields(f.tags) {
			out = append(out, one(f.field, t))
		}
	}
	if p.Rating != nil {
		if r, ok := ratings[*p.Rating]; ok {
			out = append(out, one("rating", r))
		}
	}
	return append(out, one("post", strconv.FormatInt(p.ID, 10)))
}

// DanbooruToDB converts a Danbooru metadata dump -- one JSON array, one
// post per line -- into jobs shards in dir. Posts without an md5 (nothing
// to match a picture by) are skipped.
func DanbooruToDB(src, dir, name string, jobs int) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	f.Close()
	if err != nil {
		return err
	}
	size := st.Size()
	var c counters
	return runShards(dir, jobs, DanbooruProvenance(name), &c, func(sh *store.Shard, i int, mark string) error {
		// shard i reads the lines that start in [lo, hi)
		lo, hi := size*int64(i)/int64(jobs), size*int64(i+1)/int64(jobs)
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		start := lo
		if mark != "" {
			if start, err = strconv.ParseInt(mark, 10, 64); err != nil {
				return err
			}
		} else if lo > 0 {
			// the first line that starts at or after lo
			if start, err = nextLine(in, lo); err != nil {
				return err
			}
		}
		if _, err := in.Seek(start, io.SeekStart); err != nil {
			return err
		}
		r := bufio.NewReaderSize(in, 4<<20)
		pos, n := start, 0
		for pos < hi {
			line, err := r.ReadBytes('\n')
			if len(line) == 0 && err != nil {
				break
			}
			pos += int64(len(line))
			obj := bytes.TrimRight(bytes.TrimSpace(line), ",")
			if len(obj) == 0 || bytes.Equal(obj, []byte("[")) || bytes.Equal(obj, []byte("]")) {
				continue
			}
			var p post
			if err := json.Unmarshal(obj, &p); err != nil {
				return fmt.Errorf("byte %d: not one post per line (%w): %.120s", pos-int64(len(line)), err, obj)
			}
			if p.MD5 != nil && *p.MD5 != "" {
				var mime string
				if p.FileExt != nil {
					mime = extMimes[*p.FileExt]
				}
				rows := p.rows()
				if err := sh.Add("", *p.MD5, mime, p.FileSize, p.Width, p.Height, rows); err != nil {
					return err
				}
				c.pictures.Add(1)
				c.rows.Add(int64(len(rows)))
				n++
			}
			if n >= batch {
				if err := commit(sh, strconv.FormatInt(pos, 10)); err != nil {
					return err
				}
				n = 0
			}
		}
		return commit(sh, strconv.FormatInt(pos, 10))
	})
}

// nextLine is the offset of the first line that starts at or after off.
func nextLine(f *os.File, off int64) (int64, error) {
	if _, err := f.Seek(off-1, io.SeekStart); err != nil {
		return 0, err
	}
	r := bufio.NewReader(f)
	skipped, err := r.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return 0, err
	}
	return off - 1 + int64(len(skipped)), nil
}
