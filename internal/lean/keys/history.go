package keys

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// history has the last message that each key signed. It is on disk before the signature is made, so
// that a node that stopped, or lost power, does not sign another one at that slot.
type history struct {
	dir string

	mu      sync.Mutex
	last    map[leaves]signed
	unsaved bool // last has what the disk has not
}

// leaves names the part of a key that must not sign twice. Keys made from one seed for different slots
// have other roots, the first half of a public key, but share this second half and what they sign with.
type leaves [16]byte

func leavesOf(key types.Pubkey) leaves { return leaves(key[16:]) }

func (l leaves) MarshalText() ([]byte, error) { return hexutil.Bytes(l[:]).MarshalText() }
func (l *leaves) UnmarshalText(text []byte) error {
	return hexutil.UnmarshalFixedText("key", text, l[:])
}

type signed struct {
	Slot    types.Slot `json:"slot"`
	Message types.Root `json:"message"`
}

func openHistory(dir string) (*history, error) {
	h := &history{dir: dir, last: make(map[leaves]signed)}
	data, err := os.ReadFile(h.path())
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &h.last); err != nil {
		return nil, fmt.Errorf("%s: %w", h.path(), err)
	}
	if h.last == nil {
		return nil, fmt.Errorf("%s has no history", h.path())
	}
	for key, last := range h.last {
		if last.Message == (types.Root{}) {
			return nil, fmt.Errorf("%s does not say what key %x signed", h.path(), key)
		}
	}
	// It may have been read before the disk had it, if the node stopped while it saved.
	h.unsaved = true
	return h, nil
}

func (h *history) path() string { return filepath.Join(h.dir, "signed.json") }

// add returns nil for each key that may sign message at slot, and has noted that it does.
func (h *history) add(keys []*xmss.Key, slot types.Slot, message types.Root) []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	errs := make([]error, len(keys))
	next := signed{Slot: slot, Message: message}
	for i, key := range keys {
		id := leavesOf(key.Public())
		last, ok := h.last[id]
		first, end := key.Slots()
		switch {
		case slot < first || slot > end:
			// Noted, it would stop the key from signing at the slots it has.
			errs[i] = fmt.Errorf("key has slots %d to %d, not %d", first, end, slot)
		case !ok || last.Slot < slot:
			h.last[id] = next
			h.unsaved = true
		case last != next:
			errs[i] = fmt.Errorf("refused to sign at slot %d: the key has signed another message at slot %d", slot, last.Slot)
		}
	}
	if !h.unsaved {
		return errs
	}
	if err := h.save(); err != nil {
		for i := range errs {
			errs[i] = errors.Join(errs[i], fmt.Errorf("save the history of signatures: %w", err))
		}
		return errs
	}
	h.unsaved = false
	return errs
}

func (h *history) save() (err error) {
	data, err := json.Marshal(h.last)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(h.dir, "signed-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), h.path()); err != nil {
		return err
	}
	dir, err := os.Open(h.dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
