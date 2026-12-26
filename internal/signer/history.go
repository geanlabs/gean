package signer

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

var (
	// ErrSlashable is of a message that conflicts, or might, with one that the key signed.
	ErrSlashable = errors.New("refused, as signing it may get the validator slashed")
	// ErrNoHistory is of a key whose used leaves are not known.
	ErrNoHistory = errors.New("no signing history")
	// ErrCopied is of a history that was put back from a copy, which lacks what was signed after that was made.
	ErrCopied = errors.New("the signing history is not in the file it was written to, so it may be an old copy")
	// ErrSpent is of a key that has signed at its last leaf.
	ErrSpent = errors.New("the key has no leaf left")
)

// keyID is a public key: the 40 bytes of an XMSS key, or the 48 of a BLS key.
type keyID string

func (id keyID) String() string { return hex.EncodeToString([]byte(id)) }

const (
	xmssSize = len(xmss.PublicKey{})
	blsSize  = len(types.BLSPubkey{})
)

// record is what a key has signed. Besides the leaves, it holds only the highest of each kind, so
// signing goes only forward, which is stricter than the slashing rules.
type record struct {
	// nextLeaf and all after it have not signed. It stays 0 for a BLS key.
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

// with returns the record with an object, given as a pointer to its container. It stays the same with one that cannot
// get a validator slashed.
func (r record) with(object any) (record, error) {
	switch o := object.(type) {
	case *fulu.BeaconBlock:
		return r.block(o.Slot)
	case *gloas.BeaconBlock:
		return r.block(o.Slot)
	case *heze.BeaconBlock:
		return r.block(o.Slot)
	case *izar.BeaconBlock:
		return r.block(o.Slot)
	case *izar.AttestationData:
		return r.attestation(o.Source.Epoch, o.Target.Epoch)
	}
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
// with a hash of the rest, so that damage never passes for an older history. It has the time at which it was made itself,
// so that a copy does not pass for it. What keeps that time goes unnoticed: a disk that is put back as a whole, and a file
// that was linked or moved away and then moved back.
type history struct {
	dir string
	// held is the directory, locked. A lock on a file in it would be gone with the file.
	held    *os.File
	root    types.Root
	records map[keyID]record
	// floor is what a key without a record may have signed, as it may have come after a copy was made that was put back.
	floor record
	// failed is the error of a write, after which it is not known what is on disk.
	failed error
}

const (
	historyFile = "history"
	// markFile is there once there was a history.
	markFile = "initialized"
	// historyStart begins the file.
	historyStart = "gean signing history 3\n"
)

// openHistory opens the history in a directory, making an empty one for the chain with a genesis validators root
// if there never was one. Without a root it opens only what is there. Nobody else can have it open. It refuses a copy unless
// the caller takes one.
func openHistory(dir string, root *types.Root, takeCopy bool) (_ *history, err error) {
	dir = filepath.Clean(dir)
	if root != nil {
		if err := makeDir(dir); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(filepath.Join(dir, historyFile)); err != nil {
		return nil, err
	}
	h := &history{dir: dir, records: map[keyID]record{}}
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

	encoded, made, err := readFile(filepath.Join(dir, historyFile))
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
		madeThen, err := h.decode(encoded)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, historyFile), err)
		}
		if made != madeThen && !takeCopy {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, historyFile), ErrCopied)
		}
		if root != nil && h.root != *root {
			return nil, fmt.Errorf("the signing history in %s is of the chain with genesis validators root %x, not %x", dir, h.root, *root)
		}
	}
	if !marked {
		if err := h.replace(markFile, func(uint64) []byte { return []byte("There is a signing history.\n") }); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// readFile returns what is in a file, and when that was made.
func readFile(path string) (content []byte, made uint64, err error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, 0, err
	}
	content, err = io.ReadAll(f)
	return content, created(f), errors.Join(err, f.Close())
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

// AcceptCopy makes the history in dir, which was put back from a copy, one to sign with, and returns how many keys it has.
// No XMSS key that signed here may have done so at firstUnusedLeaf or after it, and no key at all after lastEpoch. The keys
// sign only past both, and so do those that come later, as the copy may lack them.
func AcceptCopy(c *types.Config, dir string, firstUnusedLeaf uint64, lastEpoch types.Epoch) (keys int, err error) {
	h, err := openHistory(dir, nil, true)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	// Any vote so far has its source before its target, so it surrounds none after this one, nor the other way around.
	h.floor = h.floor.merge(record{
		nextLeaf: firstUnusedLeaf,
		hasBlock: true, blockSlot: types.Slot((uint64(lastEpoch)+1)*c.SlotsPerEpoch - 1),
		hasAttestation: true, source: max(lastEpoch, 1) - 1, target: lastEpoch,
	})
	accepted := map[keyID]record{}
	for id, r := range h.records {
		if accepted[id] = r.merge(h.start(id)); accepted[id] != h.start(id) {
			return 0, fmt.Errorf("key %s has signed after epoch %d, or at leaf %d or after it", id, lastEpoch, firstUnusedLeaf)
		}
	}
	return len(accepted), h.put(accepted)
}

// start returns the record that a key without one starts with.
func (h *history) start(key keyID) record {
	r := h.floor
	if len(key) == blsSize {
		r.nextLeaf = 0
	}
	return r
}

func (h *history) close() error { return h.held.Close() }

// get returns the record of a key, or ErrNoHistory.
func (h *history) get(key keyID) (record, error) {
	r, ok := h.records[key]
	if !ok {
		return r, fmt.Errorf("%w of key %s", ErrNoHistory, key)
	}
	return r, nil
}

// put replaces records, and returns once they are on disk. After an error the history takes no more.
func (h *history) put(records map[keyID]record) error {
	if h.failed != nil {
		return h.failed
	}
	maps.Copy(h.records, records)
	if err := h.save(); err != nil {
		h.failed = fmt.Errorf("save the signing history: %w", err)
	}
	return h.failed
}

func (h *history) save() error { return h.replace(historyFile, h.encode) }

// replace writes a file, whose content may have the time at which the file was made. A crash leaves the old one or the new
// one.
func (h *history) replace(name string, content func(made uint64) []byte) error {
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
	_, err = f.Write(content(created(f)))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	return h.held.Sync()
}

func (h *history) encode(made uint64) []byte {
	b := binary.BigEndian.AppendUint64([]byte(historyStart), made)
	b = append(append(b, h.root[:]...), h.floor.encode()...)
	for _, key := range h.keys() {
		b = append(append(append(b, byte(len(key))), key...), h.records[key].encode()...) //nolint:gosec // A key has 48 bytes at most.
	}
	sum := sha256.Sum256(b)
	return append(b, sum[:]...)
}

// decode reads what encode wrote, and returns when that file was made.
func (h *history) decode(b []byte) (made uint64, err error) {
	damaged := errors.New("damaged signing history")
	if len(b) < sha256.Size {
		return 0, damaged
	}
	content := b[:len(b)-sha256.Size]
	if sha256.Sum256(content) != [sha256.Size]byte(b[len(content):]) {
		return 0, damaged
	}
	content, ok := bytes.CutPrefix(content, []byte(historyStart))
	if !ok {
		return 0, errors.New("the signing history has the format of another version of gean: export it with that one, both kinds of keys if it has them, and import it with this one into a new data directory")
	}
	if len(content) < 8+len(h.root)+recordSize {
		return 0, damaged
	}
	made, content = binary.BigEndian.Uint64(content), content[8:]
	h.root, content = types.Root(content), content[len(h.root):]
	if h.floor, err = decodeRecord(content[:recordSize]); err != nil {
		return 0, err
	}
	content = content[recordSize:]
	for len(content) > 0 {
		size := int(content[0])
		if size != xmssSize && size != blsSize || len(content) < 1+size+recordSize {
			return 0, damaged
		}
		key := keyID(content[1 : 1+size])
		r, err := decodeRecord(content[1+size : 1+size+recordSize])
		if err != nil {
			return 0, err
		}
		h.records[key], content = r, content[1+size+recordSize:]
	}
	return made, nil
}

// keys returns the keys with a record, in order.
func (h *history) keys() []keyID { return slices.Sorted(maps.Keys(h.records)) }
