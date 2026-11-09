// Package datasets converts tag datasets into slopbooru dbs: Danbooru's
// metadata dump (danbooru2026_to_db) and a Hydrus client's tag repository
// (hydrus_to_db). The output is a directory of shards (store.Shard), one
// per core, written at the same time; `slopbooru merge_db` reads it.
//
// Every value is a row at confidence 1.0, under one provenance per dataset.
// A conversion can be killed and restarted: each shard resumes after its
// last committed batch.
package datasets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"slopbooru/internal/cli"
	"slopbooru/internal/store"
)

var batch = 20000 // pictures per transaction (a var: the tests make it small)

// Browse makes each shard build the browsing indexes when it finishes:
// tens of GB on a big dataset, and merge_db needs none of them
var Browse bool

// testStop, in tests, interrupts a conversion after a commit, as a kill would
var testStop func() bool

// commit ends a batch, then honours testStop
func commit(sh *store.Shard, mark string) error {
	if err := sh.Commit(mark); err != nil {
		return err
	}
	if testStop != nil && testStop() {
		return errStopped
	}
	return nil
}

var errStopped = errors.New("stopped (test)")

// shardPath is shard i of n in dir. n is part of the name: a restart with
// another --jobs would split the input differently, so it must not reuse
// the old shards (it refuses instead, see checkShards).
func shardPath(dir string, i, n int) string {
	return filepath.Join(dir, fmt.Sprintf("shard-%02d-of-%02d.db", i, n))
}

// checkShards: dir holds no shards of another split.
func checkShards(dir string, n int) error {
	others, _ := filepath.Glob(filepath.Join(dir, "shard-*-of-*.db"))
	for _, p := range others {
		var i, m int
		if _, err := fmt.Sscanf(filepath.Base(p), "shard-%d-of-%d.db", &i, &m); err == nil && m != n {
			return fmt.Errorf("%s holds a conversion split %d ways; resume it with --jobs %d, or use another --out", dir, m, m)
		}
	}
	return nil
}

// counters, for the progress line
type counters struct{ pictures, rows atomic.Int64 }

// runShards opens n shards in dir and runs work on each at once. work gets
// its shard, its index and the mark it resumes from ("" for a fresh one);
// it commits batches itself and returns when its part of the input is done.
func runShards(dir string, n int, prov store.Provenance, c *counters,
	work func(sh *store.Shard, i int, mark string) error) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := checkShards(dir, n); err != nil {
		return err
	}
	stop := make(chan struct{})
	go func() {
		start, t := time.Now(), time.NewTicker(30*time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				p, r := c.pictures.Load(), c.rows.Load()
				cli.Logf("%s: %d pictures, %d rows this run (%.0f rows/s)", prov.Model, p, r,
					float64(r)/time.Since(start).Seconds())
			}
		}
	}()
	defer close(stop)

	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sh, err := store.OpenShard(shardPath(dir, i, n), prov)
			if err != nil {
				errs[i] = err
				return
			}
			defer sh.Close()
			sh.Browse = Browse
			mark, done, err := sh.Progress()
			if err != nil || done {
				errs[i] = err
				return
			}
			if err := work(sh, i, mark); err != nil {
				errs[i] = fmt.Errorf("shard %d: %w", i, err)
				return
			}
			errs[i] = sh.Finish()
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// one is a row at confidence 1.0 (a person tagged it)
func one(field, value string) store.Row {
	return store.Row{Field: field, Value: value, Confidence: 1.0}
}
