package replay

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/golang/snappy"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

// eraFile makes an era file.
type eraFile struct {
	t testing.TB
	bytes.Buffer
}

func (f *eraFile) record(kind uint16, content []byte) (at int64) {
	at = int64(f.Len())
	header := binary.LittleEndian.AppendUint16(nil, kind)
	header = binary.LittleEndian.AppendUint32(header, uint32(len(content))) //nolint:gosec // It is small.
	f.Write(append(header, 0, 0))
	f.Write(content)
	return at
}

func (f *eraFile) compressed(c *types.Config, kind uint16, value any) int64 {
	f.t.Helper()
	encoded, err := c.SSZ().MarshalSSZ(value)
	if err != nil {
		f.t.Fatal(err)
	}
	var framed bytes.Buffer
	w := snappy.NewBufferedWriter(&framed)
	if _, err := w.Write(encoded); err != nil {
		f.t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		f.t.Fatal(err)
	}
	return f.record(kind, framed.Bytes())
}

func (f *eraFile) index(first types.Slot, at []int64) {
	start := int64(f.Len())
	content := binary.LittleEndian.AppendUint64(nil, uint64(first))
	for _, record := range at {
		content = binary.LittleEndian.AppendUint64(content, uint64(record-start)) //nolint:gosec // It is signed.
	}
	f.record(indexRecord, binary.LittleEndian.AppendUint64(content, uint64(len(at))))
}

// history returns the paths of two era files of a chain, and its blocks from the first one's end on.
func history(t testing.TB, chain *testchain.Fulu, empty func(types.Slot) bool) (paths []string, blocks []*testchain.FuluBlock) {
	t.Helper()
	c := chain.Config
	length := types.Slot(c.SlotsPerHistoricalRoot)
	last, dir := chain.First(), t.TempDir()
	r := rules.New(c)
	for era := range types.Slot(3) {
		f := &eraFile{t: t}
		f.record(0x3265, nil)
		end := era * length
		if era > 0 {
			at := make([]int64, length)
			for slot := end - length; slot < end; slot++ {
				if slot == last.Signed.Message.Slot && slot > 0 {
					// The state of the file before has this one.
				} else if slot == 0 || empty(slot) {
					continue // The index then has the start of the file.
				} else {
					last = chain.Build(last, slot, 0, 0)
				}
				at[slot-(end-length)] = f.compressed(c, blockRecord, last.Signed)
				if era == 2 {
					blocks = append(blocks, last)
				}
			}
			if !empty(end) {
				last = chain.Build(last, end, 0, 0)
			}
			state, err := r.Advance(last.State, end)
			if err != nil {
				t.Fatal(err)
			}
			own := f.compressed(c, stateRecord, state.Value())
			f.index(end-length, at)
			f.index(end, []int64{own})
		} else {
			f.index(0, []int64{f.compressed(c, stateRecord, last.State.Value())})
		}
		path := filepath.Join(dir, fmt.Sprintf("test-%05d-00000000.era", era))
		if err := os.WriteFile(path, f.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths, blocks
}

func TestReplay(t *testing.T) {
	chain := testchain.NewFulu(t, types.FarFutureEpoch)
	c := chain.Config
	length := types.Slot(c.SlotsPerHistoricalRoot)
	for name, empty := range map[string]func(types.Slot) bool{
		"a block in each slot":         func(types.Slot) bool { return false },
		"no block where the files end": func(slot types.Slot) bool { return slot%length == 0 || slot%5 == 3 },
	} {
		t.Run(name, func(t *testing.T) {
			paths, blocks := history(t, chain, empty)
			run := func(paths []string, count int) (*replay, int, error) {
				r, seen := newReplay(c, store.New(c, storage.NewInMemoryBackend())), 0
				err := r.run(paths, count, func() { seen++ })
				return r, seen, err
			}
			r, seen, err := run(paths[1:], 0)
			if err != nil {
				t.Fatal(err)
			}
			want := blocks[len(blocks)-1]
			// No block has votes, so the head stays where the chain starts.
			if r.root != want.Root || !r.chain.ForkChoice().Contains(r.root) || seen != len(blocks) {
				t.Errorf("%d blocks up to %x, want %d up to %x", seen, r.root, len(blocks), want.Root)
			}
			// The chain starts with the first block of an epoch's first slot.
			after := slices.IndexFunc(blocks, func(b *testchain.FuluBlock) bool { return uint64(b.Signed.Message.Slot)%c.SlotsPerEpoch == 0 }) + 1
			if len(r.took) != len(blocks)-after {
				t.Errorf("imported %d blocks into the chain, want %d", len(r.took), len(blocks)-after)
			}
			if first, last := uint64(blocks[after-1].Signed.Message.Slot), uint64(want.Signed.Message.Slot); uint64(len(r.prepared)) != last/c.SlotsPerEpoch-first/c.SlotsPerEpoch {
				t.Errorf("prepared %d epochs between slots %d and %d", len(r.prepared), first, last)
			}
			if r, _, err = run(paths[1:], 3); err != nil || len(r.took) != 3 {
				t.Errorf("imported %d blocks, want 3: %v", len(r.took), err)
			}
			data, err := os.ReadFile(paths[2])
			if err != nil {
				t.Fatal(err)
			}
			for _, broken := range []struct {
				content []byte
				want    string
			}{
				{data[:len(data)-1], ""},
				{append(append(slices.Clone(data[:8]), 9), data[9:]...), "a record of type 0009"},
			} {
				path := filepath.Join(t.TempDir(), "broken.era")
				if err := os.WriteFile(path, broken.content, 0o600); err != nil {
					t.Fatal(err)
				}
				if _, _, err := run([]string{paths[1], path}, 0); err == nil || !strings.Contains(err.Error(), broken.want) {
					t.Errorf("a broken file: %v, want an error with %q", err, broken.want)
				}
			}
			if _, _, err := run([]string{paths[0], paths[2]}, 0); err == nil {
				t.Error("a file is missing between two, but its blocks are not missed")
			}
		})
	}
}
