// Package versioned holds a container as whichever fork it is of. One field of each type here is set. The BLS field of a
// type is what the forks before Izar have in common.
package versioned

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// State is a beacon state.
type State struct {
	Fulu  *fulu.BeaconState
	Gloas *gloas.BeaconState
	Heze  *heze.BeaconState
	Izar  *izar.BeaconState
}

// Block is a signed block.
type Block struct {
	Fulu  *fulu.SignedBeaconBlock
	Gloas *gloas.SignedBeaconBlock
	Heze  *heze.SignedBeaconBlock
	Izar  *izar.SignedBeaconBlock
}

// Envelope is a signed execution payload envelope.
type Envelope struct {
	Gloas *gloas.SignedExecutionPayloadEnvelope
	Heze  *heze.SignedExecutionPayloadEnvelope
	Izar  *izar.SignedExecutionPayloadEnvelope
}

// Attestation is an aggregate, as blocks have it.
type Attestation struct {
	BLS  *heze.Attestation
	Izar *izar.Attestation
}

// AttesterSlashing is two attestations that conflict.
type AttesterSlashing struct {
	BLS  *heze.AttesterSlashing
	Izar *izar.AttesterSlashing
}

// PayloadAttestationMessage is the vote of a member of a payload timeliness committee.
type PayloadAttestationMessage struct {
	BLS  *heze.PayloadAttestationMessage
	Izar *izar.PayloadAttestationMessage
}

// SingleAttestation is the vote of one validator, as gossip has it.
type SingleAttestation struct {
	BLS  *heze.SingleAttestation
	Izar *izar.SingleAttestation
}

// ProposerSlashing is two blocks of a proposer that conflict.
type ProposerSlashing struct {
	BLS  *heze.ProposerSlashing
	Izar *izar.ProposerSlashing
}

// Bid is a builder's bid with its signature.
type Bid struct {
	BLS  *heze.SignedExecutionPayloadBid
	Izar *izar.SignedExecutionPayloadBid
}

// Preferences are what a proposer wants of the payload that builders make for it, with its signature.
type Preferences struct {
	BLS  *heze.SignedProposerPreferences
	Izar *izar.SignedProposerPreferences
}

func forkAt(c *types.Config, slot types.Slot) types.Fork {
	return c.ForkAt(types.Epoch(uint64(slot) / c.SlotsPerEpoch))
}

func unsupported(fork types.Fork) error { return fmt.Errorf("gean does not run %s", fork) }

// NewState returns an empty state of a fork, to decode into.
func NewState(fork types.Fork) (*State, error) {
	switch fork {
	case types.Fulu:
		return &State{Fulu: new(fulu.BeaconState)}, nil
	case types.Gloas:
		return &State{Gloas: new(gloas.BeaconState)}, nil
	case types.Heze:
		return &State{Heze: new(heze.BeaconState)}, nil
	case types.Izar:
		return &State{Izar: new(izar.BeaconState)}, nil
	}
	return nil, unsupported(fork)
}

// NewBlock returns an empty block of a fork, to decode into. What decodes one of Fulu or Gloas has to call
// CheckLimits on its body.
func NewBlock(fork types.Fork) (*Block, error) {
	switch fork {
	case types.Fulu:
		return &Block{Fulu: new(fulu.SignedBeaconBlock)}, nil
	case types.Gloas:
		return &Block{Gloas: new(gloas.SignedBeaconBlock)}, nil
	case types.Heze:
		return &Block{Heze: new(heze.SignedBeaconBlock)}, nil
	case types.Izar:
		return &Block{Izar: new(izar.SignedBeaconBlock)}, nil
	}
	return nil, unsupported(fork)
}

// NewEnvelope returns an empty envelope of a fork, to decode into.
func NewEnvelope(fork types.Fork) (*Envelope, error) {
	switch fork {
	case types.Gloas:
		return &Envelope{Gloas: new(gloas.SignedExecutionPayloadEnvelope)}, nil
	case types.Heze:
		return &Envelope{Heze: new(heze.SignedExecutionPayloadEnvelope)}, nil
	case types.Izar:
		return &Envelope{Izar: new(izar.SignedExecutionPayloadEnvelope)}, nil
	}
	return nil, unsupported(fork)
}

// DecodeState reads the SSZ encoding of the post state of a block of slot.
func DecodeState(c *types.Config, slot types.Slot, data []byte) (*State, error) {
	s, err := NewState(forkAt(c, slot))
	if err != nil {
		return nil, err
	}
	return s, c.SSZ().UnmarshalSSZ(s.Value(), data)
}

// DecodeBlock reads the SSZ encoding of a block of slot.
func DecodeBlock(c *types.Config, slot types.Slot, data []byte) (*Block, error) {
	b, err := UnmarshalBlock(c, forkAt(c, slot), data)
	if err == nil && b.Slot() != slot {
		return nil, fmt.Errorf("block of slot %d, want %d", b.Slot(), slot)
	}
	return b, err
}

// DecodeUnknownBlock reads the SSZ encoding of a block whose slot is not known.
func DecodeUnknownBlock(c *types.Config, data []byte) (*Block, error) {
	// In all forks, it starts with the offset of its message, and that with its slot.
	if len(data) >= 4 {
		if at := uint64(binary.LittleEndian.Uint32(data)); at+8 <= uint64(len(data)) {
			return UnmarshalBlock(c, forkAt(c, types.Slot(binary.LittleEndian.Uint64(data[at:]))), data)
		}
	}
	return nil, errors.New("the block has no slot")
}

// UnmarshalBlock reads the SSZ encoding of a block of a fork.
func UnmarshalBlock(c *types.Config, fork types.Fork, data []byte) (*Block, error) {
	b, err := NewBlock(fork)
	if err != nil {
		return nil, err
	}
	if err := c.SSZ().UnmarshalSSZ(b.Value(), data); err != nil {
		return nil, err
	}
	switch {
	case b.Fulu != nil:
		err = b.Fulu.Message.Body.CheckLimits()
	case b.Gloas != nil:
		err = b.Gloas.Message.Body.CheckLimits()
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// DecodeEnvelope reads the SSZ encoding of the envelope of a block of slot.
func DecodeEnvelope(c *types.Config, slot types.Slot, data []byte) (*Envelope, error) {
	return UnmarshalEnvelope(c, forkAt(c, slot), data)
}

// UnmarshalEnvelope reads the SSZ encoding of an envelope of a fork.
func UnmarshalEnvelope(c *types.Config, fork types.Fork, data []byte) (*Envelope, error) {
	e, err := NewEnvelope(fork)
	if err != nil {
		return nil, err
	}
	if err := c.SSZ().UnmarshalSSZ(e.Value(), data); err != nil {
		return nil, err
	}
	return e, nil
}

// BlockOf returns the block that a pointer to a fork's container is of, or nil if it is to anything else.
func BlockOf(container any) *Block {
	switch m := container.(type) {
	case *fulu.SignedBeaconBlock:
		return &Block{Fulu: m}
	case *gloas.SignedBeaconBlock:
		return &Block{Gloas: m}
	case *heze.SignedBeaconBlock:
		return &Block{Heze: m}
	case *izar.SignedBeaconBlock:
		return &Block{Izar: m}
	}
	return nil
}

// EnvelopeOf is BlockOf for an envelope.
func EnvelopeOf(container any) *Envelope {
	switch m := container.(type) {
	case *gloas.SignedExecutionPayloadEnvelope:
		return &Envelope{Gloas: m}
	case *heze.SignedExecutionPayloadEnvelope:
		return &Envelope{Heze: m}
	case *izar.SignedExecutionPayloadEnvelope:
		return &Envelope{Izar: m}
	}
	return nil
}

// Fork returns the fork that the state is of.
func (s *State) Fork() types.Fork {
	switch {
	case s.Fulu != nil:
		return types.Fulu
	case s.Gloas != nil:
		return types.Gloas
	case s.Heze != nil:
		return types.Heze
	}
	return types.Izar
}

// Value returns the pointer to the container, to encode or to hash.
func (s *State) Value() any {
	switch {
	case s.Fulu != nil:
		return s.Fulu
	case s.Gloas != nil:
		return s.Gloas
	case s.Heze != nil:
		return s.Heze
	}
	return s.Izar
}

// AsHeze returns a state of Heze, or what Heze has of one of an earlier fork, to read. It returns nil for a state of Izar.
func (s *State) AsHeze() *heze.BeaconState {
	if s.Fulu != nil {
		return s.Fulu.Heze()
	}
	if s.Gloas != nil {
		return s.Gloas.Heze()
	}
	return s.Heze
}

// ValidatorList returns what is the same for two states only if they hold one list of validators together.
func (s *State) ValidatorList() any {
	if s.Izar != nil {
		return first(s.Izar.Validators)
	}
	return first(s.AsHeze().Validators)
}

func first[T any](list []T) *T {
	if len(list) == 0 {
		return nil
	}
	return &list[0]
}

// Slot returns the state's slot.
func (s *State) Slot() types.Slot {
	switch {
	case s.Fulu != nil:
		return s.Fulu.Slot
	case s.Gloas != nil:
		return s.Gloas.Slot
	case s.Heze != nil:
		return s.Heze.Slot
	}
	return s.Izar.Slot
}

// GenesisTime returns the Unix time of slot 0.
func (s *State) GenesisTime() uint64 {
	switch {
	case s.Fulu != nil:
		return s.Fulu.GenesisTime
	case s.Gloas != nil:
		return s.Gloas.GenesisTime
	case s.Heze != nil:
		return s.Heze.GenesisTime
	}
	return s.Izar.GenesisTime
}

// GenesisValidatorsRoot returns the root that sets the network apart from others.
func (s *State) GenesisValidatorsRoot() types.Root {
	switch {
	case s.Fulu != nil:
		return s.Fulu.GenesisValidatorsRoot
	case s.Gloas != nil:
		return s.Gloas.GenesisValidatorsRoot
	case s.Heze != nil:
		return s.Heze.GenesisValidatorsRoot
	}
	return s.Izar.GenesisValidatorsRoot
}

// ForkVersion returns the version of the fork that the state says it is of.
func (s *State) ForkVersion() types.Version {
	switch {
	case s.Fulu != nil:
		return s.Fulu.Fork.CurrentVersion
	case s.Gloas != nil:
		return s.Gloas.Fork.CurrentVersion
	case s.Heze != nil:
		return s.Heze.Fork.CurrentVersion
	}
	return s.Izar.Fork.CurrentVersion
}

// Checkpoints returns the current justified checkpoint and the finalized one.
func (s *State) Checkpoints() (justified, finalized izar.Checkpoint) {
	switch {
	case s.Fulu != nil:
		return s.Fulu.CurrentJustifiedCheckpoint, s.Fulu.FinalizedCheckpoint
	case s.Gloas != nil:
		return s.Gloas.CurrentJustifiedCheckpoint, s.Gloas.FinalizedCheckpoint
	case s.Heze != nil:
		return s.Heze.CurrentJustifiedCheckpoint, s.Heze.FinalizedCheckpoint
	}
	return s.Izar.CurrentJustifiedCheckpoint, s.Izar.FinalizedCheckpoint
}

// EffectiveBalance returns the effective balance of a validator, or 0 for one that the state does not have.
func (s *State) EffectiveBalance(index types.ValidatorIndex) types.Gwei {
	if s.Izar != nil {
		if uint64(index) < uint64(len(s.Izar.Validators)) {
			return s.Izar.Validators[index].EffectiveBalance
		}
		return 0
	}
	if validators := s.AsHeze().Validators; uint64(index) < uint64(len(validators)) {
		return validators[index].EffectiveBalance
	}
	return 0
}

// LatestBlockHash returns the hash of the last payload that the chain builds on.
func (s *State) LatestBlockHash() types.Hash32 {
	if s.Izar != nil {
		return s.Izar.LatestBlockHash
	}
	return s.AsHeze().LatestBlockHash
}

// RandaoMixes returns the mixes of the last epochs, which are not to be changed.
func (s *State) RandaoMixes() [][32]byte {
	if s.Izar != nil {
		return s.Izar.RandaoMixes
	}
	return s.AsHeze().RandaoMixes
}

// GasLimit returns that of the payload that the state's latest block has or commits to.
func (s *State) GasLimit() uint64 {
	if s.Fulu != nil {
		return s.Fulu.LatestExecutionPayloadHeader.GasLimit
	}
	return s.LatestBid().GasLimit
}

// LatestBid returns the bid that the state's latest block has, or nil for a state of Fulu.
func (s *State) LatestBid() *izar.ExecutionPayloadBid {
	switch {
	case s.Fulu != nil:
		return nil
	case s.Gloas != nil:
		return &s.Gloas.LatestExecutionPayloadBid
	case s.Heze != nil:
		return &s.Heze.LatestExecutionPayloadBid
	}
	return &s.Izar.LatestExecutionPayloadBid
}

// Value returns the pointer to the signed block, to encode.
func (b *Block) Value() any {
	switch {
	case b.Fulu != nil:
		return b.Fulu
	case b.Gloas != nil:
		return b.Gloas
	case b.Heze != nil:
		return b.Heze
	}
	return b.Izar
}

// Fork returns the fork that the block is of.
func (b *Block) Fork() types.Fork {
	switch {
	case b.Fulu != nil:
		return types.Fulu
	case b.Gloas != nil:
		return types.Gloas
	case b.Heze != nil:
		return types.Heze
	}
	return types.Izar
}

// Message returns the pointer to the block without its signature, to hash.
func (b *Block) Message() any {
	switch {
	case b.Fulu != nil:
		return &b.Fulu.Message
	case b.Gloas != nil:
		return &b.Gloas.Message
	case b.Heze != nil:
		return &b.Heze.Message
	}
	return &b.Izar.Message
}

// Header returns the block's header, without the root of its body.
func (b *Block) Header() izar.BeaconBlockHeader {
	switch {
	case b.Fulu != nil:
		m := &b.Fulu.Message
		return izar.BeaconBlockHeader{Slot: m.Slot, ProposerIndex: m.ProposerIndex, ParentRoot: m.ParentRoot, StateRoot: m.StateRoot}
	case b.Gloas != nil:
		m := &b.Gloas.Message
		return izar.BeaconBlockHeader{Slot: m.Slot, ProposerIndex: m.ProposerIndex, ParentRoot: m.ParentRoot, StateRoot: m.StateRoot}
	case b.Heze != nil:
		m := &b.Heze.Message
		return izar.BeaconBlockHeader{Slot: m.Slot, ProposerIndex: m.ProposerIndex, ParentRoot: m.ParentRoot, StateRoot: m.StateRoot}
	}
	m := &b.Izar.Message
	return izar.BeaconBlockHeader{Slot: m.Slot, ProposerIndex: m.ProposerIndex, ParentRoot: m.ParentRoot, StateRoot: m.StateRoot}
}

// Slot returns the block's slot.
func (b *Block) Slot() types.Slot { return b.Header().Slot }

// ExecutionHashes returns the hash of the payload that the block has or commits to, and of the one that this builds on.
func (b *Block) ExecutionHashes() (own, parent types.Hash32) {
	if b.Fulu != nil {
		payload := &b.Fulu.Message.Body.ExecutionPayload
		return payload.BlockHash, payload.ParentHash
	}
	bid := b.Bid()
	return bid.BlockHash, bid.ParentBlockHash
}

// Bid returns the bid for the block's payload, or nil for a block of Fulu, which has the payload in it.
func (b *Block) Bid() *izar.ExecutionPayloadBid {
	switch {
	case b.Fulu != nil:
		return nil
	case b.Gloas != nil:
		return &b.Gloas.Message.Body.SignedExecutionPayloadBid.Message
	case b.Heze != nil:
		return &b.Heze.Message.Body.SignedExecutionPayloadBid.Message
	}
	return &b.Izar.Message.Body.SignedExecutionPayloadBid.Message
}

// Commitments returns those to the blobs of the block's payload.
func (b *Block) Commitments() []types.KZGCommitment {
	if b.Fulu != nil {
		return b.Fulu.Message.Body.BlobKZGCommitments
	}
	return b.Bid().BlobKZGCommitments
}

// Attestations returns the block's attestations.
func (b *Block) Attestations() []Attestation {
	var all []Attestation
	if b.Izar != nil {
		list := b.Izar.Message.Body.Attestations
		for i := range list {
			all = append(all, Attestation{Izar: &list[i]})
		}
		return all
	}
	list := b.blsAttestations()
	for i := range list {
		all = append(all, Attestation{BLS: &list[i]})
	}
	return all
}

func (b *Block) blsAttestations() []heze.Attestation {
	if b.Fulu != nil {
		return b.Fulu.Message.Heze().Body.Attestations
	}
	if b.Gloas != nil {
		return b.Gloas.Message.Body.Attestations
	}
	return b.Heze.Message.Body.Attestations
}

// AttesterSlashings returns the block's attester slashings.
func (b *Block) AttesterSlashings() []AttesterSlashing {
	var all []AttesterSlashing
	if b.Izar != nil {
		list := b.Izar.Message.Body.AttesterSlashings
		for i := range list {
			all = append(all, AttesterSlashing{Izar: &list[i]})
		}
		return all
	}
	var list []heze.AttesterSlashing
	switch {
	case b.Fulu != nil:
		list = b.Fulu.Message.Heze().Body.AttesterSlashings
	case b.Gloas != nil:
		list = b.Gloas.Message.Body.AttesterSlashings
	default:
		list = b.Heze.Message.Body.AttesterSlashings
	}
	for i := range list {
		all = append(all, AttesterSlashing{BLS: &list[i]})
	}
	return all
}

// PayloadAttestations returns the votes on the parent's payload that the block has. Only blocks of Gloas and Heze
// have any.
func (b *Block) PayloadAttestations() []heze.PayloadAttestation {
	switch {
	case b.Gloas != nil:
		return b.Gloas.Message.Body.PayloadAttestations
	case b.Heze != nil:
		return b.Heze.Message.Body.PayloadAttestations
	}
	return nil
}

// Value returns the pointer to the signed envelope, to encode.
func (e *Envelope) Value() any {
	switch {
	case e.Gloas != nil:
		return e.Gloas
	case e.Heze != nil:
		return e.Heze
	}
	return e.Izar
}

// Message returns the envelope without its signature. An envelope of Gloas has no registrations of PQ keys in its
// requests, so its root is not that of what this returns.
func (e *Envelope) Message() *izar.ExecutionPayloadEnvelope {
	switch {
	case e.Gloas != nil:
		return e.Gloas.Message.Izar()
	case e.Heze != nil:
		return &e.Heze.Message
	}
	return &e.Izar.Message
}

// Data returns what is attested.
func (a *Attestation) Data() *izar.AttestationData {
	if a.BLS != nil {
		return &a.BLS.Data
	}
	return &a.Izar.Data
}

// Validator returns who votes.
func (m *PayloadAttestationMessage) Validator() types.ValidatorIndex {
	if m.BLS != nil {
		return m.BLS.ValidatorIndex
	}
	return m.Izar.ValidatorIndex
}

// Data returns what is voted.
func (m *PayloadAttestationMessage) Data() *izar.PayloadAttestationData {
	if m.BLS != nil {
		return &m.BLS.Data
	}
	return &m.Izar.Data
}

// Committee returns the index of the validator's committee.
func (a *SingleAttestation) Committee() types.CommitteeIndex {
	if a.BLS != nil {
		return a.BLS.CommitteeIndex
	}
	return a.Izar.CommitteeIndex
}

func (a *SingleAttestation) Attester() types.ValidatorIndex {
	if a.BLS != nil {
		return a.BLS.AttesterIndex
	}
	return a.Izar.AttesterIndex
}

func (a *SingleAttestation) Data() *izar.AttestationData {
	if a.BLS != nil {
		return &a.BLS.Data
	}
	return &a.Izar.Data
}

// Proposer returns the proposer that the slashing is of, if it is valid.
func (s *ProposerSlashing) Proposer() types.ValidatorIndex {
	if s.BLS != nil {
		return s.BLS.SignedHeader1.Message.ProposerIndex
	}
	return s.Izar.SignedHeader1.Message.ProposerIndex
}

// Attesters returns the validators of each of the two attestations.
func (s *AttesterSlashing) Attesters() (first, second []types.ValidatorIndex) {
	if s.BLS != nil {
		return s.BLS.Attestation1.AttestingIndices, s.BLS.Attestation2.AttestingIndices
	}
	return s.Izar.Attestation1.AttestingIndices, s.Izar.Attestation2.AttestingIndices
}

// Value returns the signed bid of its fork.
func (b *Bid) Value() any {
	if b.BLS != nil {
		return b.BLS
	}
	return b.Izar
}

func (b *Bid) Message() *izar.ExecutionPayloadBid {
	if b.BLS != nil {
		return &b.BLS.Message
	}
	return &b.Izar.Message
}

// Value returns the signed preferences of their fork.
func (p *Preferences) Value() any {
	if p.BLS != nil {
		return p.BLS
	}
	return p.Izar
}

func (p *Preferences) Message() *izar.ProposerPreferences {
	if p.BLS != nil {
		return &p.BLS.Message
	}
	return &p.Izar.Message
}

// Slot returns the slot of the envelope's block, by what its payload says.
func (e *Envelope) Slot() types.Slot { return types.Slot(e.Message().Payload.SlotNumber) }

// Fork returns the fork that the envelope is of.
func (e *Envelope) Fork() types.Fork {
	switch {
	case e.Gloas != nil:
		return types.Gloas
	case e.Heze != nil:
		return types.Heze
	}
	return types.Izar
}

// UnsignedEnvelope returns an envelope as a fork has it, without a signature.
func UnsignedEnvelope(fork types.Fork, message *izar.ExecutionPayloadEnvelope) (*Envelope, error) {
	switch fork {
	case types.Gloas:
		return &Envelope{Gloas: &gloas.SignedExecutionPayloadEnvelope{Message: *gloas.NewExecutionPayloadEnvelope(message)}}, nil
	case types.Heze:
		return &Envelope{Heze: &heze.SignedExecutionPayloadEnvelope{Message: *message}}, nil
	case types.Izar:
		return &Envelope{Izar: &izar.SignedExecutionPayloadEnvelope{Message: *message}}, nil
	}
	return nil, unsupported(fork)
}

// Unsigned returns the fork's container of the envelope without its signature, as a pointer.
func (e *Envelope) Unsigned() any {
	switch {
	case e.Gloas != nil:
		return &e.Gloas.Message
	case e.Heze != nil:
		return &e.Heze.Message
	}
	return &e.Izar.Message
}
