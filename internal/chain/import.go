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
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Receive takes a message that passed the gossip checks.
func (c *Chain) Receive(from peer.ID, message any) {
	switch m := message.(type) {
	case *izar.SignedBeaconBlock:
		c.importBlock(m, func(err error) {
			if err != nil {
				logger.Warn(logger.Chain, "block of slot %d from %s: %v", m.Message.Slot, from, err)
			}
		})
	case *izar.SignedExecutionPayloadEnvelope:
		c.importPayload(m, func(err error) {
			if err != nil {
				logger.Warn(logger.Chain, "payload of block %x from %s: %v", m.Message.BeaconBlockRoot, from, err)
			}
		})
	case *izar.DataColumnSidecar:
		c.addColumns(m)
	case *izar.SingleAttestation:
		c.votes[m.Data] = append(c.votes[m.Data], m.AttesterIndex)
	case *izar.PayloadAttestationMessage:
		if err := c.Importer.OnPayloadVote(m); err != nil {
			logger.Warn(logger.Chain, "payload vote for block %x: %v", m.Data.BeaconBlockRoot, err)
		}
	case *izar.AttesterSlashing:
		if err := c.Importer.OnAttesterSlashing(m); err != nil {
			logger.Warn(logger.Chain, "attester slashing: %v", err)
		}
	}
}

// Missing keeps a gossip message until what it lacks is there, and then has it checked again.
func (c *Chain) Missing(from peer.ID, message any, missing *validate.Missing, check func() (*validate.Pending, error)) {
	if c.Wanted != nil {
		c.Wanted(from, *missing)
	}
	large := true
	switch message.(type) {
	case *izar.SingleAttestation, *izar.PayloadAttestationMessage, *izar.SignedExecutionPayloadBid:
		large = false
	}
	c.parked.add(*missing, c.Importer.ForkChoice().CurrentSlot(), large, func() {
		pending, err := check()
		var missing *validate.Missing
		if errors.As(err, &missing) {
			c.Missing(from, message, missing, check)
		}
		if err != nil {
			return
		}
		c.group.Go(func() {
			select {
			case c.verifying <- struct{}{}:
			case <-c.ctx.Done():
				return
			}
			err := pending.Verify()
			<-c.verifying
			if err != nil {
				return
			}
			c.post(func() {
				if pending.Accept() == nil {
					c.Receive(from, message)
				}
			})
		})
	})
}

// blockImport is a block whose state transition is running or waiting to.
type blockImport struct{ done []func(error) }

// importBlock imports a block, and then calls done.
func (c *Chain) importBlock(signed *izar.SignedBeaconBlock, done func(error)) {
	c.advance()
	pending, err := c.Importer.CheckBlock(signed)
	if errors.Is(err, forkchoice.ErrEarly) && signed.Message.Slot == c.Importer.ForkChoice().CurrentSlot()+1 {
		// The sender's clock is ahead of ours by less than gossip allows for.
		c.after(c.untilNextSlot(), func() { c.importBlock(signed, done) })
		return
	}
	if err != nil || pending == nil {
		done(err)
		return
	}
	if running := c.blocks[pending.Root]; running != nil {
		running.done = append(running.done, done)
		return
	}
	running := &blockImport{done: []func(error){done}}
	c.blocks[pending.Root] = running
	c.transitions.add(func() func() {
		err := pending.Transition()
		return func() {
			delete(c.blocks, pending.Root)
			c.addBlock(pending, err, running.done)
		}
	})
}

func (c *Chain) addBlock(pending *importer.PendingBlock, err error, done []func(error)) {
	c.advance()
	if err = c.Importer.AddBlock(pending, err); err == nil {
		c.updateHead()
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
	c.group.Go(func() {
		timer := c.Clock.NewTimer(wait)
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
	signed  *izar.SignedExecutionPayloadEnvelope
	request *izar.NewPayloadRequest
	status  *execution.PayloadStatus
	// failed is set if the execution client gave no answer.
	failed     bool
	recovering bool
	done       []func(error)
}

// importPayload imports the payload of an imported block, and then calls done.
func (c *Chain) importPayload(signed *izar.SignedExecutionPayloadEnvelope, done func(error)) {
	root := signed.Message.BeaconBlockRoot
	if p := c.payloads[root]; p != nil {
		p.done = append(p.done, done)
		return
	}
	request, err := c.Importer.CheckExecutionPayloadEnvelope(signed)
	if err != nil || request == nil {
		done(err)
		return
	}
	p := &payloadImport{signed: signed, request: request, done: []func(error){done}}
	c.payloads[root] = p
	c.judge(root, p)
}

// judge asks the execution client about a payload.
func (c *Chain) judge(root types.Root, p *payloadImport) {
	p.failed = false
	c.engine.add(func() func() {
		var status execution.PayloadStatus
		hash, err := execution.BlockHash(c.Config, &p.signed.Message)
		if err == nil && hash != p.signed.Message.Payload.BlockHash {
			status = execution.PayloadStatus{Validity: execution.Invalid, Reason: fmt.Sprintf("its hash is %x", hash)}
		} else if err == nil {
			status, err = c.Engine.NewPayload(c.ctx, p.request)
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
	if p == nil || p.status == nil {
		return
	}
	if p.status.Validity != execution.Invalid && len(c.missingColumns(root, p)) > 0 {
		c.recover(root, p)
		return
	}
	err := c.Importer.OnPayloadStatus(p.signed, *p.status)
	c.updateHead()
	c.endPayload(root, err)
	if err == nil {
		c.parked.release(validate.Missing{Block: root, Payload: true})
	}
}

func (c *Chain) endPayload(root types.Root, err error) {
	p := c.payloads[root]
	delete(c.payloads, root)
	for _, f := range p.done {
		f(err)
	}
}

// missingColumns returns the columns that a payload still waits for.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fork-choice.md#modified-is_data_available
func (c *Chain) missingColumns(root types.Root, p *payloadImport) []types.ColumnIndex {
	epoch := transition.ComputeEpochAtSlot(c.Config, types.Slot(p.signed.Message.Payload.SlotNumber))
	now := transition.ComputeEpochAtSlot(c.Config, c.Importer.ForkChoice().CurrentSlot())
	if len(p.request.VersionedHashes) == 0 || epoch+c.Config.MinEpochsForDataColumnSidecarsRequests < now {
		return nil
	}
	return c.columns.Missing(root)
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

// addColumns takes verified columns of one imported block.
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
	if err := c.Store.PutColumns(fresh); err != nil {
		logger.Error(logger.Chain, "store columns of block %x: %v", fresh[0].BeaconBlockRoot, err)
	}
	c.finishPayload(fresh[0].BeaconBlockRoot)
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
func (c *Chain) ImportBlock(ctx context.Context, signed *izar.SignedBeaconBlock) error {
	return c.wait(ctx, func(done func(error)) { c.importBlock(signed, done) })
}

// ImportPayload imports the payload of an imported block. It waits until the block's columns are there.
func (c *Chain) ImportPayload(ctx context.Context, signed *izar.SignedExecutionPayloadEnvelope) error {
	return c.wait(ctx, func(done func(error)) { c.importPayload(signed, done) })
}

// ImportColumns verifies columns of imported blocks, and takes those that are good. It returns an error
// if any is not.
func (c *Chain) ImportColumns(ctx context.Context, sidecars []*izar.DataColumnSidecar) error {
	for _, sidecar := range sidecars {
		var commitments []types.KZGCommitment
		var err error
		if doErr := c.Do(ctx, func(*validate.Checker) {
			var s *izar.BeaconState
			if s, err = c.Importer.State(sidecar.BeaconBlockRoot); err == nil {
				commitments = s.LatestExecutionPayloadBid.BlobKZGCommitments
				if s.Slot != sidecar.Slot {
					err = fmt.Errorf("column of slot %d for a block of slot %d", sidecar.Slot, s.Slot)
				}
			}
		}); doErr != nil {
			return doErr
		}
		if err != nil {
			return err
		}
		if err := da.CheckSidecar(sidecar, commitments); err != nil {
			return err
		}
		if err := da.VerifySidecar(sidecar, commitments); err != nil {
			return err
		}
		if err := c.Do(ctx, func(*validate.Checker) { c.addColumns(sidecar) }); err != nil {
			return err
		}
	}
	return nil
}

// WaitingFor returns the columns that payloads wait for, by block.
func (c *Chain) WaitingFor(ctx context.Context) (map[types.Root][]types.ColumnIndex, error) {
	waiting := map[types.Root][]types.ColumnIndex{}
	err := c.Do(ctx, func(*validate.Checker) {
		for root, p := range c.payloads {
			if missing := c.missingColumns(root, p); len(missing) > 0 {
				waiting[root] = missing
			}
		}
	})
	return waiting, err
}
