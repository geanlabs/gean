package api

import (
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// fuluHeader checks a header of a block of Fulu, which has that of the block's payload.
func (c *lightClient) fuluHeader(what string, h *fulu.LightClientHeader) {
	c.t.Helper()
	block := c.blocks[c.hash(&h.Beacon)]
	if block == nil || block.Fulu == nil {
		c.t.Fatalf("%s: the header of slot %d is of no block of Fulu", what, h.Beacon.Slot)
	}
	if h.Execution.BlockHash != block.Fulu.Message.Body.ExecutionPayload.BlockHash ||
		!proves(c.hash(&h.Execution), h.ExecutionBranch[:], fulu.ExecutionPayloadGindex, h.Beacon.BodyRoot) {
		c.t.Errorf("%s: the payload of slot %d is not proven", what, h.Beacon.Slot)
	}
}

func (c *lightClient) fuluFinality(what string, attested, finalized *fulu.LightClientHeader, branch [7]types.Root) {
	c.t.Helper()
	root := types.Root{}
	if finalized.Beacon.Slot > 0 {
		c.fuluHeader(what, finalized)
		root = c.hash(&finalized.Beacon)
	}
	if !proves(root, branch[:], fulu.FinalizedRootGindex, attested.Beacon.StateRoot) {
		c.t.Errorf("%s: finalized slot %d is not proven", what, finalized.Beacon.Slot)
	}
}

// sameSSZ checks that a path has the same data in SSZ.
func (c *lightClient) sameSSZ(path string, data any, prefix ...byte) {
	c.t.Helper()
	encoded, err := c.config.SSZ().MarshalSSZ(data)
	if got := c.do("GET", path, "application/octet-stream", ""); err != nil || got.Body.String() != string(prefix)+string(encoded) {
		c.t.Errorf("%s: other data in SSZ: status %d, %v", path, got.Code, err)
	}
}

// Light clients get data of Fulu's blocks in Fulu's containers, and in Gloas's once what they follow is of that.
func TestLightClientFromFulu(t *testing.T) {
	t.Parallel()
	const gloasEpoch = 5
	f := newFuluFixture(t, gloasEpoch)
	c := &lightClient{f, map[types.Root]*versioned.Block{}, map[types.Slot]types.Root{}}
	perEpoch := types.Slot(f.config.SlotsPerEpoch)
	const base = "/eth/v1/beacon/light_client/"
	var finalizedInFulu, broughtForward bool
	last := 8*perEpoch + 1
	for slot := types.Slot(1); slot <= last; slot++ {
		block := f.propose(slot)
		c.roots[slot] = f.hash(block.Message())
		c.blocks[c.roots[slot]] = block
		if slot > 1 {
			finality, optimistic := f.ask("GET", base+"finality_update", ""), f.ask("GET", base+"optimistic_update", "")
			fork := f.config.ForkAt(f.epoch(slot - 1))
			if got := at(t, finality, "version"); got != fork.String() || at(t, optimistic, "version") != got {
				t.Fatalf("slot %d: updates of %v, want %s", slot, got, fork)
			}
			what := fmt.Sprintf("update of slot %d", slot)
			if fork == types.Fulu {
				u, o := new(fulu.LightClientFinalityUpdate), new(fulu.LightClientOptimisticUpdate)
				f.read(finality, "data", u)
				f.read(optimistic, "data", o)
				c.fuluHeader(what, &u.AttestedHeader)
				c.fuluFinality(what, &u.AttestedHeader, &u.FinalizedHeader, u.FinalityBranch)
				if u.SignatureSlot != slot || o.SignatureSlot != slot || f.hash(&o.AttestedHeader) != f.hash(&u.AttestedHeader) ||
					f.hash(&o.SyncAggregate) != f.hash(&c.body(block).SyncAggregate) || f.hash(&u.SyncAggregate) != f.hash(&o.SyncAggregate) {
					t.Errorf("%s is not what its block signed", what)
				}
				c.sameSSZ(base+"finality_update", u)
				c.sameSSZ(base+"optimistic_update", o)
				finalizedInFulu = finalizedInFulu || u.FinalizedHeader.Beacon.Slot > 0
			} else {
				u, o := new(gloas.LightClientFinalityUpdate), new(gloas.LightClientOptimisticUpdate)
				f.read(finality, "data", u)
				f.read(optimistic, "data", o)
				c.signature(what, &u.AttestedHeader, &u.SyncAggregate, slot)
				c.signature(what, &o.AttestedHeader, &o.SyncAggregate, slot)
				c.finality(what, &u.AttestedHeader, &u.FinalizedHeader, u.FinalityBranch)
				of := c.blocks[f.hash(&u.FinalizedHeader.Beacon)]
				broughtForward = broughtForward || of != nil && of.Fulu != nil
			}
		}
		f.attest(slot)
		f.clock.Advance(f.untilSlot(slot + 1))
	}
	if finalized := f.node.Summary().FinalizedSlot; !finalizedInFulu || !broughtForward || finalized < gloasEpoch*perEpoch {
		t.Fatalf("finalized slot %d, in Fulu %t, of Fulu in Gloas %t", finalized, finalizedInFulu, broughtForward)
	}

	// These are stored, but for the last one.
	for slot := perEpoch; slot < gloasEpoch*perEpoch; slot += perEpoch {
		what, path, b := fmt.Sprintf("bootstrap of slot %d", slot), base+"bootstrap/"+hexRoot(c.roots[slot]), new(fulu.LightClientBootstrap)
		got := f.ask("GET", path, "")
		f.read(got, "data", b)
		c.fuluHeader(what, &b.Header)
		if at(t, got, "version") != "fulu" || f.hash(&b.Header.Beacon) != c.roots[slot] ||
			!proves(f.hash(&b.CurrentSyncCommittee), b.CurrentSyncCommitteeBranch[:], fulu.CurrentSyncCommitteeGindex, b.Header.Beacon.StateRoot) {
			t.Errorf("%s is wrong", what)
		}
		c.sameSSZ(path, b)
	}
	c.bootstrap(gloasEpoch * perEpoch)

	const query = base + "updates?start_period=0&count=1"
	list, _ := f.ask("GET", query, "").([]any)
	if len(list) != 1 || at(t, list[0], "version") != "fulu" {
		t.Fatalf("updates %.300v, want one of Fulu", list)
	}
	u := new(fulu.LightClientUpdate)
	f.read(list[0], "data", u)
	c.fuluHeader("best update", &u.AttestedHeader)
	c.fuluFinality("best update", &u.AttestedHeader, &u.FinalizedHeader, u.FinalityBranch)
	if !proves(f.hash(&u.NextSyncCommittee), u.NextSyncCommitteeBranch[:], fulu.NextSyncCommitteeGindex, u.AttestedHeader.Beacon.StateRoot) {
		t.Error("the next committee is not proven")
	}
	encoded, err := f.config.SSZ().MarshalSSZ(u)
	if err != nil {
		t.Fatal(err)
	}
	digest := f.config.ComputeForkDigest(f.node.GenesisRoot, f.epoch(u.AttestedHeader.Beacon.Slot))
	c.sameSSZ(query, u, append(binary.LittleEndian.AppendUint64(nil, uint64(4+len(encoded))), digest[:]...)...)
}
