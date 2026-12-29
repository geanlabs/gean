package importer

import transition "github.com/geanlabs/gean/internal/transition/izar"

// SetVerifier sets what checks the signatures from now on.
func (i *Importer) SetVerifier(verify transition.SignatureVerifier) { i.verify = newVerifier(verify) }

// Wait returns once no state is being saved.
func (i *Importer) Wait() { i.store.Wait() }

// States returns how many states of blocks are held in memory.
func (i *Importer) States() int { return len(i.states.bySlot()) }
