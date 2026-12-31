//go:build replay

package replay

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/node"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
)

// limit returns what an environment variable allows, or false if it is not set.
func limit(t *testing.T, name string) (int64, bool) {
	t.Helper()
	text := os.Getenv(name)
	if text == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return n, true
}

// peakMemory returns the most memory that this process has had, in MiB.
func peakMemory(t *testing.T) int64 {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`VmHWM:\s+(\d+) kB`).FindSubmatch(status)
	if match == nil {
		t.Fatal("the system does not tell the peak memory")
	}
	kib, err := strconv.ParseInt(string(match[1]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return kib >> 10
}

// sizeOf returns how many bytes the files in a directory have.
func sizeOf(dir string) (size int64, err error) {
	err = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil // The database removes files on its own.
		}
		if err == nil {
			size += info.Size()
		}
		return err
	})
	return size, err
}

// percentile returns the time that a share of the imports took at most, in milliseconds.
func percentile(sorted []time.Duration, percent int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[(len(sorted)-1)*percent/100].Milliseconds()
}

// TestHistory imports the blocks of the era files ERAS, except those of the first, on the network of CONFIG. BLOCKS is how
// many, or 0 for all. The state transition checks each against the state root that the network agreed on.
//
// The most that it may take is in MAX_BLOCK_MS, MAX_PREPARE_MS, MAX_EPOCH_MS, MAX_MEMORY_MIB and MAX_DISK_MIB. The first is
// for the median block, the second for the median time to prepare an epoch, and the third for the median first block of
// one that is prepared.
func TestHistory(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("CONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	count, _ := limit(t, "BLOCKS")
	dir := filepath.Join(t.TempDir(), "chain")
	backend, err := storage.NewPebbleBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	}()

	node.LimitGarbage()
	st := store.New(c, backend)
	defer st.Wait()
	r, imported, started := newReplay(c, st), 0, time.Now()
	err = r.run(strings.Fields(os.Getenv("ERAS")), int(count), func() {
		if imported++; imported%256 == 0 {
			t.Logf("%s: slot %d, %d MiB of memory", time.Since(started).Round(time.Second), r.last.Slot(), peakMemory(t))
		}
	})
	if err != nil {
		t.Fatalf("after %d blocks: %v", imported, err)
	}
	if len(r.took) == 0 {
		t.Fatal("no block was imported")
	}

	fc, epoch := r.chain.ForkChoice(), uint64(r.last.Slot())/c.SlotsPerEpoch
	if head := fc.Head(); head.Root != r.root {
		t.Errorf("the head is %x, not the last block %x of slot %d", head.Root, r.root, r.last.Slot())
	}
	// Networks finalize two epochs back. The first that can be is the one after the start.
	if finalized := uint64(fc.Finalized().Epoch); len(r.took) > int(6*c.SlotsPerEpoch) && finalized+3 < epoch {
		t.Errorf("epoch %d is finalized in epoch %d", finalized, epoch)
	}

	var firsts []time.Duration
	seen := uint64(0)
	for _, slot := range slices.Sorted(maps.Keys(r.took)) {
		if of := uint64(slot) / c.SlotsPerEpoch; of != seen {
			seen, firsts = of, append(firsts, r.took[slot])
		}
	}
	slices.Sort(firsts)
	slices.Sort(r.prepared)
	all := slices.Sorted(maps.Values(r.took))
	disk, err := sizeOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	summary := fmt.Sprintf("%d blocks up to slot %d, epoch %d finalized\n\n| | |\n|-|-|\n", len(all), r.last.Slot(), fc.Finalized().Epoch)
	for _, m := range []struct {
		name, limit string
		got         int64
	}{
		{"Median block, ms", "MAX_BLOCK_MS", percentile(all, 50)},
		{"99 of 100 blocks, ms", "", percentile(all, 99)},
		{"Median time to prepare an epoch, ms", "MAX_PREPARE_MS", percentile(r.prepared, 50)},
		{"Median first block of an epoch, ms", "MAX_EPOCH_MS", percentile(firsts, 50)},
		{"Slowest block, ms", "", percentile(all, 100)},
		{"Peak memory, MiB", "MAX_MEMORY_MIB", peakMemory(t)},
		{"Database, MiB", "MAX_DISK_MIB", disk >> 20},
	} {
		most, limited := int64(0), false
		if m.limit != "" {
			most, limited = limit(t, m.limit)
		}
		text := strconv.FormatInt(m.got, 10)
		if limited {
			text += fmt.Sprintf(" (limit %d)", most)
			if m.got > most {
				t.Errorf("%s: %d, more than %d", m.name, m.got, most)
			}
		}
		summary += fmt.Sprintf("| %s | %s |\n", m.name, text)
	}
	t.Log(summary)
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if err := os.WriteFile(path, []byte(summary), 0o600); err != nil {
			t.Error(err)
		}
	}
}
