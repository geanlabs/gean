package signer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/types"
)

// interchange is a signing history in the format that clients share. That of BLS keys is the same without leaves.
//
// https://eips.ethereum.org/EIPS/eip-8559
// https://eips.ethereum.org/EIPS/eip-3076
type interchange struct {
	Metadata struct {
		Version string `json:"interchange_format_version"`
		Root    string `json:"genesis_validators_root"`
	} `json:"metadata"`
	Data []interchangeKey `json:"data"`
}

type interchangeKey struct {
	Pubkey string `json:"pubkey"`
	// A list that is missing is nil, and refused: it is not the same as an empty one.
	UsedLeafRanges     []leafRange         `json:"used_leaf_ranges,omitzero"`
	SignedBlocks       []signedBlock       `json:"signed_blocks"`
	SignedAttestations []signedAttestation `json:"signed_attestations"`
}

type leafRange struct {
	First string `json:"first"`
	Last  string `json:"last"`
}

type signedBlock struct {
	Slot string `json:"slot"`
}

type signedAttestation struct {
	Source string `json:"source_epoch"`
	Target string `json:"target_epoch"`
}

// These are the versions of the format for XMSS and for BLS keys.
const (
	xmssVersion = "6"
	blsVersion  = "5"
)

// Exported is what Export wrote, and what it did not.
type Exported struct {
	Written int
	// Left is how many keys are of the other kind.
	Left int
	// Accepted is set if the history was once taken from a copy. The format has no place for what holds keys that are not
	// in it.
	Accepted bool
}

// Export writes the signing history in dir, of the XMSS or of the BLS keys. It fails if there are none to write, and while a signer has the history open. The keys must not
// sign here again if they go on to sign elsewhere.
func Export(dir string, w io.Writer, ofBLS bool) (e Exported, err error) {
	h, err := openHistory(dir, nil, false)
	if err != nil {
		return e, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	out := interchange{Data: []interchangeKey{}}
	size := xmssSize
	out.Metadata.Version, out.Metadata.Root = xmssVersion, "0x"+hex.EncodeToString(h.root[:])
	if ofBLS {
		size, out.Metadata.Version = blsSize, blsVersion
	}
	for _, publicKey := range h.keys() {
		if len(publicKey) != size {
			e.Left++
			continue
		}
		r, err := h.get(publicKey)
		if err != nil {
			return e, err
		}
		k := interchangeKey{
			Pubkey: "0x" + publicKey.String(), SignedBlocks: []signedBlock{}, SignedAttestations: []signedAttestation{},
		}
		if !ofBLS {
			k.UsedLeafRanges = []leafRange{}
		}
		if r.nextLeaf > 0 {
			k.UsedLeafRanges = append(k.UsedLeafRanges, leafRange{"0", decimal(r.nextLeaf - 1)})
		}
		if r.hasBlock {
			k.SignedBlocks = append(k.SignedBlocks, signedBlock{decimal(uint64(r.blockSlot))})
		}
		if r.hasAttestation {
			k.SignedAttestations = append(k.SignedAttestations, signedAttestation{decimal(uint64(r.source)), decimal(uint64(r.target))})
		}
		out.Data = append(out.Data, k)
	}
	if len(out.Data) == 0 {
		return e, fmt.Errorf("the history has none of these keys, and %d of the other kind", e.Left)
	}
	e.Written, e.Accepted = len(out.Data), h.floor != record{}
	return e, json.NewEncoder(w).Encode(out)
}

func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

// Import adds a signing history of XMSS or BLS keys to the one in dir, making that if there is none, and returns how many
// keys it was of. It fails while a signer has it open. A leaf below any used one counts as used.
func Import(dir string, data []byte) (keys int, err error) {
	var in interchange
	if !json.Valid(data) { // This also limits how deep checkNames goes.
		return 0, errors.New("not JSON")
	}
	if err := checkNames(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return 0, err
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return 0, err
	}
	size, ofBLS := xmssSize, in.Metadata.Version == blsVersion
	if ofBLS {
		size = blsSize
	} else if in.Metadata.Version != xmssVersion {
		return 0, fmt.Errorf("interchange format version %q, want %s for XMSS keys or %s for BLS keys", in.Metadata.Version, xmssVersion, blsVersion)
	}
	var root types.Root
	if err := readHex(root[:], in.Metadata.Root); err != nil {
		return 0, fmt.Errorf("genesis validators root: %w", err)
	}
	if in.Data == nil {
		return 0, errors.New("no data")
	}
	records := map[keyID]record{}
	for i, k := range in.Data {
		publicKey := make([]byte, size)
		if err := readHex(publicKey, k.Pubkey); err != nil {
			return 0, fmt.Errorf("key %d: %w", i, err)
		}
		r, err := k.record(ofBLS)
		if err != nil {
			return 0, fmt.Errorf("key %s: %w", k.Pubkey, err)
		}
		id := keyID(publicKey)
		records[id] = records[id].merge(r)
	}

	h, err := openHistory(dir, &root, false)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	for publicKey, r := range records {
		known, err := h.get(publicKey)
		if errors.Is(err, ErrNoHistory) {
			known, err = h.start(publicKey), nil
		}
		if err != nil {
			return 0, err
		}
		records[publicKey] = known.merge(r)
	}
	return len(records), h.put(records)
}

// checkNames reads a value, and refuses objects that have a name twice, in whatever case. Decoding takes the last of
// them, which would lose what the others say was signed.
func checkNames(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if token == json.Delim('{') {
			name, err := d.Token()
			if err != nil {
				return err
			}
			// Decoding ignores case like this.
			folded := strings.ToLower(strings.ToUpper(fmt.Sprint(name)))
			if seen[folded] {
				return fmt.Errorf("%q is there twice", name)
			}
			seen[folded] = true
		}
		if err := checkNames(d); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

// record returns the record of what a key signed.
func (k *interchangeKey) record(ofBLS bool) (r record, err error) {
	if k.SignedBlocks == nil || k.SignedAttestations == nil {
		return r, errors.New("signed_blocks or signed_attestations is missing")
	}
	switch {
	case ofBLS && k.UsedLeafRanges != nil:
		return r, errors.New("a BLS key has no used_leaf_ranges")
	case !ofBLS && k.UsedLeafRanges == nil:
		return r, errors.New("used_leaf_ranges is missing")
	case !ofBLS && len(k.UsedLeafRanges) == 0 && len(k.SignedBlocks)+len(k.SignedAttestations) > 0:
		return r, errors.New("it has signed, but has no used leaves")
	}
	for _, leaves := range k.UsedLeafRanges {
		first, err := readDecimal(leaves.First, 32)
		if err != nil {
			return r, err
		}
		last, err := readDecimal(leaves.Last, 32)
		if err != nil {
			return r, err
		}
		if first > last {
			return r, fmt.Errorf("leaves %d to %d", first, last)
		}
		r = r.merge(record{nextLeaf: last + 1})
	}
	for _, b := range k.SignedBlocks {
		slot, err := readDecimal(b.Slot, 64)
		if err != nil {
			return r, err
		}
		r = r.merge(record{hasBlock: true, blockSlot: types.Slot(slot)})
	}
	for _, a := range k.SignedAttestations {
		source, err := readDecimal(a.Source, 64)
		if err != nil {
			return r, err
		}
		target, err := readDecimal(a.Target, 64)
		if err != nil {
			return r, err
		}
		one, err := record{}.attestation(types.Epoch(source), types.Epoch(target))
		if err != nil {
			return r, err
		}
		r = r.merge(one)
	}
	return r, nil
}

func readDecimal(text string, bits int) (uint64, error) {
	n, err := strconv.ParseUint(text, 10, bits)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number of %d bits", text, bits)
	}
	return n, nil
}

func readHex(into []byte, text string) error {
	digits, ok := strings.CutPrefix(text, "0x")
	b, err := hex.DecodeString(digits)
	if !ok || err != nil || len(b) != len(into) {
		return fmt.Errorf("%q is not 0x and the hex of %d bytes", text, len(into))
	}
	copy(into, b)
	return nil
}
