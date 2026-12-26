package storage

import (
	"bytes"
	"fmt"
	"path/filepath"

	"github.com/cockroachdb/pebble"
)

type PebbleBackend struct {
	db *pebble.DB
}

func NewPebbleBackend(dir string) (*PebbleBackend, error) {
	db, err := pebble.Open(filepath.Clean(dir), &pebble.Options{})
	if err != nil {
		return nil, fmt.Errorf("pebble open: %w", err)
	}
	return &PebbleBackend{db: db}, nil
}

func (p *PebbleBackend) BeginRead() (ReadView, error) {
	return &pebbleReadView{db: p.db}, nil
}

func (p *PebbleBackend) BeginWrite() (WriteBatch, error) {
	return &pebbleWriteBatch{db: p.db, batch: p.db.NewBatch()}, nil
}

// EstimateTableBytes reports approximate on-disk (SST) bytes for a table.
//
// It asks Pebble's version metadata for the size of the table's key range
// rather than reading the table, so it costs nothing per entry. The figure is
// compressed SST bytes for the range, not logical live bytes, and it excludes
// anything still in the memtable.
func (p *PebbleBackend) EstimateTableBytes(table Table) uint64 {
	lower := tableKey(table, nil)
	upper := prefixUpperBound(lower)
	if upper == nil {
		return 0
	}
	total, err := p.db.EstimateDiskUsage(lower, upper)
	if err != nil {
		return 0
	}
	return total
}

func (p *PebbleBackend) Close() error {
	return p.db.Close()
}

func tableKey(table Table, key []byte) []byte {
	prefix := []byte(table)
	result := make([]byte, len(prefix)+1+len(key))
	copy(result, prefix)
	result[len(prefix)] = 0x00
	copy(result[len(prefix)+1:], key)
	return result
}

func stripTablePrefix(table Table, fullKey []byte) []byte {
	prefixLen := len([]byte(table)) + 1
	if len(fullKey) < prefixLen {
		return nil
	}
	return fullKey[prefixLen:]
}

type pebbleReadView struct {
	db *pebble.DB
}

func (v *pebbleReadView) Get(table Table, key []byte) ([]byte, error) {
	val, closer, err := v.db.Get(tableKey(table, key))
	if err == pebble.ErrNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	return bytes.Clone(val), nil
}

func (v *pebbleReadView) Has(table Table, key []byte) (bool, error) {
	_, closer, err := v.db.Get(tableKey(table, key))
	if err == pebble.ErrNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, closer.Close()
}

func (v *pebbleReadView) PrefixIterator(table Table, prefix []byte) (Iterator, error) {
	fullPrefix := tableKey(table, prefix)
	iter, err := v.db.NewIter(&pebble.IterOptions{
		LowerBound: fullPrefix,
		UpperBound: prefixUpperBound(fullPrefix),
	})
	if err != nil {
		return nil, err
	}
	iter.First()
	return &pebbleIterator{iter: iter, table: table}, nil
}

func (v *pebbleReadView) IteratorFrom(table Table, start []byte) (Iterator, error) {
	iter, err := v.db.NewIter(&pebble.IterOptions{
		LowerBound: tableKey(table, start),
		UpperBound: prefixUpperBound(tableKey(table, nil)),
	})
	if err != nil {
		return nil, err
	}
	iter.First()
	return &pebbleIterator{iter: iter, table: table}, nil
}

func prefixUpperBound(prefix []byte) []byte {
	if len(prefix) == 0 {
		return nil
	}
	upper := make([]byte, len(prefix))
	copy(upper, prefix)
	for i := len(upper) - 1; i >= 0; i-- {
		upper[i]++
		if upper[i] != 0 {
			return upper
		}
	}
	return nil
}

// largeEntries is how many bytes a batch is given that may be more than its buffer grows to in small steps.
const largeEntries = 1 << 20

type pebbleWriteBatch struct {
	db     *pebble.DB
	batch  *pebble.Batch
	closed bool
}

func (b *pebbleWriteBatch) PutBatch(table Table, entries []KV) error {
	if b.closed {
		return errBatchClosed
	}
	size := 0
	for _, e := range entries {
		size += len(e.Key) + len(e.Value)
	}
	// A batch doubles its buffer when it is full. That of a state is so large that it is made to fit.
	if size > largeEntries && b.batch.Empty() {
		if err := b.batch.Close(); err != nil {
			return err
		}
		b.batch = b.db.NewBatchWithSize(size + largeEntries)
	}
	for _, e := range entries {
		if err := b.batch.Set(tableKey(table, e.Key), e.Value, nil); err != nil {
			return err
		}
	}
	return nil
}

func (b *pebbleWriteBatch) DeleteBatch(table Table, keys [][]byte) error {
	if b.closed {
		return errBatchClosed
	}
	for _, k := range keys {
		if err := b.batch.Delete(tableKey(table, k), nil); err != nil {
			return err
		}
	}
	return nil
}

func (b *pebbleWriteBatch) Commit() error {
	if b.closed {
		return errBatchClosed
	}
	err := b.batch.Commit(pebble.NoSync)
	closeErr := b.batch.Close()
	b.closed = true
	if err != nil {
		return err
	}
	return closeErr
}

type pebbleIterator struct {
	iter    *pebble.Iterator
	table   Table
	started bool
}

func (it *pebbleIterator) Next() bool {
	if !it.started {
		it.started = true
		return it.iter.Valid()
	}
	if !it.iter.Valid() {
		return false
	}
	it.iter.Next()
	return it.iter.Valid()
}

func (it *pebbleIterator) Key() []byte {
	if !it.iter.Valid() {
		return nil
	}
	return stripTablePrefix(it.table, bytes.Clone(it.iter.Key()))
}

func (it *pebbleIterator) Value() []byte {
	if !it.iter.Valid() {
		return nil
	}
	return bytes.Clone(it.iter.Value())
}

// Err surfaces a mid-iteration failure. pebble.Iterator.Next returns false both
// at the end of the range and on an I/O error, so without this a truncated scan
// is indistinguishable from a complete one.
func (it *pebbleIterator) Err() error {
	if it.iter == nil {
		return nil
	}
	return it.iter.Error()
}

func (it *pebbleIterator) Close() {
	it.iter.Close()
}
