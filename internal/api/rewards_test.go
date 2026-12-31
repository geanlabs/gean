package api

import (
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

func balances(s *versioned.State) []types.Gwei {
	if s.Izar != nil {
		return s.Izar.Balances
	}
	return s.AsHeze().Balances
}

// withdrawals returns those of a block. From Gloas on, only its post state has them.
func withdrawals(b *versioned.Block, s *versioned.State) []izar.Withdrawal {
	if b.Fulu != nil {
		return b.Fulu.Message.Body.ExecutionPayload.Withdrawals
	}
	if s.Izar != nil {
		return s.Izar.PayloadExpectedWithdrawals
	}
	return s.AsHeze().PayloadExpectedWithdrawals
}

// amount reads a number of an answer.
func amount(t *testing.T, value any, path string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(at(t, value, path).(string), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// checkBlockRewards compares the rewards of the block at a slot with what it did to the balances.
func (f *fixture) checkBlockRewards(slot types.Slot, block *versioned.Block) (total, sync int64) {
	f.t.Helper()
	parent, err := f.node.StateOf(f.t.Context(), block.Header().ParentRoot)
	if err != nil {
		f.t.Fatal(err)
	}
	before, err := f.node.Importer.Rules().Advance(parent, slot)
	if err != nil {
		f.t.Fatal(err)
	}
	after, err := f.node.StateAt(f.t.Context(), slot)
	if err != nil {
		f.t.Fatal(err)
	}
	changes := map[int]int64{}
	for i, balance := range balances(after) {
		changes[i] = int64(balance) - int64(balances(before)[i]) //nolint:gosec // They are of some validators.
	}

	for _, w := range withdrawals(block, after) {
		changes[int(w.ValidatorIndex)] += int64(w.Amount) //nolint:gosec // It is of a validator.
	}

	code, got := f.get("GET", fmt.Sprintf("/eth/v1/beacon/rewards/blocks/%d", slot), "")
	if code != 200 {
		f.t.Fatalf("slot %d: status %d, %v", slot, code, got)
	}
	total = amount(f.t, got, "data.total")
	if sum := amount(f.t, got, "data.attestations") + amount(f.t, got, "data.sync_aggregate"); sum != total {
		f.t.Errorf("slot %d: total %d, but the parts are %d", slot, total, sum)
	}
	changes[int(amount(f.t, got, "data.proposer_index"))] -= total

	code, got = f.get("POST", fmt.Sprintf("/eth/v1/beacon/rewards/sync_committee/%d", slot), "")
	if want := map[bool]int{true: 400, false: 200}[block.Izar != nil]; code != want {
		f.t.Fatalf("slot %d: status %d of the sync committee, want %d", slot, code, want)
	}
	if code == 200 {
		for _, one := range at(f.t, got, "data").([]any) {
			reward := amount(f.t, one, "reward")
			changes[int(amount(f.t, one, "validator_index"))] -= reward
			sync += reward
		}
	}
	for i, change := range changes {
		if change != 0 {
			f.t.Errorf("slot %d: %d Gwei of validator %d are not in the rewards", slot, change, i)
		}
	}
	return total, sync
}

// checkAttestationRewards compares the rewards of an epoch with what the end of the next one did to the balances. It
// returns how many validators got something and how many lost.
func (f *fixture) checkAttestationRewards(epoch types.Epoch) (up, down int) {
	f.t.Helper()
	last := types.Slot(uint64(epoch+2)*f.config.SlotsPerEpoch - 1)
	before, err := f.node.StateAt(f.t.Context(), last)
	if err != nil {
		f.t.Fatal(err)
	}
	after, err := f.node.Importer.Rules().Advance(before, last+1)
	if err != nil {
		f.t.Fatal(err)
	}
	code, got := f.get("POST", fmt.Sprintf("/eth/v1/beacon/rewards/attestations/%d", epoch), "")
	if code != 200 {
		f.t.Fatalf("epoch %d: status %d, %v", epoch, code, got)
	}
	ideal := at(f.t, got, "data.ideal_rewards.31")
	for _, one := range at(f.t, got, "data.total_rewards").([]any) {
		i := amount(f.t, one, "validator_index")
		sum := int64(0)
		for _, part := range []string{"head", "target", "source", "inactivity"} {
			sum += amount(f.t, one, part)
		}
		if change := int64(balances(after)[i]) - int64(balances(before)[i]); sum != change { //nolint:gosec // They are of some validators.
			f.t.Errorf("epoch %d: validator %d got %d, but its balance changed by %d", epoch, i, sum, change)
		}
		if sum > 0 {
			up++
			if before.Izar == nil && (at(f.t, one, "target") != at(f.t, ideal, "target") || at(f.t, one, "head") != at(f.t, ideal, "head")) {
				f.t.Errorf("epoch %d: validator %d did all right, but got %v, not %v", epoch, i, one, ideal)
			}
		} else if sum < 0 {
			down++
		}
	}
	return up, down
}

func TestRewardsInIzar(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, slot := range []int{26, 32, 40, 42} {
		b := f.blocks[min(slot, 41)-1]
		total, _ := f.checkBlockRewards(types.Slot(slot), &versioned.Block{Izar: b.Signed}) //nolint:gosec // It is a slot.
		if total == 0 {
			t.Errorf("the block of slot %d paid nothing", slot)
		}
	}
	for epoch := types.Epoch(2); epoch < 4; epoch++ {
		if up, _ := f.checkAttestationRewards(epoch); up == 0 {
			t.Errorf("no validator got anything in epoch %d", epoch)
		}
	}
	for path, want := range map[string]int{
		// The states from before the finalized block are gone.
		"attestations/1": 404,
		"attestations/4": 404, "attestations/5": 404, "attestations/18446744073709551615": 404, "attestations/x": 400,
		"sync_committee/41": 404, "sync_committee/42": 400,
	} {
		if code, _ := f.get("POST", "/eth/v1/beacon/rewards/"+path, ""); code != want {
			t.Errorf("%s: status %d, want %d", path, code, want)
		}
	}
	for _, id := range []string{"genesis", "2", "41"} {
		if code, _ := f.get("GET", "/eth/v1/beacon/rewards/blocks/"+id, ""); code != 404 {
			t.Errorf("block %s: status %d, want 404", id, code)
		}
	}
	// The second time, the same votes pay nothing, and take nothing from what the first got.
	b := f.blocks[39]
	twice := *b.Signed
	twice.Message.Body.Attestations = slices.Concat(b.Signed.Message.Body.Attestations, b.Signed.Message.Body.Attestations)
	once, err := f.node.Importer.Rules().BlockRewards(&versioned.State{Izar: f.blocks[38].State}, &versioned.Block{Izar: b.Signed})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.node.Importer.Rules().BlockRewards(&versioned.State{Izar: f.blocks[38].State}, &versioned.Block{Izar: &twice}); err != nil || got != once {
		t.Errorf("the votes twice: %+v, %v, want %+v", got, err, once)
	}
	_, ideals := f.get("POST", "/eth/v1/beacon/rewards/attestations/2", "")
	if rows := at(t, ideals, "data.ideal_rewards").([]any); len(rows) != int(f.config.MaxEffectiveBalanceIzar/f.config.EffectiveBalanceIncrement) { //nolint:gosec // It is small.
		t.Errorf("ideal rewards of %d balances", len(rows))
	}
	key := hexString(f.blocks[0].State.Validators[3].Pubkey[:])
	code, got := f.get("POST", "/eth/v1/beacon/rewards/attestations/2", `["5","`+key+`"]`)
	if list := at(t, got, "data.total_rewards").([]any); code != 200 || len(list) != 2 || at(t, list[0], "validator_index") != "3" || at(t, list[1], "validator_index") != "5" {
		t.Errorf("status %d, rewards of %v, want those of 3 and 5", code, list)
	}
	// Votes of epoch 4 count to the end of slot 47.
	for slot, want := range []int{47: 404, 48: 200} {
		if want == 0 {
			continue
		}
		f.clock.Set(clock.FromUnixMilli(f.node.GenesisTimeMs + uint64(slot)*f.config.SlotDurationMs)) //nolint:gosec // It is a slot.
		if code, _ := f.get("POST", "/eth/v1/beacon/rewards/attestations/4", ""); code != want {
			t.Errorf("in slot %d: status %d, want %d", slot, code, want)
		}
	}
	// The blocks up to there may be missing only here.
	f.behind = true
	for epoch, want := range map[int]int{3: 200, 4: 503} {
		if code, _ := f.get("POST", fmt.Sprintf("/eth/v1/beacon/rewards/attestations/%d", epoch), ""); code != want {
			t.Errorf("epoch %d while syncing: status %d, want %d", epoch, code, want)
		}
	}
}

// The validators do their duties in every other slot, so half of them lose, and the chain gets into an inactivity leak.
func TestRewardsInALeak(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 1000)
	perEpoch := types.Slot(f.config.SlotsPerEpoch)
	for slot := types.Slot(1); slot < 8*perEpoch; slot++ {
		total, sync := f.checkBlockRewards(slot, f.propose(slot))
		if voted := slot%2 == 0; (total > 0) != voted || (sync > 0) != voted {
			t.Errorf("slot %d: %d for the proposer and %d for the sync committee", slot, total, sync)
		}
		if slot%2 == 1 {
			f.attest(slot)
		}
		f.clock.Advance(f.untilSlot(slot + 1))
		if epoch := types.Epoch(slot / perEpoch); slot%perEpoch == perEpoch-1 && epoch > 0 {
			up, down := f.checkAttestationRewards(epoch - 1)
			// It takes more than 4 epochs without finality.
			if leak := epoch-1 > 4; down != testchain.Validators/2 || (up == 0) != leak {
				t.Errorf("epoch %d: %d validators got something, and %d lost", epoch-1, up, down)
			}
		}
	}
}
