package api

import (
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// parseRoot reads 0x and 64 hex digits.
func parseRoot(text string) (root types.Root, ok bool) {
	digits, ok := strings.CutPrefix(text, "0x")
	if !ok || len(digits) != hex.EncodedLen(len(root)) {
		return root, false
	}
	_, err := hex.Decode(root[:], []byte(digits))
	return root, err == nil
}

// queryList returns the values of a query parameter, which may be repeated or have commas.
func queryList(r *http.Request, name string) (values []string) {
	for _, value := range r.URL.Query()[name] {
		for part := range strings.SplitSeq(value, ",") {
			if part != "" {
				values = append(values, part)
			}
		}
	}
	return values
}

// foundBlock is a block that a request names.
type foundBlock struct {
	root   types.Root
	parent types.Root
	slot   types.Slot
	signed *versioned.Block
	// canonical says that it is in the head's chain.
	canonical bool
	meta      map[string]any
}

// findRoot returns the block that an ID names: a root, a slot, head, finalized, justified or genesis.
func (a *api) findRoot(id string) (types.Root, error) {
	chain := a.Chain.Summary()
	switch id {
	case "head":
		return chain.Head, nil
	case "finalized":
		return chain.Finalized.Root, nil
	case "justified":
		return chain.Justified.Root, nil
	case "genesis":
		id = "0"
	}
	if root, ok := parseRoot(id); ok {
		return root, nil
	}
	slot, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return types.Root{}, badRequest("invalid block ID %q", id)
	}
	root, ok, err := a.Chain.CanonicalRoot(types.Slot(slot))
	if err != nil {
		return types.Root{}, err
	}
	if !ok {
		return types.Root{}, notFound("no block at slot %d", slot)
	}
	return root, nil
}

func (a *api) findBlock(id string) (*foundBlock, error) {
	root, err := a.findRoot(id)
	if err != nil {
		return nil, err
	}
	signed, err := a.Chain.Store.Block(root)
	if err != nil {
		return nil, err
	}
	if signed == nil {
		return nil, notFound("no block %x", root)
	}
	b := &foundBlock{root: root, parent: signed.Header().ParentRoot, slot: signed.Slot(), signed: signed}
	canonical, ok, err := a.Chain.CanonicalRoot(b.slot)
	if err != nil {
		return nil, err
	}
	b.canonical = ok && canonical == root
	b.meta = a.meta(b.slot, b.canonical)
	return b, nil
}

// meta says how settled what is of a slot is.
func (a *api) meta(slot types.Slot, canonical bool) map[string]any {
	chain := a.Chain.Summary()
	finalized := canonical && slot <= chain.FinalizedSlot
	return map[string]any{"execution_optimistic": chain.Optimistic && !finalized, "finalized": finalized}
}

func (a *api) forkAt(slot types.Slot) string {
	return a.config.ForkAt(types.Epoch(uint64(slot) / a.config.SlotsPerEpoch)).String()
}

func (a *api) genesis(*http.Request) (*answer, error) {
	version := a.config.ComputeForkVersion(0)
	return &answer{data: map[string]any{
		"genesis_time":            decimal(a.Chain.GenesisTimeMs / 1000),
		"genesis_validators_root": hexString(a.Chain.GenesisRoot[:]), "genesis_fork_version": hexString(version[:]),
	}}, nil
}

func (a *api) headerJSON(b *foundBlock) (map[string]any, error) {
	message := b.signed.Header()
	var err error
	var header lazy
	switch block := b.signed; {
	case block.Fulu != nil:
		message.BodyRoot, err = a.config.SSZ().HashTreeRoot(&block.Fulu.Message.Body)
		header = lazy{&heze.SignedBeaconBlockHeader{Message: message, Signature: block.Fulu.Signature}}
	case block.Gloas != nil:
		message.BodyRoot, err = a.config.SSZ().HashTreeRoot(&block.Gloas.Message.Body)
		header = lazy{&heze.SignedBeaconBlockHeader{Message: message, Signature: block.Gloas.Signature}}
	case block.Heze != nil:
		message.BodyRoot, err = a.config.SSZ().HashTreeRoot(&block.Heze.Message.Body)
		header = lazy{&heze.SignedBeaconBlockHeader{Message: message, Signature: block.Heze.Signature}}
	default:
		message.BodyRoot, err = a.config.SSZ().HashTreeRoot(&block.Izar.Message.Body)
		header = lazy{&izar.SignedBeaconBlockHeader{Message: message, Signature: block.Izar.Signature}}
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"root": hexString(b.root[:]), "canonical": b.canonical, "header": header}, nil
}

func (a *api) header(r *http.Request) (*answer, error) {
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	header, err := a.headerJSON(b)
	return &answer{data: header, meta: b.meta}, err
}

// headers returns the header of the head, or of the canonical block of a slot or with a parent.
func (a *api) headers(r *http.Request) (*answer, error) {
	id := "head"
	if slot := r.URL.Query().Get("slot"); slot != "" {
		if _, err := strconv.ParseUint(slot, 10, 64); err != nil {
			return nil, badRequest("invalid slot %q", slot)
		}
		id = slot
	}
	list, meta := []any{}, a.meta(0, false)
	parent := r.URL.Query().Get("parent_root")
	if parent != "" {
		root, ok := parseRoot(parent)
		if !ok {
			return nil, badRequest("invalid parent_root %q", parent)
		}
		child, ok, err := a.Chain.CanonicalChild(root)
		if err != nil {
			return nil, err
		}
		if !ok {
			return &answer{data: list, meta: meta}, nil
		}
		if id == "head" {
			id = hexString(child[:])
		}
		parent = hexString(root[:])
	}
	b, err := a.findBlock(id)
	if missing, ok := err.(httpError); ok && missing.status == http.StatusNotFound {
		return &answer{data: list, meta: meta}, nil
	}
	if err != nil {
		return nil, err
	}
	if parent == "" || parent == hexString(b.parent[:]) {
		header, err := a.headerJSON(b)
		if err != nil {
			return nil, err
		}
		list, meta = append(list, header), b.meta
	}
	return &answer{data: list, meta: meta}, nil
}

func (a *api) block(r *http.Request) (*answer, error) {
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	return a.container(b.signed.Value(), b.slot, b.meta)
}

// container answers with a container, in JSON or SSZ.
func (a *api) container(value any, slot types.Slot, meta map[string]any) (*answer, error) {
	return &answer{
		data: lazy{value}, meta: meta, fork: a.forkAt(slot),
		ssz: func() ([]byte, error) { return a.config.SSZ().MarshalSSZ(value) },
	}, nil
}

// lazy writes a container in the spec's JSON only once that is what the client gets.
type lazy struct{ container any }

func (l lazy) MarshalJSON() ([]byte, error) { return specjson.Marshal(l.container) }

func (a *api) blockRoot(r *http.Request) (*answer, error) {
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	return &answer{data: map[string]any{"root": hexString(b.root[:])}, meta: b.meta}, nil
}

func (a *api) blockAttestations(r *http.Request) (*answer, error) {
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	var attestations any
	switch block := b.signed; {
	case block.Fulu != nil:
		attestations = block.Fulu.Message.Body.Attestations
	case block.Gloas != nil:
		attestations = block.Gloas.Message.Body.Attestations
	case block.Heze != nil:
		attestations = block.Heze.Message.Body.Attestations
	default:
		attestations = block.Izar.Message.Body.Attestations
	}
	return &answer{data: lazy{attestations}, meta: b.meta, fork: a.forkAt(b.slot)}, nil
}

func (a *api) envelope(r *http.Request) (*answer, error) {
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	envelope, err := a.Chain.Store.Envelope(b.root)
	if err != nil {
		return nil, err
	}
	if envelope == nil {
		return nil, notFound("the payload of block %x is not here", b.root)
	}
	return a.container(envelope.Value(), b.slot, b.meta)
}
