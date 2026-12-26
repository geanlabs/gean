// Package types holds the containers of lean Ethereum and the arithmetic of its slots.
//
// Containers hold their parts by value, so a decoded one is always complete.
package types

//go:generate go tool dynssz-gen -config generate.yaml -legacy -without-dynamic-expressions -remove

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/common/hexutil"
)

const (
	HistoricalRootsLimit   = 1 << 18
	ValidatorRegistryLimit = 1 << 12

	// MaxAttestationsData is how many distinct AttestationData a block may carry.
	MaxAttestationsData = 8
)

type (
	Slot           uint64
	ValidatorIndex uint64

	Root      [32]byte
	Pubkey    [32]byte
	Signature [1208]byte
)

func (r Root) MarshalText() ([]byte, error) { return hexutil.Bytes(r[:]).MarshalText() }
func (r *Root) UnmarshalText(text []byte) error {
	return hexutil.UnmarshalFixedText("Root", text, r[:])
}
func (p Pubkey) MarshalText() ([]byte, error) { return hexutil.Bytes(p[:]).MarshalText() }
func (p *Pubkey) UnmarshalText(text []byte) error {
	return hexutil.UnmarshalFixedText("Pubkey", text, p[:])
}
func (s Signature) MarshalText() ([]byte, error) { return hexutil.Bytes(s[:]).MarshalText() }
func (s *Signature) UnmarshalText(text []byte) error {
	return hexutil.UnmarshalFixedText("Signature", text, s[:])
}

type Checkpoint struct {
	Root Root `json:"root"`
	Slot Slot `json:"slot"`
}

type AttestationData struct {
	Slot   Slot       `json:"slot"`
	Head   Checkpoint `json:"head"`
	Target Checkpoint `json:"target"`
	Source Checkpoint `json:"source"`
}

type Attestation struct {
	ValidatorIndex ValidatorIndex  `json:"validator_index"`
	Data           AttestationData `json:"data"`
}

type SignedAttestation struct {
	ValidatorIndex ValidatorIndex  `json:"validator_index"`
	Data           AttestationData `json:"data"`
	Signature      Signature       `json:"signature"`
}

type AggregatedAttestation struct {
	AggregationBits Bitlist         `json:"aggregation_bits" ssz-type:"bitlist" ssz-max:"4096"`
	Data            AttestationData `json:"data"`
}

// SingleMessageAggregate proves that every participant signed one message.
type SingleMessageAggregate struct {
	Participants Bitlist       `json:"participants" ssz-type:"bitlist" ssz-max:"4096"`
	Proof        hexutil.Bytes `json:"proof" ssz-max:"524288"`
}

type SignedAggregatedAttestation struct {
	Data  AttestationData        `json:"data"`
	Proof SingleMessageAggregate `json:"proof"`
}

type BlockHeader struct {
	Slot          Slot           `json:"slot"`
	ProposerIndex ValidatorIndex `json:"proposer_index"`
	ParentRoot    Root           `json:"parent_root"`
	StateRoot     Root           `json:"state_root"`
	BodyRoot      Root           `json:"body_root"`
}

type BlockBody struct {
	Attestations []AggregatedAttestation `json:"attestations" ssz-max:"4096"`
}

type Block struct {
	Slot          Slot           `json:"slot"`
	ProposerIndex ValidatorIndex `json:"proposer_index"`
	ParentRoot    Root           `json:"parent_root"`
	StateRoot     Root           `json:"state_root"`
	Body          BlockBody      `json:"body"`
}

// MultiMessageAggregate proves all of a block's signatures: those of its attestations and its
// proposer's.
type MultiMessageAggregate struct {
	Proof hexutil.Bytes `json:"proof" ssz-max:"524288"`
}

type SignedBlock struct {
	Block Block                 `json:"block"`
	Proof MultiMessageAggregate `json:"proof"`
}

type Validator struct {
	AttestationPubkey Pubkey         `json:"attestation_pubkey"`
	ProposalPubkey    Pubkey         `json:"proposal_pubkey"`
	Index             ValidatorIndex `json:"index"`
}

type Config struct {
	GenesisTime uint64 `json:"genesis_time"`
}

type State struct {
	Config            Config      `json:"config"`
	Slot              Slot        `json:"slot"`
	LatestBlockHeader BlockHeader `json:"latest_block_header"`
	LatestJustified   Checkpoint  `json:"latest_justified"`
	LatestFinalized   Checkpoint  `json:"latest_finalized"`
	// HistoricalBlockHashes has the root of the block at each slot, or zero where there is none.
	HistoricalBlockHashes []Root `json:"historical_block_hashes" ssz-max:"262144"`
	// JustifiedSlots starts at the slot after the finalized one.
	JustifiedSlots Bitlist     `json:"justified_slots" ssz-type:"bitlist" ssz-max:"262144"`
	Validators     []Validator `json:"validators" ssz-max:"4096"`
	// JustificationsRoots are the targets with votes but no justification yet, in order.
	// JustificationsValidators has a bit for each validator, for each of them in turn.
	JustificationsRoots      []Root  `json:"justifications_roots" ssz-max:"262144"`
	JustificationsValidators Bitlist `json:"justifications_validators" ssz-type:"bitlist" ssz-max:"1073741824"`
}

// CheckValidators returns an error unless each validator is at the place its index says. Decoding
// does not check that, so a state that did not come from gean's own transition needs it.
func (s *State) CheckValidators() error {
	for i := range s.Validators {
		if uint64(s.Validators[i].Index) != uint64(i) {
			return fmt.Errorf("validator %d has index %d", i, s.Validators[i].Index)
		}
	}
	return nil
}

// Copy returns a copy of s that shares no memory with it.
func (s *State) Copy() *State {
	c := *s
	c.HistoricalBlockHashes = slices.Clone(s.HistoricalBlockHashes)
	c.JustifiedSlots = slices.Clone(s.JustifiedSlots)
	c.Validators = slices.Clone(s.Validators)
	c.JustificationsRoots = slices.Clone(s.JustificationsRoots)
	c.JustificationsValidators = slices.Clone(s.JustificationsValidators)
	return &c
}

type BlocksByRootRequest struct {
	Roots []Root `ssz-max:"1024"`
}

type BlocksByRangeRequest struct {
	StartSlot Slot
	Count     uint64
}

type Status struct {
	Finalized Checkpoint
	Head      Checkpoint
}

// ParsePubkey reads a key in hex, which may start with 0x: tools write lean's files both ways.
func ParsePubkey(text string) (p Pubkey, err error) {
	return p, p.UnmarshalText([]byte("0x" + strings.TrimPrefix(text, "0x")))
}
