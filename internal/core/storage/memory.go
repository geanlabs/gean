package storage

import (
	"bytes"
	"maps"
	"sort"
	"strings"
	"sync"
)

type InMemoryBackend struct {
	mu     sync.RWMutex
	tables map[Table]map[string][]byte
}

func NewInMemoryBackend() *InMemoryBackend {
	return &InMemoryBackend{tables: make(map[Table]map[string][]byte)}
}

func (b *InMemoryBackend) BeginRead() (ReadView, error) {
	return &inMemoryReadView{backend: b}, nil
}

func (b *InMemoryBackend) BeginWrite() (WriteBatch, error) {
	return &inMemoryWriteBatch{backend: b}, nil
}

func (b *InMemoryBackend) EstimateTableBytes(table Table) uint64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t, ok := b.tables[table]
	if !ok {
		return 0
	}
	var total uint64
	for k, v := range t {
		total += uint64(len(k) + len(v))
	}
	return total
}

func (b *InMemoryBackend) Close() error { return nil }

type inMemoryReadView struct {
	backend *InMemoryBackend
}

func (v *inMemoryReadView) Get(table Table, key []byte) ([]byte, error) {
	v.backend.mu.RLock()
	defer v.backend.mu.RUnlock()
	t, ok := v.backend.tables[table]
	if !ok {
		return nil, nil
	}
	val, ok := t[string(key)]
	if !ok {
		return nil, nil
	}
	cp := make([]byte, len(val))
	copy(cp, val)
	return cp, nil
}

func (v *inMemoryReadView) Has(table Table, key []byte) (bool, error) {
	v.backend.mu.RLock()
	defer v.backend.mu.RUnlock()
	_, ok := v.backend.tables[table][string(key)]
	return ok, nil
}

func (v *inMemoryReadView) PrefixIterator(table Table, prefix []byte) (Iterator, error) {
	v.backend.mu.RLock()
	defer v.backend.mu.RUnlock()
	t, ok := v.backend.tables[table]
	if !ok {
		return &sliceIterator{}, nil
	}

	p := string(prefix)
	return sortedEntries(t, func(k string) bool { return strings.HasPrefix(k, p) }), nil
}

func (v *inMemoryReadView) IteratorFrom(table Table, start []byte) (Iterator, error) {
	v.backend.mu.RLock()
	defer v.backend.mu.RUnlock()
	t, ok := v.backend.tables[table]
	if !ok {
		return &sliceIterator{}, nil
	}
	from := string(start)
	return sortedEntries(t, func(k string) bool { return k >= from }), nil
}

func sortedEntries(t map[string][]byte, keep func(string) bool) *sliceIterator {
	var entries []KV
	for k, val := range t {
		if keep(k) {
			entries = append(entries, KV{Key: []byte(k), Value: bytes.Clone(val)})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare(entries[i].Key, entries[j].Key) < 0
	})
	return &sliceIterator{entries: entries, pos: -1}
}

type inMemoryWriteBatch struct {
	backend *InMemoryBackend
	ops     []batchOp
	closed  bool
}

type batchOp struct {
	table  Table
	key    string
	value  []byte
	delete bool
	// end is set if all keys from key up to it are deleted.
	end *string
}

func (b *inMemoryWriteBatch) PutBatch(table Table, entries []KV) error {
	if b.closed {
		return errBatchClosed
	}
	for _, e := range entries {
		b.ops = append(b.ops, batchOp{table: table, key: string(e.Key), value: bytes.Clone(e.Value)})
	}
	return nil
}

func (b *inMemoryWriteBatch) DeleteBatch(table Table, keys [][]byte) error {
	if b.closed {
		return errBatchClosed
	}
	for _, k := range keys {
		b.ops = append(b.ops, batchOp{table: table, key: string(k), delete: true})
	}
	return nil
}

func (b *inMemoryWriteBatch) DeleteRange(table Table, start, end []byte) error {
	if b.closed {
		return errBatchClosed
	}
	until := string(end)
	b.ops = append(b.ops, batchOp{table: table, key: string(start), end: &until})
	return nil
}

func (b *inMemoryWriteBatch) Commit() error {
	if b.closed {
		return errBatchClosed
	}
	b.backend.mu.Lock()
	defer b.backend.mu.Unlock()
	for _, op := range b.ops {
		t, ok := b.backend.tables[op.table]
		if !ok {
			t = make(map[string][]byte)
			b.backend.tables[op.table] = t
		}
		switch {
		case op.end != nil:
			maps.DeleteFunc(t, func(key string, _ []byte) bool { return key >= op.key && key < *op.end })
		case op.delete:
			delete(t, op.key)
		default:
			t[op.key] = op.value
		}
	}
	b.ops = nil
	b.closed = true
	return nil
}

type sliceIterator struct {
	entries []KV
	pos     int
}

// Err always returns nil: the in-memory backend materialises its entries up
// front, so iteration cannot fail part-way.
func (it *sliceIterator) Err() error { return nil }

func (it *sliceIterator) Next() bool {
	it.pos++
	return it.pos < len(it.entries)
}

func (it *sliceIterator) Key() []byte {
	if it.pos < 0 || it.pos >= len(it.entries) {
		return nil
	}
	return bytes.Clone(it.entries[it.pos].Key)
}

func (it *sliceIterator) Value() []byte {
	if it.pos < 0 || it.pos >= len(it.entries) {
		return nil
	}
	return bytes.Clone(it.entries[it.pos].Value)
}

func (it *sliceIterator) Close() {}
