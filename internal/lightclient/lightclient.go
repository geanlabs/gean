// Package lightclient makes what light clients follow the chain with: headers that the sync committee signed, and proofs
// of what the states behind them say. There is none of it from Izar on, which has no sync committees.
package lightclient

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"slices"

	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// The indices of the fields that light clients get proofs of, in the states of Fulu, Gloas and Heze.
const (
	finalizedCheckpointField  = 20
	currentSyncCommitteeField = 22
	nextSyncCommitteeField    = 23
)

// errNoSyncCommittee is of a block or state of Izar.
var errNoSyncCommittee = errors.New("no sync committees in Izar")

// PeriodAt returns the sync committee period of a slot.
func PeriodAt(c *types.Config, slot types.Slot) uint64 {
	return uint64(slot) / c.SlotsPerEpoch / c.EpochsPerSyncCommitteePeriod
}

// SyncAggregate returns that of a block, or nil if it is of Izar.
func SyncAggregate(b *versioned.Block) *heze.SyncAggregate {
	switch {
	case b.Fulu != nil:
		return &b.Fulu.Message.Body.SyncAggregate
	case b.Gloas != nil:
		return &b.Gloas.Message.Body.SyncAggregate
	case b.Heze != nil:
		return &b.Heze.Message.Body.SyncAggregate
	}
	return nil
}

func participants(a *heze.SyncAggregate) (count int) {
	if a == nil {
		return 0
	}
	for _, b := range a.SyncCommitteeBits {
		count += bits.OnesCount8(b)
	}
	return count
}

// Header returns the header of a block.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/light-client/full-node.md#modified-block_to_light_client_header
//
// One of Fulu has its own payload's hash, with the proof brought forward to Gloas:
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/light-client/fork.md#upgrading-light-client-data
func Header(c *types.Config, b *versioned.Block) (*gloas.LightClientHeader, error) {
	var body any
	own, builtOn := b.ExecutionHashes()
	gindex, hash := gloas.ExecutionBlockHashGindex, builtOn
	switch {
	case b.Fulu != nil:
		body, gindex, hash = &b.Fulu.Message.Body, fulu.ExecutionBlockHashGindex, own
	case b.Gloas != nil:
		body = &b.Gloas.Message.Body
	case b.Heze != nil:
		body = &b.Heze.Message.Body
	default:
		return nil, errNoSyncCommittee
	}
	tree, err := c.SSZ().GetTree(body)
	if err != nil {
		return nil, err
	}
	proof, err := tree.Prove(gindex)
	if err != nil {
		return nil, err
	}
	h := &gloas.LightClientHeader{Beacon: b.Header(), ExecutionBlockHash: hash}
	h.Beacon.BodyRoot = types.Root(tree.Hash())
	// A shorter proof has zeros before it.
	pad := len(h.ExecutionBranch) - len(proof.Hashes)
	if pad < 0 || pad > 0 && b.Fulu == nil {
		return nil, fmt.Errorf("branch of %d hashes", len(proof.Hashes))
	}
	for i, hash := range proof.Hashes {
		h.ExecutionBranch[pad+i] = types.Root(hash)
	}
	return h, nil
}

// Branches prove what a state says against its root.
type Branches struct {
	CurrentSyncCommittee, NextSyncCommittee [11]types.Root
	FinalizedRoot                           [9]types.Root
}

// Prove returns the root of a state, and the proofs of it that light clients get.
func Prove(r *rules.Rules, s *versioned.State) (types.Root, *Branches, error) {
	if s.Izar != nil {
		return types.Root{}, nil, errNoSyncCommittee
	}
	root, proofs, err := r.Branches(s, currentSyncCommitteeField, nextSyncCommitteeField, finalizedCheckpointField)
	if err != nil {
		return root, nil, err
	}
	// Those of Fulu are shorter, and have zeros before them as the header's.
	pad, finality := 0, 0
	if s.Fulu != nil {
		pad, finality = fuluPad, fuluFinalityPad
	}
	b := new(Branches)
	copy(b.CurrentSyncCommittee[pad:], proofs[0])
	copy(b.NextSyncCommittee[pad:], proofs[1])
	// The checkpoint's root is beside its epoch.
	_, checkpoint := s.Checkpoints()
	binary.LittleEndian.PutUint64(b.FinalizedRoot[finality][:], uint64(checkpoint.Epoch))
	copy(b.FinalizedRoot[finality+1:], proofs[2])
	return root, b, nil
}

// proveFor is Prove for the post state of a block. It refuses a state that is not that.
func proveFor(r *rules.Rules, s *versioned.State, b *versioned.Block) (*Branches, error) {
	root, branches, err := Prove(r, s)
	if err == nil && root != b.Header().StateRoot {
		err = fmt.Errorf("state %x is not that of the block of slot %d", root, b.Slot())
	}
	return branches, err
}

// NewBootstrap takes a block and its post state.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/light-client/full-node.md#create_light_client_bootstrap
func NewBootstrap(c *types.Config, r *rules.Rules, s *versioned.State, b *versioned.Block) (*gloas.LightClientBootstrap, error) {
	header, err := Header(c, b)
	if err != nil {
		return nil, err
	}
	branches, err := proveFor(r, s, b)
	if err != nil {
		return nil, err
	}
	return &gloas.LightClientBootstrap{
		Header: *header, CurrentSyncCommittee: s.AsHeze().CurrentSyncCommittee, CurrentSyncCommitteeBranch: branches.CurrentSyncCommittee,
	}, nil
}

// NewUpdate returns the update that a block has the signature for. It takes the block's parent, which that is of, and the
// parent's post state. The last block that this state has as finalized is nil if it is not here, or the genesis block if
// there is none yet.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/light-client/full-node.md#create_light_client_update
func NewUpdate(c *types.Config, r *rules.Rules, b, attested *versioned.Block, s *versioned.State, finalized *versioned.Block) (*gloas.LightClientUpdate, error) {
	aggregate := SyncAggregate(b)
	if participants(aggregate) == 0 {
		return nil, errors.New("nobody signed")
	}
	header, err := Header(c, attested)
	if err != nil {
		return nil, err
	}
	branches, err := proveFor(r, s, attested)
	if err != nil {
		return nil, err
	}
	u := &gloas.LightClientUpdate{AttestedHeader: *header, SyncAggregate: *aggregate, SignatureSlot: b.Slot()}
	// The next committee is of use only if the one before it signed.
	if PeriodAt(c, attested.Slot()) == PeriodAt(c, b.Slot()) {
		u.NextSyncCommittee, u.NextSyncCommitteeBranch = s.AsHeze().NextSyncCommittee, branches.NextSyncCommittee
	} else {
		u.NextSyncCommittee.Pubkeys = make([]types.BLSPubkey, c.SyncCommitteeSize)
	}
	if finalized == nil {
		return u, nil
	}
	if _, checkpoint := s.Checkpoints(); checkpoint.Root != (types.Root{}) {
		if header, err = Header(c, finalized); err != nil {
			return nil, err
		}
		u.FinalizedHeader = *header
	}
	u.FinalityBranch = branches.FinalizedRoot
	return u, nil
}

// NewOptimisticUpdate returns the update to a block's parent that the block has the signature for.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/light-client/full-node.md#create_light_client_optimistic_update
func NewOptimisticUpdate(c *types.Config, b, attested *versioned.Block) (*gloas.LightClientOptimisticUpdate, error) {
	header, err := Header(c, attested)
	if err != nil {
		return nil, err
	}
	return &gloas.LightClientOptimisticUpdate{AttestedHeader: *header, SyncAggregate: *SyncAggregate(b), SignatureSlot: b.Slot()}, nil
}

// FinalityOf returns what an update says of finality.
func FinalityOf(u *gloas.LightClientUpdate) *gloas.LightClientFinalityUpdate {
	return &gloas.LightClientFinalityUpdate{
		AttestedHeader: u.AttestedHeader, FinalizedHeader: u.FinalizedHeader, FinalityBranch: u.FinalityBranch,
		SyncAggregate: u.SyncAggregate, SignatureSlot: u.SignatureSlot,
	}
}

// Rank says how good an update is for its period. The first number that differs decides.
type Rank [8]int64

// Better reports whether an update is better than another.
func (r Rank) Better(than Rank) bool { return slices.Compare(r[:], than[:]) > 0 }

// facts are what the rank of an update depends on.
type facts struct {
	participants                  int
	committee, finality           bool
	attested, finalized, signedAt types.Slot
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/light-client/sync-protocol.md#is_better_update
func (f *facts) rankFor(c *types.Config) Rank {
	number := func(is bool) int64 {
		if is {
			return 1
		}
		return 0
	}
	period, count := PeriodAt(c, f.attested), int64(f.participants)
	most := f.participants*3 >= int(c.SyncCommitteeSize)*2 //nolint:gosec // It is 512.
	below := count
	if most {
		below = 0
	}
	return Rank{
		number(most), below, number(f.committee && period == PeriodAt(c, f.signedAt)),
		number(f.finality), number(f.finality && period == PeriodAt(c, f.finalized)), count,
		-int64(f.attested), -int64(f.signedAt), //nolint:gosec // They are slots of blocks.
	}
}

// RankOf returns the rank of an update.
func RankOf(c *types.Config, u *gloas.LightClientUpdate) Rank {
	f := facts{
		participants: participants(&u.SyncAggregate), committee: u.NextSyncCommitteeBranch != [11]types.Root{}, finality: u.FinalityBranch != [9]types.Root{},
		attested: u.AttestedHeader.Beacon.Slot, finalized: u.FinalizedHeader.Beacon.Slot, signedAt: u.SignatureSlot,
	}
	return f.rankFor(c)
}
