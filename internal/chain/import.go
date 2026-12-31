package chain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Receive takes a message that passed the gossip checks. It is from no peer if this node's validators
// made it.
func (c *Chain) Receive(from peer.ID, message any) {
	c.events.sendGossip(message)
	switch m := message.(type) {
	case *fulu.SignedBeaconBlock, *gloas.SignedBeaconBlock, *heze.SignedBeaconBlock, *izar.SignedBeaconBlock:
		block := versioned.BlockOf(m)
		c.seen(block.Header().ProposerIndex, block.Slot())
		c.importBlock(block, func(err error) {
			if err != nil {
				logger.Warn(logger.Chain, "block of slot %d from %s: %v", block.Slot(), from, err)
			}
		})
	case *gloas.SignedExecutionPayloadEnvelope, *heze.SignedExecutionPayloadEnvelope, *izar.SignedExecutionPayloadEnvelope:
		envelope := versioned.EnvelopeOf(m)
		c.importPayload(envelope, func(err error) {
			if err != nil {
				logger.Warn(logger.Chain, "payload of block %x from %s: %v", envelope.Message().BeaconBlockRoot, from, err)
			}
		})
	case *fulu.DataColumnSidecar:
		column, err := da.FromFulu(c.Config, m)
		if err != nil {
			logger.Warn(logger.Chain, "column of slot %d from %s: %v", m.SignedBlockHeader.Message.Slot, from, err)
			return
		}
		c.addColumns(column)
	case *izar.DataColumnSidecar:
		c.addColumns(m)
	case *heze.SingleAttestation:
		c.seen(m.AttesterIndex, m.Data.Slot)
		c.votes[m.Data] = append(c.votes[m.Data], m.AttesterIndex)
		c.blsPool.AddVote(m)
	case *fulu.SignedAggregateAndProof:
		c.countAggregate(&m.Heze().Message.Aggregate)
	case *heze.SignedAggregateAndProof:
		c.countAggregate(&m.Message.Aggregate)
	case *izar.SingleAttestation:
		c.seen(m.AttesterIndex, m.Data.Slot)
		c.votes[m.Data] = append(c.votes[m.Data], m.AttesterIndex)
		c.pool.AddAttestation(m)
	case *heze.PayloadAttestationMessage:
		c.countPayloadVote(&versioned.PayloadAttestationMessage{BLS: m})
		c.blsPool.AddPayloadVote(m)
	case *heze.SyncCommitteeMessage:
		c.blsPool.AddSyncMessage(m)
	case *heze.SignedContributionAndProof:
		c.blsPool.AddContribution(&m.Message.Contribution)
	case *heze.SignedVoluntaryExit:
		c.blsPool.AddExit(m)
	case *heze.SignedBLSToExecutionChange:
		c.blsPool.AddCredentialChange(m)
	case *izar.PayloadAttestationMessage:
		c.countPayloadVote(&versioned.PayloadAttestationMessage{Izar: m})
	case *heze.SignedExecutionPayloadBid:
		c.addBid(&versioned.Bid{BLS: m})
	case *izar.SignedExecutionPayloadBid:
		c.addBid(&versioned.Bid{Izar: m})
	case *heze.ProposerSlashing:
		c.blsPool.AddProposerSlashing(m)
	case *izar.ProposerSlashing:
		c.pool.AddProposerSlashing(m)
	case *heze.SignedProposerPreferences:
		c.prefer(from, &m.Message)
	case *izar.SignedProposerPreferences:
		c.prefer(from, &m.Message)
	case *fulu.AttesterSlashing:
		slashing := m.Heze()
		c.blsPool.AddAttesterSlashing(slashing)
		c.countSlashing(&versioned.AttesterSlashing{BLS: slashing})
	case *heze.AttesterSlashing:
		c.blsPool.AddAttesterSlashing(m)
		c.countSlashing(&versioned.AttesterSlashing{BLS: m})
	case *izar.AttesterSlashing:
		c.pool.AddAttesterSlashing(m)
		c.countSlashing(&versioned.AttesterSlashing{Izar: m})
	default:
		logger.Error(logger.Chain, "nothing takes a %T", message)
	}
}

func (c *Chain) countAggregate(aggregate *heze.Attestation) {
	voters, err := c.Importer.Attesters(&versioned.Attestation{BLS: aggregate})
	if err != nil {
		logger.Warn(logger.Chain, "aggregate of slot %d: %v", aggregate.Data.Slot, err)
		return
	}
	for _, voter := range voters {
		c.seen(voter, aggregate.Data.Slot)
	}
	c.votes[aggregate.Data] = append(c.votes[aggregate.Data], voters...)
	c.blsPool.AddAggregate(aggregate)
}

func (c *Chain) countPayloadVote(message *versioned.PayloadAttestationMessage) {
	data := message.Data()
	c.seen(message.Validator(), data.Slot)
	if err := c.Importer.OnPayloadVote(message); err != nil {
		logger.Warn(logger.Chain, "payload vote for block %x: %v", data.BeaconBlockRoot, err)
	}
}

// prefer keeps the preferences of this node's validators, which come from no peer.
func (c *Chain) prefer(from peer.ID, preferences *izar.ProposerPreferences) {
	if from == "" {
		c.Prefer(map[types.ValidatorIndex]PayloadPreference{
			preferences.ValidatorIndex: {FeeRecipient: preferences.FeeRecipient, GasLimit: preferences.TargetGasLimit},
		})
	}
}

func (c *Chain) countSlashing(slashing *versioned.AttesterSlashing) {
	if err := c.Importer.OnAttesterSlashing(slashing); err != nil {
		logger.Warn(logger.Chain, "attester slashing: %v", err)
	}
}

// seen records that a validator sent a message of a slot.
func (c *Chain) seen(validator types.ValidatorIndex, slot types.Slot) {
	epoch, current := transition.ComputeEpochAtSlot(c.Config, slot), transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot())
	for old := range c.live {
		if old+1 < current {
			delete(c.live, old)
		}
	}
	if epoch+1 < current || epoch > current {
		return
	}
	if c.live[epoch] == nil {
		c.live[epoch] = map[types.ValidatorIndex]bool{}
	}
	c.live[epoch][validator] = true
}

// Missing keeps a gossip message until what it lacks is there, and then has it checked again.
func (c *Chain) Missing(from peer.ID, message any, missing *validate.Missing, check func() (*validate.Pending, error)) {
	if c.Wanted != nil {
		c.Wanted(from, *missing)
	}
	large := true
	switch message.(type) {
	case *heze.SingleAttestation, *heze.PayloadAttestationMessage, *heze.SignedExecutionPayloadBid, *heze.SignedAggregateAndProof,
		*fulu.SignedAggregateAndProof,
		*izar.SingleAttestation, *izar.PayloadAttestationMessage, *izar.SignedExecutionPayloadBid:
		large = false
	}
	c.parked.add(*missing, c.Importer.ForkChoice().CurrentSlot(), large, func() {
		attempt := c.Telemetry.Again(message)
		pending, err := check()
		var missing *validate.Missing
		if errors.As(err, &missing) {
			c.Missing(from, message, missing, check)
		}
		if err != nil {
			attempt.Judged(validate.Rejected(err), err)
			return
		}
		c.group.Go(func() {
			select {
			case c.verifying <- struct{}{}:
			case <-c.ctx.Done():
				attempt.Judged(false, c.ctx.Err())
				return
			}
			err := pending.Verify()
			<-c.verifying
			if err != nil {
				attempt.Judged(true, err)
				return
			}
			c.post(func() {
				err := pending.Accept()
				attempt.Judged(false, err)
				if err == nil {
					c.Receive(from, message)
				}
			})
		})
	})
}

// blockImport is a block whose state transition is running or waiting to, or one of Fulu whose payload is.
type blockImport struct {
	pending *importer.PendingBlock
	done    []func(error)
	// applied is set once the transition has run, and err is what it returned.
	applied bool
	err     error
}

// importBlock imports a block, and then calls done.
func (c *Chain) importBlock(signed *versioned.Block, done func(error)) {
	now := c.advance()
	pending, err := c.Importer.CheckBlock(signed)
	if errors.Is(err, forkchoice.ErrEarly) && signed.Slot() == c.Importer.ForkChoice().CurrentSlot()+1 {
		// The sender's clock is ahead of ours by less than gossip allows for.
		c.after(c.untilSlotAfter(now), func() { c.importBlock(signed, done) })
		return
	}
	if err != nil {
		c.Telemetry.Failed(signed.Value(), types.Root{}, telemetry.Import, false)
		c.Telemetry.Verified(signed, types.Root{}, importer.Verification{})
	}
	if err != nil || pending == nil {
		done(err)
		return
	}
	if running := c.blocks[pending.Root]; running != nil {
		running.done = append(running.done, done)
		return
	}
	running := &blockImport{pending: pending, done: []func(error){done}}
	c.blocks[pending.Root] = running
	if signed.Fulu != nil {
		c.importPayloadWithin(running)
	}
	c.transitions.add(func() func() {
		err := pending.Transition()
		c.Telemetry.Verified(signed, pending.Root, pending.Verification)
		return func() {
			running.applied, running.err = true, err
			if signed.Fulu != nil {
				c.finishPayload(pending.Root)
				return
			}
			delete(c.blocks, pending.Root)
			c.addBlock(pending, err, running.done)
		}
	})
}

// importPayloadWithin has the payload in a block of Fulu judged while the block's transition runs. The block is only
// imported once both are done and its blob data is here.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/fork-choice.md#modified-on_block
func (c *Chain) importPayloadWithin(b *blockImport) {
	root, block := b.pending.Root, &b.pending.Signed.Fulu.Message
	p := &payloadImport{
		block: b, signed: b.pending.Signed.Value(), slot: block.Slot, commitments: block.Body.BlobKZGCommitments,
		request: block.NewPayloadRequest(versionedHashes(block.Body.BlobKZGCommitments)),
	}
	c.payloads[root] = p
	c.noteData(root, p)
	c.judge(root, p)
	c.takeBlobs(root, p)
}

func versionedHashes(commitments []types.KZGCommitment) []types.VersionedHash {
	hashes := make([]types.VersionedHash, len(commitments))
	for i, commitment := range commitments {
		hashes[i] = execution.VersionedHash(commitment)
	}
	return hashes
}

// takeBlobs is takeColumns for a block of Fulu, for which the execution client has whole blobs.
func (c *Chain) takeBlobs(root types.Root, p *payloadImport) {
	missing := c.lacks(p.slot, root)
	if len(p.commitments) == 0 || len(missing) == 0 || p.slot+1 < c.CurrentSlot() {
		return
	}
	block := p.block.pending.Signed.Fulu
	c.group.Go(func() {
		sidecars, err := c.columnsFromBlobs(block, root, p.request.VersionedHashes, missing)
		if err != nil {
			logger.Warn(logger.Chain, "ask the execution client for the blobs of block %x: %v", root, err)
			return
		}
		for _, sidecar := range sidecars {
			if err := c.Submit(c.ctx, sidecar); err != nil && !errors.Is(err, validate.ErrSeen) {
				logger.Warn(logger.Chain, "column %d of block %x from the execution client: %v", sidecar.Index, root, err)
			}
		}
	})
}

func (c *Chain) columnsFromBlobs(block *fulu.SignedBeaconBlock, root types.Root, hashes []types.VersionedHash, wanted []types.ColumnIndex) (
	[]*fulu.DataColumnSidecar, error) {
	blobs, proofs, err := c.Engine.GetBlobs(c.ctx, hashes)
	if err != nil || len(blobs) == 0 {
		return nil, err
	}
	all, err := da.Sidecars(block.Message.Slot, root, blobs, proofs)
	if err != nil {
		return nil, err
	}
	toFulu, err := da.ToFulu(c.Config, block)
	if err != nil {
		return nil, err
	}
	var columns []*fulu.DataColumnSidecar
	for _, index := range wanted {
		columns = append(columns, toFulu(all[index]))
	}
	return columns, nil
}

func (c *Chain) addBlock(pending *importer.PendingBlock, err error, done []func(error)) {
	c.advance()
	if err = c.Importer.AddBlock(pending, err); err == nil {
		c.Telemetry.Reached(pending.Signed.Value(), pending.Root, telemetry.Import)
		block, bid := pending.Signed.Header(), pending.Signed.Bid()
		c.seen(block.ProposerIndex, block.Slot)
		c.events.send(BlockEvent{block.Slot, pending.Root, bid, c.view.Load().optimistic})
		c.updateHead()
		c.prepareEpoch(block.Slot + 1)
		if bid != nil {
			c.takeColumns(block.Slot, pending.Root, versionedHashes(bid.BlobKZGCommitments))
		} else if held := c.columns.Held(pending.Root); len(held) > 0 {
			// These came before the block.
			c.storeColumns(held)
		}
	} else {
		c.Telemetry.Failed(pending.Signed.Value(), pending.Root, telemetry.Import, c.Importer.Invalid(pending.Root))
	}
	for _, f := range done {
		f(err)
	}
	// What waits for an invalid block is refused in turn. A block that is refused for another reason may
	// yet come with a good signature.
	if err == nil || c.Importer.Invalid(pending.Root) {
		c.parked.release(validate.Missing{Block: pending.Root})
	}
}

// after has the chain's goroutine call f later.
func (c *Chain) after(wait time.Duration, f func()) {
	timer := c.Clock.NewTimer(wait)
	c.group.Go(func() {
		defer timer.Stop()
		select {
		case <-timer.C():
			c.post(f)
		case <-c.ctx.Done():
		}
	})
}

// payloadImport is a payload that waits for the execution client's judgement or for its blob data.
type payloadImport struct {
	// envelope is what brought the payload, or nil if it is in block, which is of Fulu.
	envelope *versioned.Envelope
	block    *blockImport
	// signed is the message that has it.
	signed      any
	slot        types.Slot
	commitments []types.KZGCommitment
	request     *izar.NewPayloadRequest
	status      *execution.PayloadStatus
	// failed is set if the execution client gave no answer.
	failed     bool
	recovering bool
	// available is set once the blob data is known to be here.
	available bool
	done      []func(error)
}

// importPayload imports the payload of an imported block, and then calls done.
func (c *Chain) importPayload(signed *versioned.Envelope, done func(error)) {
	root := signed.Message().BeaconBlockRoot
	if p := c.payloads[root]; p != nil {
		p.done = append(p.done, done)
		return
	}
	request, err := c.Importer.CheckExecutionPayloadEnvelope(signed)
	if err != nil {
		c.Telemetry.Failed(signed.Value(), root, telemetry.Import, false)
	}
	if err != nil || request == nil {
		done(err)
		return
	}
	s, err := c.Importer.State(root)
	if err != nil {
		done(err)
		return
	}
	p := &payloadImport{
		envelope: signed, signed: signed.Value(), slot: signed.Slot(), commitments: s.LatestBid().BlobKZGCommitments,
		request: request, done: []func(error){done},
	}
	c.payloads[root] = p
	c.noteData(root, p)
	store := c.Importer.ForkChoice()
	if slot, _ := store.Slot(root); c.nowMs() < store.SlotStartMs(slot)+store.DueMs(c.Config.PayloadDueBPS) {
		c.timely[root] = true
	}
	c.judge(root, p)
	// The execution client may have got the transactions since the block came.
	c.takeColumns(signed.Slot(), root, request.VersionedHashes)
}

// takeColumns has the execution client asked for the columns that a new block lacks. It has those of transactions that
// were public before, so the block's data can be here, and get to peers, though its builder is slow to send it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#distributed-blob-publishing-using-blobs-retrieved-from-local-execution-layer-client
func (c *Chain) takeColumns(slot types.Slot, root types.Root, blobs []types.VersionedHash) {
	missing := c.lacks(slot, root)
	// The client drops the blobs of old blocks, and what this node made is published with its payload.
	if len(blobs) == 0 || len(missing) == 0 || slot+1 < c.CurrentSlot() || c.Made(root) != nil {
		return
	}
	c.group.Go(func() {
		columns, err := c.Engine.GetColumns(c.ctx, blobs, missing)
		if err != nil {
			logger.Warn(logger.Chain, "ask the execution client for the columns of block %x: %v", root, err)
			return
		}
		for _, column := range columns {
			column.Slot, column.BeaconBlockRoot = slot, root
			if err := c.Submit(c.ctx, column); err != nil && !errors.Is(err, validate.ErrSeen) {
				logger.Warn(logger.Chain, "column %d of block %x from the execution client: %v", column.Index, root, err)
			}
		}
	})
}

// judge asks the execution client about a payload.
func (c *Chain) judge(root types.Root, p *payloadImport) {
	p.failed = false
	c.engine.add(func() func() {
		var status execution.PayloadStatus
		hash, err := execution.BlockHash(c.Config, &izar.ExecutionPayloadEnvelope{
			Payload: p.request.ExecutionPayload, ExecutionRequests: p.request.ExecutionRequests, ParentBeaconBlockRoot: p.request.ParentBeaconBlockRoot,
		})
		if err == nil && hash != p.request.ExecutionPayload.BlockHash {
			status = execution.PayloadStatus{Validity: execution.Invalid, Reason: fmt.Sprintf("its hash is %x", hash)}
		} else if err == nil {
			status, err = c.Engine.NewPayload(c.ctx, p.request)
			c.Telemetry.Executed(p.signed, root, status.Status, err)
		}
		return func() {
			if err != nil {
				logger.Warn(logger.Chain, "have the payload of block %x executed: %v", root, err)
				p.failed = true
				return
			}
			p.status = &status
			c.finishPayload(root)
		}
	})
}

// finishPayload imports a payload that has all it needs.
func (c *Chain) finishPayload(root types.Root) {
	p := c.payloads[root]
	if p != nil && p.block != nil && p.block.applied && p.block.err != nil {
		// The rest does not matter to a block that is refused.
		c.finishBlockOfFulu(root, p)
		return
	}
	if p == nil || p.status == nil {
		return
	}
	if p.status.Validity != execution.Invalid && len(c.missingColumns(root, p)) > 0 {
		c.recover(root, p)
		return
	}
	if p.block != nil {
		if p.block.applied {
			c.finishBlockOfFulu(root, p)
		}
		return
	}
	err := c.Importer.OnPayloadStatus(p.envelope, *p.status)
	if err != nil {
		c.Telemetry.Failed(p.signed, root, telemetry.Import, p.status.Validity == execution.Invalid)
	} else {
		c.Telemetry.Reached(p.signed, root, telemetry.Import)
		envelope := p.envelope.Message()
		payload := &envelope.Payload
		c.events.send(PayloadEvent{
			types.Slot(payload.SlotNumber), root, envelope.BuilderIndex, payload.BlockHash, p.status.Validity != execution.Valid,
		})
	}
	c.updateHead()
	c.endPayload(root, err)
	if err == nil {
		c.parked.release(validate.Missing{Block: root, Payload: true})
	}
}

// finishBlockOfFulu imports a block that has its payload in it.
func (c *Chain) finishBlockOfFulu(root types.Root, p *payloadImport) {
	delete(c.payloads, root)
	delete(c.blocks, root)
	if p.status != nil {
		p.block.pending.Payload = *p.status
	}
	c.addBlock(p.block.pending, p.block.err, p.block.done)
}

func (c *Chain) endPayload(root types.Root, err error) {
	p := c.payloads[root]
	if p.block != nil {
		p.block.applied, p.block.err = true, err
		c.finishBlockOfFulu(root, p)
		return
	}
	delete(c.payloads, root)
	for _, f := range p.done {
		f(err)
	}
}

// missingColumns returns the columns that a payload still waits for.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#modified-is_data_available
func (c *Chain) missingColumns(root types.Root, p *payloadImport) []types.ColumnIndex {
	if len(p.commitments) == 0 || c.ColumnsExpired(p.slot) {
		return nil
	}
	return c.lacks(p.slot, root)
}

// noteData records when the blob data of a payload is found to be here.
func (c *Chain) noteData(root types.Root, p *payloadImport) {
	if p.available || c.ColumnsExpired(p.slot) || len(c.missingColumns(root, p)) > 0 {
		return
	}
	p.available = true
	c.Telemetry.Reached(p.signed, root, telemetry.DataAvailability)
}

// recover computes the columns that a payload lacks from the others, if there are enough.
func (c *Chain) recover(root types.Root, p *payloadImport) {
	if p.recovering || !c.columns.Recoverable(root) {
		return
	}
	p.recovering = true
	held := c.columns.Held(root)
	c.group.Go(func() {
		all, err := da.Recover(held)
		c.post(func() {
			if err != nil {
				logger.Error(logger.Chain, "recover the columns of block %x: %v", root, err)
				return
			}
			c.addColumns(all...)
		})
	})
}

// addColumns takes verified columns of one block, which has to be imported unless it is of Fulu.
func (c *Chain) addColumns(sidecars ...*izar.DataColumnSidecar) {
	fresh := sidecars[:0:0]
	for _, sidecar := range sidecars {
		if c.columns.Add(sidecar) {
			fresh = append(fresh, sidecar)
		}
	}
	if len(fresh) == 0 {
		return
	}
	root := fresh[0].BeaconBlockRoot
	// Those of a block that is yet to be imported are stored then.
	if c.Importer.ForkChoice().Contains(root) {
		c.storeColumns(fresh)
	}
	if p := c.payloads[root]; p != nil {
		c.noteData(root, p)
	}
	c.finishPayload(root)
}

func (c *Chain) storeColumns(sidecars []*izar.DataColumnSidecar) {
	if err := c.Store.PutColumns(sidecars); err != nil {
		logger.Error(logger.Chain, "store columns of block %x: %v", sidecars[0].BeaconBlockRoot, err)
	}
}

// wait has the chain's goroutine start something, and returns the error that it is done with.
func (c *Chain) wait(ctx context.Context, start func(done func(error))) error {
	result := make(chan error, 1)
	if err := c.Do(ctx, func(*validate.Checker) {
		start(func(err error) { result <- err })
	}); err != nil {
		return err
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

// ImportBlock imports a block that came another way than by gossip.
func (c *Chain) ImportBlock(ctx context.Context, signed *versioned.Block) error {
	return c.wait(ctx, func(done func(error)) { c.importBlock(signed, done) })
}

// ImportPayload imports the payload of an imported block. It waits until the block's columns are there.
func (c *Chain) ImportPayload(ctx context.Context, signed *versioned.Envelope) error {
	return c.wait(ctx, func(done func(error)) { c.importPayload(signed, done) })
}

// AddColumns takes verified columns of one imported block.
func (c *Chain) AddColumns(ctx context.Context, sidecars []*izar.DataColumnSidecar) error {
	if len(sidecars) == 0 {
		return nil
	}
	return c.Do(ctx, func(*validate.Checker) { c.addColumns(sidecars...) })
}

// Has reports whether fork choice holds a block.
func (c *Chain) Has(ctx context.Context, block types.Root) (has bool, err error) {
	err = c.Do(ctx, func(*validate.Checker) { has = c.Importer.ForkChoice().Contains(block) })
	return has, err
}

// Invalid reports whether a block was found to be invalid.
func (c *Chain) Invalid(ctx context.Context, block types.Root) (invalid bool, err error) {
	err = c.Do(ctx, func(*validate.Checker) { invalid = c.Importer.Invalid(block) })
	return invalid, err
}

// Prepend stores blocks from before the oldest one, newest first and without a gap.
func (c *Chain) Prepend(ctx context.Context, ancients []store.Ancient) (err error) {
	if doErr := c.Do(ctx, func(*validate.Checker) {
		if err = c.Store.Prepend(ancients); err == nil {
			err = c.updateView()
		}
	}); doErr != nil {
		return doErr
	}
	return err
}

// FinalizedState returns the post state of the finalized block.
func (c *Chain) FinalizedState(ctx context.Context) (s *versioned.State, err error) {
	if doErr := c.Do(ctx, func(*validate.Checker) {
		s, err = c.Importer.State(c.Importer.ForkChoice().Finalized().Root)
	}); doErr != nil {
		return nil, doErr
	}
	return s, err
}

// ColumnsExpired reports whether peers no longer keep the data columns of a slot.
func (c *Chain) ColumnsExpired(slot types.Slot) bool {
	epoch := transition.ComputeEpochAtSlot(c.Config, slot)
	return epoch+c.Config.MinEpochsForDataColumnSidecarsRequests < transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot())
}

// Lacking is a block with columns that are not here.
type Lacking struct {
	Slot        types.Slot
	Commitments []types.KZGCommitment
	Columns     []types.ColumnIndex
}

// WaitingFor returns what payloads wait for, by block.
func (c *Chain) WaitingFor(ctx context.Context) (waiting map[types.Root]Lacking, err error) {
	waiting = map[types.Root]Lacking{}
	doErr := c.Do(ctx, func(*validate.Checker) {
		for root, p := range c.payloads {
			missing := c.missingColumns(root, p)
			if len(missing) == 0 {
				continue
			}
			waiting[root] = Lacking{p.slot, p.commitments, missing}
		}
	})
	return waiting, errors.Join(doErr, err)
}
