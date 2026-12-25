package signer

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
)

var (
	// ErrSlashable is of a message that conflicts, or might, with one that the key signed.
	ErrSlashable = errors.New("refused, as signing it may get the validator slashed")
	// ErrNoHistory is of a key whose used leaves are not known.
	ErrNoHistory = errors.New("no signing history")
	// ErrSpent is of a key that has signed at its last leaf.
	ErrSpent = errors.New("the key has no leaf left")
)

// record is what a key has signed. Besides the leaves, it holds only the highest of each kind, so
// signing goes only forward, which is stricter than the slashing rules.
type record struct {
	// nextLeaf and all after it have not signed.
	nextLeaf uint64
	// blockSlot is the highest slot of a block, if there is one.
	hasBlock  bool
	blockSlot types.Slot
	// source and target are the highest epochs of attestations, if there is one.
	hasAttestation bool
	source, target types.Epoch
}

// block returns the record with a block of a slot.
func (r record) block(slot types.Slot) (record, error) {
	if r.hasBlock && slot <= r.blockSlot {
		return r, fmt.Errorf("%w: block of slot %d after one of slot %d", ErrSlashable, slot, r.blockSlot)
	}
	r.hasBlock, r.blockSlot = true, slot
	return r, nil
}

// attestation returns the record with an attestation.
func (r record) attestation(source, target types.Epoch) (record, error) {
	// No chain has such an attestation but at genesis, and its source would block the honest ones.
	if source > target || source == target && target != 0 {
		return r, fmt.Errorf("attestation from epoch %d to %d", source, target)
	}
	if r.hasAttestation && (target <= r.target || source < r.source) {
		return r, fmt.Errorf("%w: attestation from epoch %d to %d after epochs %d and %d", ErrSlashable, source, target, r.source, r.target)
	}
	r.hasAttestation, r.source, r.target = true, source, target
	return r, nil
}

// merge returns a record of what is in either.
func (r record) merge(o record) record {
	return record{
		nextLeaf: max(r.nextLeaf, o.nextLeaf),
		hasBlock: r.hasBlock || o.hasBlock, blockSlot: max(r.blockSlot, o.blockSlot),
		hasAttestation: r.hasAttestation || o.hasAttestation, source: max(r.source, o.source), target: max(r.target, o.target),
	}
}

const recordSize = 8 + 1 + 8 + 1 + 8 + 8

func (r record) encode() []byte {
	b := binary.BigEndian.AppendUint64(make([]byte, 0, recordSize), r.nextLeaf)
	b = append(b, flag(r.hasBlock))
	b = binary.BigEndian.AppendUint64(b, uint64(r.blockSlot))
	b = append(b, flag(r.hasAttestation))
	b = binary.BigEndian.AppendUint64(b, uint64(r.source))
	return binary.BigEndian.AppendUint64(b, uint64(r.target))
}

func flag(set bool) byte {
	if set {
		return 1
	}
	return 0
}

func decodeRecord(b []byte) (record, error) {
	if len(b) != recordSize || b[8] > 1 || b[17] > 1 {
		return record{}, fmt.Errorf("damaged signing history %x", b)
	}
	return record{
		nextLeaf: binary.BigEndian.Uint64(b),
		hasBlock: b[8] == 1, blockSlot: types.Slot(binary.BigEndian.Uint64(b[9:])),
		hasAttestation: b[17] == 1, source: types.Epoch(binary.BigEndian.Uint64(b[18:])), target: types.Epoch(binary.BigEndian.Uint64(b[26:])),
	}, nil
}

// history is the records of keys on one chain, and a file with them. The file is replaced as a whole and ends
// with a hash of the rest, so that damage never passes for an older history.
type history struct {
	dir string
	// held is the directory, locked. A lock on a file in it would be gone with the file.
	held    *os.File
	root    types.Root
	records map[xmss.PublicKey]record
	// failed is the error of a write, after which it is not known what is on disk.
	failed error
}

const (
	historyFile = "history"
	// markFile is there once there was a history.
	markFile = "initialized"
	// historyStart begins the file.
	historyStart = "gean signing history 1\n"
	entrySize    = len(xmss.PublicKey{}) + recordSize
)

// openHistory opens the history in a directory, making an empty one for the chain with a genesis validators root
// if there never was one. Without a root it opens only what is there. Nobody else can have it open.
func openHistory(dir string, root *types.Root) (_ *history, err error) {
	dir = filepath.Clean(dir)
	if root != nil {
		if err := makeDir(dir); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(filepath.Join(dir, historyFile)); err != nil {
		return nil, err
	}
	h := &history{dir: dir, records: map[xmss.PublicKey]record{}}
	if h.held, err = os.Open(dir); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.held.Close())
		}
	}()
	// This lock is of the open directory, so it holds whatever path or process others come by.
	if err := syscall.Flock(int(h.held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // Descriptors are small.
		return nil, fmt.Errorf("the signing history in %s is in use: %w", dir, err)
	}
	_, err = os.Stat(filepath.Join(dir, markFile))
	marked := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	encoded, err := os.ReadFile(filepath.Join(dir, historyFile))
	switch {
	case errors.Is(err, os.ErrNotExist) && marked:
		return nil, fmt.Errorf("the signing history in %s is lost: without it, keys that signed must not sign again", dir)
	case errors.Is(err, os.ErrNotExist) && root != nil:
		h.root = *root
		if err := h.save(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if err := h.decode(encoded); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, historyFile), err)
		}
		if root != nil && h.root != *root {
			return nil, fmt.Errorf("the signing history in %s is of the chain with genesis validators root %x, not %x", dir, h.root, *root)
		}
	}
	if !marked {
		if err := h.replace(markFile, []byte("There is a signing history.\n")); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// makeDir makes a directory that is still there after a crash.
func makeDir(dir string) error {
	parent := filepath.Dir(dir)
	if _, err := os.Stat(parent); errors.Is(err, os.ErrNotExist) {
		if err := makeDir(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDir(parent)
}

// syncDir puts the names in a directory on disk.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (h *history) close() error { return h.held.Close() }

// get returns the record of a key, or ErrNoHistory.
func (h *history) get(key xmss.PublicKey) (record, error) {
	r, ok := h.records[key]
	if !ok {
		return r, fmt.Errorf("%w of key %x", ErrNoHistory, key)
	}
	return r, nil
}

// put replaces records, and returns once they are on disk. After an error the history takes no more.
func (h *history) put(records map[xmss.PublicKey]record) error {
	if h.failed != nil {
		return h.failed
	}
	maps.Copy(h.records, records)
	if err := h.save(); err != nil {
		h.failed = fmt.Errorf("save the signing history: %w", err)
	}
	return h.failed
}

func (h *history) save() error { return h.replace(historyFile, h.encode()) }

// replace writes a file. A crash leaves the old one or the new one.
func (h *history) replace(name string, content []byte) error {
	// Another signer may be using a directory that took this one's place.
	held, err := h.held.Stat()
	if err != nil {
		return err
	}
	if now, err := os.Stat(h.dir); err != nil || !os.SameFile(held, now) {
		return errors.Join(fmt.Errorf("the directory %s was moved while in use", h.dir), err)
	}
	path := filepath.Join(h.dir, name)
	f, err := os.OpenFile(path+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	return h.held.Sync()
}

func (h *history) encode() []byte {
	b := append([]byte(historyStart), h.root[:]...)
	for _, key := range h.keys() {
		b = append(append(b, key[:]...), h.records[key].encode()...)
	}
	sum := sha256.Sum256(b)
	return append(b, sum[:]...)
}

func (h *history) decode(b []byte) error {
	size := len(b) - len(historyStart) - len(h.root) - sha256.Size
	if size < 0 || size%entrySize != 0 {
		return errors.New("damaged signing history")
	}
	content := b[:len(b)-sha256.Size]
	if sha256.Sum256(content) != [sha256.Size]byte(b[len(content):]) || !strings.HasPrefix(string(content), historyStart) {
		return errors.New("damaged signing history")
	}
	content = content[len(historyStart):]
	h.root = types.Root(content[:len(h.root)])
	for entry := range slices.Chunk(content[len(h.root):], entrySize) {
		r, err := decodeRecord(entry[len(xmss.PublicKey{}):])
		if err != nil {
			return err
		}
		h.records[xmss.PublicKey(entry[:len(xmss.PublicKey{})])] = r
	}
	return nil
}

// keys returns the keys with a record, in order.
func (h *history) keys() []xmss.PublicKey {
	return slices.SortedFunc(maps.Keys(h.records), func(a, b xmss.PublicKey) int { return bytes.Compare(a[:], b[:]) })
}
