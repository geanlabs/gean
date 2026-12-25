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

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
)

// interchange is a signing history in the format that clients share.
//
// https://eips.ethereum.org/EIPS/eip-8559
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
	UsedLeafRanges     []leafRange         `json:"used_leaf_ranges"`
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

const interchangeVersion = "6"

// Export writes the signing history in dir. It fails while a signer has it open. The keys must not sign
// here again if they go on to sign elsewhere.
func Export(dir string, w io.Writer) (err error) {
	h, err := openHistory(dir, nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	out := interchange{Data: []interchangeKey{}}
	out.Metadata.Version, out.Metadata.Root = interchangeVersion, "0x"+hex.EncodeToString(h.root[:])
	for _, publicKey := range h.keys() {
		r, err := h.get(publicKey)
		if err != nil {
			return err
		}
		k := interchangeKey{
			Pubkey:         "0x" + hex.EncodeToString(publicKey[:]),
			UsedLeafRanges: []leafRange{}, SignedBlocks: []signedBlock{}, SignedAttestations: []signedAttestation{},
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
	return json.NewEncoder(w).Encode(out)
}

func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

// Import adds a signing history to the one in dir, making that if there is none, and returns how many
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
	if in.Metadata.Version != interchangeVersion {
		return 0, fmt.Errorf("interchange format version %q, want %s", in.Metadata.Version, interchangeVersion)
	}
	var root types.Root
	if err := readHex(root[:], in.Metadata.Root); err != nil {
		return 0, fmt.Errorf("genesis validators root: %w", err)
	}
	if in.Data == nil {
		return 0, errors.New("no data")
	}
	records := map[xmss.PublicKey]record{}
	for i, k := range in.Data {
		var publicKey xmss.PublicKey
		if err := readHex(publicKey[:], k.Pubkey); err != nil {
			return 0, fmt.Errorf("key %d: %w", i, err)
		}
		r, err := k.record()
		if err != nil {
			return 0, fmt.Errorf("key %s: %w", k.Pubkey, err)
		}
		records[publicKey] = records[publicKey].merge(r)
	}

	h, err := openHistory(dir, &root)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	for publicKey, r := range records {
		known, err := h.get(publicKey)
		if err != nil && !errors.Is(err, ErrNoHistory) {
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
func (k *interchangeKey) record() (r record, err error) {
	if k.UsedLeafRanges == nil || k.SignedBlocks == nil || k.SignedAttestations == nil {
		return r, errors.New("used_leaf_ranges, signed_blocks or signed_attestations is missing")
	}
	if len(k.UsedLeafRanges) == 0 && len(k.SignedBlocks)+len(k.SignedAttestations) > 0 {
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
