package importer_test

import (
	"reflect"
	"sync"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// A block has the same post state whether its parent's state is advanced to its epoch before the block comes, during its
// import or by the import. The advanced state stays as it is.
func TestPrepareEpoch(t *testing.T) {
	c := testchain.New(t)
	epoch := types.Slot(c.Config.SlotsPerEpoch)
	chain := c.Extend(c.Genesis, int(epoch)-2)
	parent := chain[len(chain)-1]
	last := c.Build(parent, epoch-1, testchain.Options{})
	first := c.Build(last, epoch, testchain.Options{})
	for name, test := range map[string]struct {
		before []*testchain.Block
		block  *testchain.Block
	}{
		"the first slot":            {[]*testchain.Block{last}, first},
		"the first slot is skipped": {[]*testchain.Block{last}, c.Build(last, epoch+2, testchain.Options{})},
		"the last slot is skipped":  {nil, c.Build(parent, epoch, testchain.Options{})},
		"another parent":            {[]*testchain.Block{last}, c.Build(parent, epoch, testchain.Options{})},
	} {
		for _, when := range []string{"before", "never run", "at the same time"} {
			t.Run(name+", "+when, func(t *testing.T) {
				backend := storage.NewInMemoryBackend()
				i := newChain(t, c, backend)
				follow(t, i, chain...)
				follow(t, i, test.before...)
				head, block := i.ForkChoice().Head().Root, &versioned.Block{Izar: test.block.Signed}
				prepare, err := i.PrepareEpoch(head, 1)
				check(t, err)
				if again, err := i.PrepareEpoch(head, 1); again != nil || err != nil {
					t.Errorf("a state that was asked for is prepared again: %v", err)
				}
				check(t, i.OnTick(i.ForkChoice().SlotStartMs(test.block.Signed.Message.Slot)))
				if when == "before" {
					check(t, prepare())
				}
				var group sync.WaitGroup
				if when == "at the same time" {
					group.Go(func() {
						if err := prepare(); err != nil {
							t.Error(err)
						}
					})
				}
				check(t, i.OnBlock(block))
				group.Wait()

				if got := i.RecentState(test.block.Root); !reflect.DeepEqual(got.Izar, test.block.State) {
					t.Error("the post state is another")
				}
				prepared, err := i.Prepared(head, epoch)()
				check(t, err)
				want, err := i.Rules().Advance(i.RecentState(head), epoch)
				check(t, err)
				if !reflect.DeepEqual(prepared, want) {
					t.Error("the prepared state is not that of the epoch's start")
				}
				i.Wait()
				if stored, err := store.New(c.Config, backend).HasState(block.Slot(), test.block.Root); err != nil || !stored {
					t.Errorf("the first state of the epoch is stored: %t, %v", stored, err)
				}
			})
		}
	}
}
