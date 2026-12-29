package storage

// Table names a keyspace. Each chain defines its own tables.
type Table string

type Backend interface {
	BeginRead() (ReadView, error)

	BeginWrite() (WriteBatch, error)

	EstimateTableBytes(table Table) uint64

	Close() error
}

type ReadView interface {
	Get(table Table, key []byte) ([]byte, error)

	// Has reports whether key is present without returning its value, so an
	// existence check does not copy a value that can run to megabytes.
	Has(table Table, key []byte) (bool, error)

	PrefixIterator(table Table, prefix []byte) (Iterator, error)

	// IteratorFrom iterates a table's keys at or after start, in key order.
	IteratorFrom(table Table, start []byte) (Iterator, error)
}

type WriteBatch interface {
	PutBatch(table Table, entries []KV) error

	DeleteBatch(table Table, keys [][]byte) error

	// DeleteRange deletes the keys from start up to end, which stays. It does not read them, so it
	// takes no longer for large values.
	DeleteRange(table Table, start, end []byte) error

	Commit() error
}

type Iterator interface {
	Next() bool

	Key() []byte

	Value() []byte

	// Err reports why iteration stopped, or nil if it reached the end. Next
	// returning false means "no more entries" *or* "iteration failed", and a
	// caller that treats those the same silently accepts a partial scan as a
	// complete one.
	Err() error

	Close()
}

type KV struct {
	Key   []byte
	Value []byte
}
