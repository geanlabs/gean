// Package replay imports the blocks that a real network had.
package replay

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/golang/snappy"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// The kinds of records, and the size of what is before the content of each.
const (
	blockRecord = 0x0001
	stateRecord = 0x0002
	indexRecord = 0x3269
	headerSize  = 8
)

// era is an open era file. It has the blocks of SLOTS_PER_HISTORICAL_ROOT slots, and the state of the slot after them.
//
// https://github.com/eth-clients/e2store-format-specs/blob/main/formats/era.md
type era struct {
	config *types.Config
	file   *os.File
	blocks index
	state  index
}

// index has where the records of successive slots start in the file. It is 0 for a slot without one.
type index struct {
	first types.Slot
	at    []int64
}

func openEra(c *types.Config, path string) (*era, error) {
	file, err := os.Open(path) //nolint:gosec // Whoever runs this chooses the file.
	if err != nil {
		return nil, err
	}
	e := &era{config: c, file: file}
	if err := e.readIndices(); err != nil {
		return nil, errors.Join(fmt.Errorf("%s: %w", path, err), file.Close())
	}
	return e, nil
}

// readIndices reads the two indices, which are the last records: first that of the blocks, then that of the state.
func (e *era) readIndices() error {
	info, err := e.file.Stat()
	if err != nil {
		return err
	}
	start, err := e.readIndex(info.Size(), &e.state)
	if err != nil {
		return err
	}
	if len(e.state.at) != 1 {
		return fmt.Errorf("%d states, want one", len(e.state.at))
	}
	if e.state.first == 0 {
		return nil // The first file has only the genesis state.
	}
	if _, err := e.readIndex(start, &e.blocks); err != nil {
		return err
	}
	if slots := e.config.SlotsPerHistoricalRoot; uint64(len(e.blocks.at)) != slots || uint64(e.blocks.first)+slots != uint64(e.state.first) {
		return fmt.Errorf("%d slots from %d on, with the state of slot %d", len(e.blocks.at), e.blocks.first, e.state.first)
	}
	return nil
}

// readIndex reads the index that ends where end is, and returns where it starts.
func (e *era) readIndex(end int64, into *index) (int64, error) {
	var last [8]byte
	if _, err := e.file.ReadAt(last[:], end-int64(len(last))); err != nil {
		return 0, err
	}
	count := binary.LittleEndian.Uint64(last[:])
	if count > e.config.SlotsPerHistoricalRoot {
		return 0, fmt.Errorf("an index of %d slots", count)
	}
	// It has the first slot, where the record of each is from the start of the index, and how many there are.
	start := end - headerSize - 8*(int64(count)+2) //nolint:gosec // It is no more than the slots of a file.
	content, err := e.record(start, indexRecord)
	if err != nil {
		return 0, err
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return 0, err
	}
	if int64(len(data)) != end-start-headerSize {
		return 0, fmt.Errorf("an index of %d bytes for %d slots", len(data), count)
	}
	into.first = types.Slot(binary.LittleEndian.Uint64(data))
	for i := range count {
		from := int64(binary.LittleEndian.Uint64(data[8*(i+1):])) //nolint:gosec // It is signed.
		// Some files have the start of the file for a slot without a block, and others 0.
		if from != 0 {
			from += start
		}
		into.at = append(into.at, from)
	}
	return start, nil
}

// record returns the content of a record.
func (e *era) record(at int64, kind uint16) (io.Reader, error) {
	var header [headerSize]byte
	if _, err := e.file.ReadAt(header[:], at); err != nil {
		return nil, err
	}
	if got := binary.LittleEndian.Uint16(header[:]); got != kind {
		return nil, fmt.Errorf("a record of type %04x at %d, want %04x", got, at, kind)
	}
	return io.NewSectionReader(e.file, at+headerSize, int64(binary.LittleEndian.Uint32(header[2:]))), nil
}

func (e *era) compressed(at int64, kind uint16) ([]byte, error) {
	content, err := e.record(at, kind)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(snappy.NewReader(content))
}

// readState returns the state of the slot after the blocks. If that slot has a block, which the next file has, it is that
// block's post state.
func (e *era) readState() (*versioned.State, error) {
	data, err := e.compressed(e.state.at[0], stateRecord)
	if err != nil {
		return nil, err
	}
	return versioned.DecodeState(e.config, e.state.first, data)
}

// readBlock returns the i-th slot's block, or nil if it has none.
func (e *era) readBlock(i int) (*versioned.Block, error) {
	if e.blocks.at[i] == 0 {
		return nil, nil
	}
	data, err := e.compressed(e.blocks.at[i], blockRecord)
	if err != nil {
		return nil, err
	}
	return versioned.DecodeBlock(e.config, e.blocks.first+types.Slot(i), data) //nolint:gosec // It is an index.
}
