// Package importer takes blocks, payloads and votes into the chain: it verifies each against the
// state it depends on, and hands what passes to the store on disk and to fork choice.
package importer

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/lightclient"
	"github.com/geanlabs/gean/internal/store"
	bits "github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Importer holds the chain since finality. It is not safe for concurrent use.
type Importer struct {
	// Voted is told of the validators whose votes are in a block that is imported, unless it is nil.
	Voted func(voters []types.ValidatorIndex, slot types.Slot)
	// VerifyBLS checks the signatures of the forks before Izar.
	VerifyBLS heze.SignatureVerifier

	config *types.Config
	verify *verifier
	rules  *rules.Rules
	store  *store.Store

	forkChoice       *forkchoice.Store
	fastConfirmation *forkchoice.FastConfirmation
	// states holds the post states of blocks of the last epochs. Those of the others that fork choice
	// holds are rebuilt from what is stored.
	states *heldStates
	// newest is the highest slot of a block imported.
	newest types.Slot
	// finalized is the finalized block that the store has settled. anchor is the one that the store starts from, which
	// follows once its state is stored.
	finalized, anchor types.Root
	// next is the block that the store starts from once its state is saved, or empty.
	next lightclient.Place
	// replaying is set while blocks come from the store.
	replaying bool
	// checkpointStates has what returns the state of a checkpoint's block advanced to its epoch. The first call advances
	// it, and others wait for that. Any goroutine may call.
	checkpointStates map[izar.Checkpoint]func() (*versioned.State, error)
	// requests holds the execution requests of the payloads of those blocks, as far as they are known.
	requests map[types.Root]*izar.ExecutionRequests
	// invalid holds the blocks that failed the state transition, or whose payload is invalid, until finality passes them.
	invalid map[types.Root]refused
	light   *lightclient.Keeper
}

// ErrInvalidBlock is why a block on one that failed the state transition is refused.
var ErrInvalidBlock = errors.New("invalid block")

// recentEpochs is how many epochs before the newest block states are held for.
const recentEpochs = 2

// New starts the chain of an empty store at an anchor block and its post state, and returns its
// importer.
func New(c *types.Config, st *store.Store, signed *versioned.Block, anchor *versioned.State,
	verify transition.SignatureVerifier) (*Importer, error) {
	stateRoot, err := c.SSZ().HashTreeRoot(anchor.Value())
	if err != nil {
		return nil, err
	}
	if want := signed.Header().StateRoot; want != stateRoot {
		return nil, fmt.Errorf("anchor state root %x, but its block has %x", stateRoot, want)
	}
	root, err := c.SSZ().HashTreeRoot(signed.Message())
	if err != nil {
		return nil, err
	}
	if err := st.Init(root, signed, anchor); err != nil {
		return nil, err
	}
	return start(c, st, root, signed, anchor, verify)
}

// Open returns the importer of the chain in a store, or store.ErrEmpty. It starts from the finalized
// block, and Replay imports the rest.
func Open(c *types.Config, st *store.Store, verify transition.SignatureVerifier) (*Importer, error) {
	slot, root, err := st.Finalized()
	if err != nil {
		return nil, err
	}
	block, err := st.Block(root)
	if err != nil {
		return nil, err
	}
	anchor, err := st.State(slot, root)
	if err != nil {
		return nil, err
	}
	if block == nil || anchor == nil {
		return nil, fmt.Errorf("the store lacks the finalized block %x or its state", root)
	}
	return start(c, st, root, block, anchor, verify)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-get_forkchoice_store
func start(c *types.Config, st *store.Store, root types.Root, block *versioned.Block, anchor *versioned.State,
	verify transition.SignatureVerifier) (*Importer, error) {
	i := &Importer{
		store:            st,
		newest:           block.Slot(),
		finalized:        root,
		anchor:           root,
		config:           c,
		verify:           newVerifier(verify),
		VerifyBLS:        new(heze.Keys).Verify,
		rules:            rules.New(c),
		states:           newHeldStates(map[types.Root]*versioned.State{root: anchor}),
		checkpointStates: map[izar.Checkpoint]func() (*versioned.State, error){},
		requests:         map[types.Root]*izar.ExecutionRequests{},
		invalid:          map[types.Root]refused{},
		light:            lightclient.NewKeeper(c, st),
	}
	post, err := i.settled(anchor, block.Slot())
	if err != nil {
		return nil, err
	}
	i.forkChoice, err = forkchoice.New(c, anchor.GenesisTime(), anchor.Slot(), root, *forkChoiceBlock(block), *post, i.votersAt)
	if err != nil {
		return nil, err
	}
	i.fastConfirmation = forkchoice.NewFastConfirmation(i.forkChoice, i.attestersOf)
	return i, nil
}

// LightClients returns the light client data of the imported blocks.
func (i *Importer) LightClients() *lightclient.Keeper { return i.light }

// ForkChoice returns the store the importer feeds, for reading.
func (i *Importer) ForkChoice() *forkchoice.Store { return i.forkChoice }

// FastConfirmation returns the rule that tells which block of the store is confirmed.
func (i *Importer) FastConfirmation() *forkchoice.FastConfirmation { return i.fastConfirmation }

// RecentState returns the post state of an imported block of the last epochs, or nil. It never changes,
// so any goroutine may read it. The same goes for the states below.
func (i *Importer) RecentState(block types.Root) *versioned.State { return i.states.get(block) }

// HasRecentState reports whether RecentState has a state, which may take a copy to return.
func (i *Importer) HasRecentState(block types.Root) bool {
	return i.states.whole[block] != nil || i.states.packed[block] != nil
}

// State returns the post state of any block that fork choice holds. The caller makes sure that few
// blocks are asked for, as rebuilding a state is slow.
func (i *Importer) State(block types.Root) (*versioned.State, error) {
	if s := i.states.get(block); s != nil {
		return s, nil
	}
	if !i.forkChoice.Contains(block) {
		return nil, fmt.Errorf("state: %w %x", forkchoice.ErrUnknownBlock, block)
	}
	s, err := Rebuild(i.rules, i.store, block, i.RecentState)
	if err != nil {
		return nil, err
	}
	i.states.put(block, s)
	return s, nil
}

// Rebuild returns the post state of a stored block that is the finalized one or comes after it. It
// starts from the nearest state that is stored or that held returns. Any goroutine may call it.
func Rebuild(r *rules.Rules, st *store.Store, block types.Root, held func(types.Root) *versioned.State) (*versioned.State, error) {
	finalized, _, err := st.Finalized()
	if err != nil {
		return nil, err
	}
	var after []*versioned.Block
	root := block
	s := held(root)
	for s == nil {
		signed, err := st.Block(root)
		if err != nil {
			return nil, err
		}
		if signed == nil || signed.Slot() < finalized {
			return nil, fmt.Errorf("the store has no state for block %x", block)
		}
		if s, err = st.State(signed.Slot(), root); err != nil {
			return nil, err
		}
		if s != nil {
			break
		}
		after = append(after, signed)
		root = signed.Header().ParentRoot
		s = held(root)
	}
	for _, signed := range slices.Backward(after) {
		if s, err = r.Apply(s, signed, rules.Trusting); err != nil {
			return nil, fmt.Errorf("rebuild the state of %x: %w", block, err)
		}
	}
	return s, nil
}

// EpochState returns the post state of an imported block, advanced to epoch if it is of an earlier
// one. The caller makes sure that few blocks are asked for, as advancing one is slow.
func (i *Importer) EpochState(block types.Root, epoch types.Epoch) (*versioned.State, error) {
	if slot, ok := i.forkChoice.Slot(block); ok && transition.ComputeEpochAtSlot(i.config, slot) >= epoch {
		return i.State(block)
	}
	return i.checkpointState(izar.Checkpoint{Epoch: epoch, Root: block})
}

// ExecutionRequests returns the requests in the payload of an imported block, or nil if no payload
// of it passed CheckExecutionPayloadEnvelope.
func (i *Importer) ExecutionRequests(block types.Root) *izar.ExecutionRequests {
	return i.requests[block]
}

// Invalid reports whether the block failed the state transition.
func (i *Importer) Invalid(block types.Root) bool {
	_, ok := i.invalid[block]
	return ok
}

// PayloadJudged reports whether the execution client gave a verdict on the payload in a block of Fulu that is Invalid.
func (i *Importer) PayloadJudged(block types.Root) bool { return i.invalid[block].judged }

// checkpointState returns the state of a checkpoint's block advanced to its epoch, and so of that epoch's fork.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#store_target_checkpoint_state
func (i *Importer) checkpointState(checkpoint izar.Checkpoint) (*versioned.State, error) {
	advanced := i.checkpointStates[checkpoint]
	if advanced == nil {
		var err error
		if advanced, err = i.advance(checkpoint); err != nil {
			return nil, err
		}
	}
	s, err := advanced()
	if err != nil {
		delete(i.checkpointStates, checkpoint)
	}
	return s, err
}

// advance adds what returns the state of a checkpoint. The state is only advanced once that is called.
func (i *Importer) advance(checkpoint izar.Checkpoint) (func() (*versioned.State, error), error) {
	parent, err := i.State(checkpoint.Root)
	if err != nil {
		return nil, err
	}
	advanced := sync.OnceValues(func() (*versioned.State, error) {
		s, err := i.rules.Advance(parent, transition.ComputeStartSlotAtEpoch(i.config, checkpoint.Epoch))
		if err != nil {
			return nil, err
		}
		if s != parent {
			rules.Share(s, parent)
		}
		return s, nil
	})
	i.checkpointStates[checkpoint] = advanced
	return advanced, nil
}

// PrepareEpoch returns a function that advances the state of a block to a later epoch, so that the first block of that
// epoch finds it done. The function takes long, and any goroutine may call it. It is nil if somebody asked for the state
// before.
func (i *Importer) PrepareEpoch(block types.Root, epoch types.Epoch) (func() error, error) {
	checkpoint := izar.Checkpoint{Epoch: epoch, Root: block}
	if i.checkpointStates[checkpoint] != nil {
		return nil, nil
	}
	advanced, err := i.advance(checkpoint)
	if err != nil {
		return nil, err
	}
	return func() error {
		s, err := advanced()
		if err != nil {
			return err
		}
		// What these compute is cached, and serves the blocks of the epoch too.
		if _, err := i.rules.Committees(s, s.Slot()); err != nil {
			return err
		}
		_, err = i.rules.Root(s)
		return err
	}, nil
}

// Prepared returns a function that gives the state of a block advanced to the start of slot's epoch, or nil if nobody asked
// for that state before. The function may have to wait for the state, and any goroutine may call it.
func (i *Importer) Prepared(block types.Root, slot types.Slot) func() (*versioned.State, error) {
	return i.checkpointStates[izar.Checkpoint{Epoch: transition.ComputeEpochAtSlot(i.config, slot), Root: block}]
}

// OnTick moves the chain's time forward, to a Unix time in milliseconds.
func (i *Importer) OnTick(timeMs uint64) error {
	if err := i.forkChoice.OnTick(timeMs); err != nil {
		return err
	}
	return i.prune()
}

// Replay imports what the store has after the finalized block. The chain's time has to be set, as a
// block from the future is refused. The execution client has yet to judge the payloads again.
func (i *Importer) Replay() error {
	slot, _, err := i.store.Finalized()
	if err != nil {
		return err
	}
	i.replaying = true
	defer func() { i.replaying = false }()
	for entry, err := range i.store.Chain(slot) {
		if err != nil {
			return err
		}
		// What fails here is a fork that finality has settled since, or damaged. Peers have the rest.
		if err := i.replay(entry.Root); err != nil {
			logger.Warn(logger.Chain, "stored block %x of slot %d: %v", entry.Root, entry.Slot, err)
		}
	}
	return nil
}

func (i *Importer) replay(root types.Root) error {
	if !i.forkChoice.Contains(root) {
		signed, err := i.store.Block(root)
		if err != nil {
			return err
		}
		if signed == nil {
			return errors.New("not stored")
		}
		if err := i.OnBlock(signed); err != nil {
			return err
		}
	}
	envelope, err := i.store.Envelope(root)
	if err != nil || envelope == nil {
		return err
	}
	if _, err := i.CheckExecutionPayloadEnvelope(envelope); err != nil {
		return err
	}
	return i.OnPayloadStatus(envelope, execution.PayloadStatus{Validity: execution.Unknown})
}

// verifier returns what checks the XMSS signatures of what is being imported.
func (i *Importer) verifier() *verifier {
	if i.replaying {
		return nil // They were good before.
	}
	return i.verify
}

// Rules returns the rules that the importer runs, for others to run on its states.
func (i *Importer) Rules() *rules.Rules { return i.rules }

// verifiers returns what checks the signatures of what is being imported.
func (i *Importer) verifiers() rules.Verifiers {
	if i.replaying {
		return rules.Trusting
	}
	return rules.Verifiers{BLS: i.VerifyBLS, XMSS: i.verify.Verify}
}

// Verification is how checking the signatures of the attestations of a block of Izar went.
type Verification struct {
	// Started and Finished are zero if it did not come to that.
	Started, Finished time.Time
	// Fresh is how many signatures were verified, and Known how many had been before. That is not all if one is bad.
	Fresh, Known int
	Err          error
}

// refused is a block that can never be imported.
type refused struct {
	slot types.Slot
	// judged is set if the execution client gave a verdict on the payload in it.
	judged bool
}

// PendingBlock is a block on its way into the chain.
type PendingBlock struct {
	Root   types.Root
	Signed *versioned.Block
	// Verification is of its attestations, once Transition returned.
	Verification Verification
	// Payload is what the execution client makes of the payload that a block of Fulu has in it. AddBlock reads it.
	Payload execution.PayloadStatus

	rules        *rules.Rules
	verify       *verifier
	verifyBLS    heze.SignatureVerifier
	parent, post *versioned.State
	// prepared gives the parent's state advanced to the block's epoch. It is nil if nobody asked for that before.
	prepared func() (*versioned.State, error)
	// invalid is set if the block can never be imported, whoever sends it.
	invalid bool
}

// OnBlock imports a block, then the votes and slashings it carries.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_block
func (i *Importer) OnBlock(signed *versioned.Block) error {
	pending, err := i.CheckBlock(signed)
	if err != nil || pending == nil {
		return err
	}
	return i.AddBlock(pending, pending.Transition())
}

// CheckBlock makes the checks of a block that come before its state transition. It returns nil if the
// block is already imported.
func (i *Importer) CheckBlock(signed *versioned.Block) (*PendingBlock, error) {
	block := signed.Header()
	root, err := i.config.SSZ().HashTreeRoot(signed.Message())
	if err != nil {
		return nil, err
	}
	if i.Invalid(root) || i.Invalid(block.ParentRoot) {
		return nil, fmt.Errorf("%w %x or its parent", ErrInvalidBlock, root)
	}
	// This also refuses a block from the future, which the transition would run every slot up to.
	if err := i.forkChoice.CheckBlock(root, forkChoiceBlock(signed)); err != nil {
		if errors.Is(err, forkchoice.ErrKnownBlock) {
			return nil, nil
		}
		return nil, err
	}
	parent, err := i.State(block.ParentRoot)
	if err != nil {
		return nil, err
	}
	if block.Slot <= parent.Slot() {
		return nil, fmt.Errorf("block of slot %d on a block of slot %d", block.Slot, parent.Slot())
	}
	return &PendingBlock{
		Root: root, Signed: signed, rules: i.rules, verify: i.verifier(), verifyBLS: i.verifiers().BLS, parent: parent,
		prepared: i.Prepared(block.ParentRoot, block.Slot),
	}, nil
}

// Transition verifies the block and computes its post state. It takes long, and any goroutine may call
// it. Its error goes to AddBlock.
func (p *PendingBlock) Transition() error {
	if err := p.rules.VerifyProposer(p.parent, p.Signed, rules.Verifiers{BLS: p.verifyBLS, XMSS: p.verify.Verify}); err != nil {
		return err
	}
	post, err := p.apply()
	if err != nil {
		// The root does not cover the block's own signature, but that is verified above.
		p.invalid = true
		return err
	}
	p.post = post
	return nil
}

// apply returns the block's post state. It verifies the XMSS signatures after the rest, as all have to be good.
func (p *PendingBlock) apply() (*versioned.State, error) {
	before := p.parent
	if p.prepared != nil {
		var err error
		if before, err = p.prepared(); err != nil {
			return nil, err
		}
	}
	var s signatures
	post, err := p.rules.Apply(before, p.Signed, rules.Verifiers{BLS: p.verifyBLS, XMSS: s.add})
	if err != nil || post.Izar == nil {
		return post, err
	}
	// Those of the attestations are the last.
	first := len(s)
	for _, attestation := range p.Signed.Attestations() {
		first -= len(attestation.Izar.Signature)
	}
	if _, _, err := s[:first].verify(p.verify); err != nil {
		return nil, err
	}
	v := &p.Verification
	v.Started = time.Now()
	v.Fresh, v.Known, v.Err = s[first:].verify(p.verify)
	v.Finished = time.Now()
	return post, v.Err
}

// AddBlock imports a block whose Transition returned err, and returns err if there is one.
func (i *Importer) AddBlock(p *PendingBlock, err error) error {
	root, signed, block := p.Root, p.Signed, p.Signed.Header()
	if err != nil {
		if p.invalid {
			i.invalid[root] = refused{block.Slot, p.Payload.Validity != execution.Unknown}
		}
		return err
	}
	if p.Payload.Validity == execution.Invalid {
		return i.refusePayload(p)
	}
	// The chain may have moved on during the transition.
	if err := i.forkChoice.CheckBlock(root, forkChoiceBlock(signed)); err != nil {
		if errors.Is(err, forkchoice.ErrKnownBlock) {
			return nil
		}
		return err
	}
	forkChoicePost, err := i.postState(p.post, block.Slot)
	if err != nil {
		return err
	}
	// The block is stored first, as those on it cannot be replayed without it.
	if !i.replaying {
		if err := i.store.PutBlock(root, signed); err != nil {
			return err
		}
	}
	i.states.put(root, p.post)
	if err := i.forkChoice.AddBlock(root, forkChoiceBlock(signed), forkChoicePost); err != nil {
		i.states.remove(root)
		return err
	}
	// The first state of an epoch on each branch is what the others are rebuilt from. A block that is replayed mostly has
	// it.
	if transition.ComputeEpochAtSlot(i.config, block.Slot) > transition.ComputeEpochAtSlot(i.config, p.parent.Slot()) {
		if stored, err := i.store.HasState(block.Slot, root); err != nil {
			return err
		} else if !stored {
			i.store.SaveState(block.Slot, root, p.post)
		}
	}
	if p.Payload.Validity == execution.Valid {
		own, _ := signed.ExecutionHashes()
		i.forkChoice.ValidatePayload(own)
	}
	i.newest = max(i.newest, block.Slot)
	if err := i.light.Add(i.rules, root, signed, p.parent); err != nil {
		logger.Warn(logger.Chain, "light client data of slot %d: %v", block.Slot, err)
	}
	// The block is valid whether or not fork choice can use all it carries: it may hold votes for
	// blocks this node has not seen.
	for _, attestation := range signed.Attestations() {
		_ = i.onBlockAttestation(root, &attestation)
	}
	for _, slashing := range signed.AttesterSlashings() {
		_ = i.OnAttesterSlashing(&slashing)
	}
	for _, attestation := range signed.PayloadAttestations() {
		_ = i.onBlockPayloadAttestation(&attestation)
	}
	return i.prune()
}

// refusePayload refuses a block of Fulu with an invalid payload.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/bellatrix/optimistic-sync.md#how-to-apply-latestvalidhash-when-payload-status-is-invalid
func (i *Importer) refusePayload(p *PendingBlock) error {
	i.invalid[p.Root] = refused{p.Signed.Slot(), true}
	err := fmt.Errorf("%w: %s", forkchoice.ErrInvalidPayload, p.Payload.Reason)
	if p.Payload.LatestValidHash == nil {
		return err
	}
	own, parent := p.Signed.ExecutionHashes()
	return errors.Join(err, i.forkChoice.RefusePayload(own, parent, *p.Payload.LatestValidHash))
}

// onBlockAttestation counts the votes of an attestation in an imported block. The transition has
// verified its signatures against the block's own chain, which settles them if the target is on it.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) onBlockAttestation(block types.Root, attestation *versioned.Attestation) error {
	target := attestation.Data().Target
	own, err := i.forkChoice.CheckpointRoot(block, target.Epoch)
	if err != nil {
		return err
	}
	return i.onAttestation(attestation, true, own == target.Root)
}

// OnAttestation counts the votes of an attestation from the network.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) OnAttestation(attestation *versioned.Attestation) error {
	return i.onAttestation(attestation, false, false)
}

// OnVotes counts votes for data whose signatures are verified. Only those of validators in the slot's
// committees on the chain of the target count.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#on_attestation
func (i *Importer) OnVotes(data *izar.AttestationData, voters []types.ValidatorIndex) error {
	if err := i.forkChoice.CheckAttestation(data, false); err != nil {
		return err
	}
	s, err := i.CommitteeState(data)
	if err != nil {
		return err
	}
	committees, err := i.rules.Committees(s, data.Slot)
	if err != nil {
		return err
	}
	members := map[types.ValidatorIndex]bool{}
	for _, committee := range committees {
		for _, member := range committee {
			members[member] = true
		}
	}
	voters = slices.DeleteFunc(slices.Clone(voters), func(v types.ValidatorIndex) bool { return !members[v] })
	return i.forkChoice.OnAttestation(data, voters)
}

// Attesters returns who attests in an attestation whose signature is verified.
func (i *Importer) Attesters(attestation *versioned.Attestation) ([]types.ValidatorIndex, error) {
	s, err := i.CommitteeState(attestation.Data())
	if err != nil {
		return nil, err
	}
	return i.rules.CheckAttestation(s, attestation, nil)
}

// CommitteeState returns a state that has the committees of an attestation's target epoch, which are
// settled when the epoch before it starts. The attested block's own state serves unless the block is
// older than that, or of another fork, which signs differently and may have other committees. So an attestation, whose
// signatures are yet to be checked, rarely has a state advanced for it, and never for a block that no chain has as its
// checkpoint, or had until the first block of the epoch.
func (i *Importer) CommitteeState(data *izar.AttestationData) (*versioned.State, error) {
	slot, _ := i.forkChoice.Slot(data.BeaconBlockRoot)
	epoch := transition.ComputeEpochAtSlot(i.config, slot)
	if epoch+1 >= data.Target.Epoch && i.config.ForkAt(epoch) == i.config.ForkAt(data.Target.Epoch) {
		if s := i.withCommittees(data); s != nil {
			return s, nil
		}
		return i.State(data.BeaconBlockRoot)
	}
	if !i.forkChoice.CouldBeCheckpoint(data.Target) {
		return nil, fmt.Errorf("attestation target %x is no chain's checkpoint of epoch %d", data.Target.Root, data.Target.Epoch)
	}
	return i.checkpointState(data.Target)
}

// SameCommittees reports whether the chains of two blocks are the same up to where the committees of an epoch are settled.
func (i *Importer) SameCommittees(a, b types.Root, epoch types.Epoch) bool {
	if i.config.ForkAt(max(epoch, 1)-1) != i.config.ForkAt(epoch) {
		// The first state of a fork settles its own anew, an epoch later than usual.
		epoch++
	}
	x, knownA := i.forkChoice.DependentRoot(a, epoch)
	y, knownB := i.forkChoice.DependentRoot(b, epoch)
	return knownA && knownB && x == y
}

// withCommittees returns a state that is held and has the committees of an attestation's target epoch, or nil. That is the
// attested block's, or else one of the target epoch or a neighbor of it whose chain is the same up to where the
// committees are settled. The transition checks the votes of blocks by such states too.
func (i *Importer) withCommittees(data *izar.AttestationData) *versioned.State {
	if s := i.states.whole[data.BeaconBlockRoot]; s != nil {
		return s
	}
	target := data.Target.Epoch
	for root, s := range i.states.whole {
		epoch := transition.ComputeEpochAtSlot(i.config, s.Slot())
		if epoch+1 < target || epoch > target+1 || i.config.ForkAt(epoch) != i.config.ForkAt(target) {
			continue
		}
		if i.SameCommittees(root, data.BeaconBlockRoot, target) {
			return s
		}
	}
	return nil
}

// onAttestation skips the signatures if they are settled.
func (i *Importer) onAttestation(attestation *versioned.Attestation, fromBlock, settled bool) error {
	data := attestation.Data()
	if err := i.forkChoice.CheckAttestation(data, fromBlock); err != nil {
		return err
	}
	s, err := i.CommitteeState(data)
	if err != nil {
		return err
	}
	var verify *rules.Verifiers
	if !settled {
		v := i.verifiers()
		verify = &v
	}
	attesters, err := i.rules.CheckAttestation(s, attestation, verify)
	if err != nil {
		return err
	}
	if fromBlock && i.Voted != nil {
		i.Voted(attesters, data.Slot)
	}
	return i.forkChoice.OnAttestation(data, attesters)
}

// OnAttesterSlashing stops counting the votes of the validators a slashing shows to have equivocated.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/fork-choice.md#on_attester_slashing
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_attester_slashing
func (i *Importer) OnAttesterSlashing(slashing *versioned.AttesterSlashing) error {
	var justified *versioned.State
	var err error
	if slashing.Izar != nil {
		justified, err = i.checkpointState(i.forkChoice.JustifiedState())
	} else {
		// Before Izar it is the block's own state, whatever the time, so that a node that syncs counts these too.
		justified, err = i.State(i.forkChoice.Justified().Root)
	}
	if err != nil {
		return err
	}
	both, err := i.rules.CheckAttesterSlashing(justified, slashing, i.verifiers())
	if err != nil {
		return err
	}
	i.forkChoice.OnEquivocation(both)
	return nil
}

// CheckExecutionPayloadEnvelope makes the consensus checks of an imported block's payload, and returns
// what the execution client is to judge, or nil if the payload is already imported. Its answer goes
// to OnPayloadStatus: waiting for it here would hold up everything else.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-on_execution_payload_envelope
func (i *Importer) CheckExecutionPayloadEnvelope(signed *versioned.Envelope) (*izar.NewPayloadRequest, error) {
	envelope := signed.Message()
	root := envelope.BeaconBlockRoot
	if i.forkChoice.PayloadVerified(root) {
		return nil, nil
	}
	s, err := i.State(root)
	if err != nil {
		return nil, err
	}
	v := i.verifiers()
	if err := i.rules.CheckEnvelope(s, signed, &v); err != nil {
		return nil, err
	}
	i.requests[root] = &envelope.ExecutionRequests
	commitments := s.LatestBid().BlobKZGCommitments
	hashes := make([]types.VersionedHash, len(commitments))
	for n, commitment := range commitments {
		hashes[n] = execution.VersionedHash(commitment)
	}
	return &izar.NewPayloadRequest{
		ExecutionPayload:      envelope.Payload,
		VersionedHashes:       hashes,
		ParentBeaconBlockRoot: envelope.ParentBeaconBlockRoot,
		ExecutionRequests:     envelope.ExecutionRequests,
	}, nil
}

// OnPayloadStatus imports a payload that passed CheckExecutionPayloadEnvelope and whose blob data is
// available, unless the execution client judged it invalid.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/optimistic-sync.md#how-to-optimistically-import-payloads
func (i *Importer) OnPayloadStatus(signed *versioned.Envelope, status execution.PayloadStatus) error {
	root := signed.Message().BeaconBlockRoot
	if status.Validity != execution.Invalid {
		if slot, ok := i.forkChoice.Slot(root); ok && !i.replaying {
			if err := i.store.PutEnvelope(slot, signed); err != nil {
				return err
			}
		}
		return i.forkChoice.OnPayload(root, status.Validity == execution.Valid)
	}
	// Without a last valid ancestor the fault may be in what this block's bid commits to rather than
	// in the payload, which another block may commit to as well.
	if status.LatestValidHash != nil {
		if err := i.forkChoice.OnInvalidPayload(root, *status.LatestValidHash); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: %s", forkchoice.ErrInvalidPayload, status.Reason)
}

// OnPayloadAttestationMessage counts a payload timeliness committee member's vote.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/fork-choice.md#modified-on_payload_attestation_message
func (i *Importer) OnPayloadAttestationMessage(message *versioned.PayloadAttestationMessage) error {
	return i.onPayloadVote(message, i.verifiers())
}

// OnPayloadVote is OnPayloadAttestationMessage for a message whose signature is verified.
func (i *Importer) OnPayloadVote(message *versioned.PayloadAttestationMessage) error {
	return i.onPayloadVote(message, rules.Trusting)
}

func (i *Importer) onPayloadVote(message *versioned.PayloadAttestationMessage, verify rules.Verifiers) error {
	data := message.Data()
	slot, ok := i.forkChoice.Slot(data.BeaconBlockRoot)
	if !ok {
		return fmt.Errorf("payload attestation: %w %x", forkchoice.ErrUnknownBlock, data.BeaconBlockRoot)
	}
	// A vote of another slot is for a block its committee does not judge.
	if data.Slot != slot {
		return nil
	}
	s, err := i.State(data.BeaconBlockRoot)
	if err != nil {
		return err
	}
	committee, _ := i.rules.PTC(s, slot)
	seats := seatsOf(committee, message.Validator())
	if len(seats) == 0 {
		return fmt.Errorf("validator %d is not in the payload timeliness committee", message.Validator())
	}
	if current := i.forkChoice.CurrentSlot(); data.Slot != current {
		return fmt.Errorf("payload attestation of slot %d at slot %d", data.Slot, current)
	}
	if err := i.rules.VerifyPayloadVote(s, message, verify); err != nil {
		return err
	}
	return i.forkChoice.OnPayloadVote(data, seats)
}

// onBlockPayloadAttestation counts the votes on its parent's payload that a block has. The transition has verified their
// signature.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/fork-choice.md#new-notify_ptc_messages
func (i *Importer) onBlockPayloadAttestation(attestation *hezetypes.PayloadAttestation) error {
	data := &attestation.Data
	if slot, ok := i.forkChoice.Slot(data.BeaconBlockRoot); !ok || slot != data.Slot {
		return nil
	}
	s, err := i.State(data.BeaconBlockRoot)
	if err != nil {
		return err
	}
	committee, _ := i.rules.PTC(s, data.Slot)
	var seats []int
	for seat, member := range committee {
		// A vote is of the validator, so it goes for each seat that it holds.
		if bits.Bit(attestation.AggregationBits, uint64(seat)) {
			seats = append(seats, seatsOf(committee, member)...)
		}
	}
	return i.forkChoice.OnPayloadVote(data, seats)
}

// seatsOf returns the seats that a validator holds in a committee.
func seatsOf(committee []types.ValidatorIndex, validator types.ValidatorIndex) []int {
	var seats []int
	for seat, member := range committee {
		if member == validator {
			seats = append(seats, seat)
		}
	}
	return seats
}

// prune drops what finality has settled, and states that are not recent.
func (i *Importer) prune() error {
	i.settleLightClients()
	for _, root := range i.forkChoice.Prune() {
		i.states.remove(root)
		delete(i.requests, root)
	}
	if err := i.finalize(); err != nil {
		return err
	}
	for root, slot := range i.states.bySlot() {
		if slot+types.Slot(recentEpochs*i.config.SlotsPerEpoch) < i.newest {
			i.states.remove(root)
		}
	}
	i.states.limit(i.forkChoice.Head().Root)
	finalized := transition.ComputeStartSlotAtEpoch(i.config, i.forkChoice.Finalized().Epoch)
	maps.DeleteFunc(i.invalid, func(_ types.Root, of refused) bool { return of.slot <= finalized })
	// Votes no longer come for a target before the previous epoch.
	epoch := transition.ComputeEpochAtSlot(i.config, i.forkChoice.CurrentSlot())
	for checkpoint := range i.checkpointStates {
		if checkpoint.Epoch+1 < epoch && checkpoint != i.forkChoice.JustifiedState() {
			delete(i.checkpointStates, checkpoint)
		}
	}
	return nil
}

// settleLightClients stores the light client data of newly finalized blocks, before fork choice forgets their chain.
func (i *Importer) settleLightClients() {
	finalized := i.forkChoice.Finalized().Root
	if finalized == i.finalized {
		return
	}
	var chain []lightclient.Place
	for root := range i.forkChoice.Ancestors(finalized) {
		slot, _ := i.forkChoice.Slot(root)
		chain = append(chain, lightclient.Place{Slot: slot, Root: root})
		if root == i.finalized {
			break
		}
	}
	slices.Reverse(chain)
	if err := i.light.Settle(chain); err != nil {
		logger.Warn(logger.Chain, "light client data of finalized blocks: %v", err)
	}
}

// finalize tells the store of a new finalized block, and deletes what peers no longer ask for.
func (i *Importer) finalize() error {
	root := i.forkChoice.Finalized().Root
	slot, ok := i.forkChoice.Slot(root)
	if !ok || root == i.anchor {
		return nil
	}
	if root != i.finalized {
		if err := i.store.Settle(root); err != nil {
			return err
		}
		i.finalized = root
	}
	// One whose state is being saved comes first, though a later one may be final by now. On a slow disk there would
	// else always be a later one.
	if i.next == (lightclient.Place{}) {
		i.next = lightclient.Place{Slot: slot, Root: root}
	}
	if i.store.Saving(i.next.Root) {
		return nil
	}
	if stored, err := i.store.HasState(i.next.Slot, i.next.Root); err != nil {
		return err
	} else if !stored {
		s, err := i.State(root)
		if err != nil {
			return err
		}
		i.store.SaveState(slot, root, s)
		i.next = lightclient.Place{Slot: slot, Root: root}
		return nil
	}
	if err := i.store.Finalize(i.next.Slot, i.next.Root); err != nil {
		return err
	}
	i.anchor, i.next = i.next.Root, lightclient.Place{}
	epoch := transition.ComputeEpochAtSlot(i.config, i.forkChoice.CurrentSlot())
	before := func(epochs types.Epoch) types.Slot {
		return transition.ComputeStartSlotAtEpoch(i.config, epoch-min(epoch, epochs))
	}
	return i.store.Expire(before(i.config.MinEpochsForBlockRequests()), before(i.config.MinEpochsForDataColumnSidecarsRequests))
}
