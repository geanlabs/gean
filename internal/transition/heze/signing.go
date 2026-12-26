package heze

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// SignatureVerifier returns an error if signature is not the aggregate of a signature of message by each key.
type SignatureVerifier func(keys []types.BLSPubkey, message types.Root, signature types.BLSSignature) error

// Keys verifies signatures, and keeps the public keys it has seen: to decompress and check one takes longer than to add
// it to an aggregate. It keeps no more than validators, builders and withdrawals have ever used, as a block can name no
// other key. It is safe for concurrent use.
type Keys struct {
	parsed sync.Map // of types.BLSPubkey to *bls.PublicKey
}

// Verify is a SignatureVerifier. It parses new keys in parallel, as an attester slashing may have more than 100,000.
func (k *Keys) Verify(keys []types.BLSPubkey, message types.Root, signature types.BLSSignature) error {
	parsed := make([]*bls.PublicKey, len(keys))
	var group errgroup.Group
	size := max(64, (len(keys)+runtime.GOMAXPROCS(0)-1)/runtime.GOMAXPROCS(0))
	for start := 0; start < len(keys); start += size {
		group.Go(func() error {
			for i := start; i < min(start+size, len(keys)); i++ {
				var err error
				if parsed[i], err = k.parse(keys[i]); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	return bls.Verify(parsed, message, signature)
}

func (k *Keys) parse(compressed types.BLSPubkey) (*bls.PublicKey, error) {
	if known, ok := k.parsed.Load(compressed); ok {
		return known.(*bls.PublicKey), nil
	}
	key, err := bls.ParsePublicKey(compressed)
	if err != nil {
		return nil, err
	}
	known, _ := k.parsed.LoadOrStore(compressed, key)
	return known.(*bls.PublicKey), nil
}

// VerifySyncAggregate accepts the signature of a sync committee of which nobody took part.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/bls.md#eth_fast_aggregate_verify
func VerifySyncAggregate(verify SignatureVerifier, keys []types.BLSPubkey, message types.Root, signature types.BLSSignature) error {
	if len(keys) == 0 && signature == infinitySignature {
		return nil
	}
	return verify(keys, message, signature)
}

// verifyOne verifies the signature of one key of the object that is pointed to.
func (p *BlockProcessor) verifyOne(key types.BLSPubkey, object any, domain types.Domain, signature types.BLSSignature) error {
	message, err := computeSigningRoot(p.config, object, domain)
	if err != nil {
		return err
	}
	return p.verify([]types.BLSPubkey{key}, message, signature)
}

// verifyAll verifies the signature of validators, each as often as it is in indices, of the object that is pointed to.
func (p *BlockProcessor) verifyAll(indices []types.ValidatorIndex, object any, domainType [4]byte, epoch types.Epoch, signature types.BLSSignature) error {
	if len(indices) == 0 {
		return errors.New("nobody signed")
	}
	keys := make([]types.BLSPubkey, len(indices))
	for i, index := range indices {
		if uint64(index) >= uint64(len(p.state.Validators)) {
			return fmt.Errorf("unknown validator %d", index)
		}
		keys[i] = p.state.Validators[index].Pubkey
	}
	message, err := computeSigningRoot(p.config, object, getDomain(p.state, domainType, epoch))
	if err != nil {
		return err
	}
	return p.verify(keys, message, signature)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_domain
func getDomain(s *heze.BeaconState, domainType [4]byte, epoch types.Epoch) types.Domain {
	version := s.Fork.CurrentVersion
	if epoch < s.Fork.Epoch {
		version = s.Fork.PreviousVersion
	}
	return transition.ComputeDomain(domainType, version, s.GenesisValidatorsRoot)
}

// computeSigningRoot takes a pointer to the object.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_signing_root
func computeSigningRoot(c *types.Config, object any, domain types.Domain) (types.Root, error) {
	root, err := c.SSZ().HashTreeRoot(object)
	return signingRoot(root, domain), err
}

// signingRoot is compute_signing_root of an object by its root.
func signingRoot(root types.Root, domain types.Domain) types.Root {
	return sha256.Sum256(slices.Concat(root[:], domain[:]))
}

// SigningRoot returns what a validator signs with its BLS key for an object, on the chain with a genesis validators root.
// Most objects are given as a pointer to their container. An epoch is that of a randao reveal, a slot that of the proof of
// who aggregates votes, and a message of the sync committee is signed without its other fields.
func SigningRoot(c *types.Config, genesisValidatorsRoot types.Root, object any) (types.Root, error) {
	var domainType [4]byte
	var epoch types.Epoch
	at := func(slot types.Slot) types.Epoch { return computeEpochAtSlot(c, slot) }
	switch o := object.(type) {
	case *fulu.BeaconBlock:
		domainType, epoch = domainBeaconProposer, at(o.Slot)
	case *gloas.BeaconBlock:
		domainType, epoch = domainBeaconProposer, at(o.Slot)
	case *heze.BeaconBlock:
		domainType, epoch = domainBeaconProposer, at(o.Slot)
	case types.Epoch:
		domainType, epoch, object = domainRandao, o, &o
	case *izar.AttestationData:
		domainType, epoch = domainBeaconAttester, o.Target.Epoch
	case types.Slot:
		domainType, epoch, object = domainSelectionProof, at(o), &o
	case *fulu.AggregateAndProof:
		domainType, epoch = domainAggregateAndProof, at(o.Aggregate.Data.Slot)
	case *heze.AggregateAndProof:
		domainType, epoch = domainAggregateAndProof, at(o.Aggregate.Data.Slot)
	case *izar.PayloadAttestationData:
		domainType, epoch = domainPTCAttester, at(o.Slot)
	case *gloas.ExecutionPayloadEnvelope:
		domainType, epoch = domainBeaconBuilder, at(types.Slot(o.Payload.SlotNumber))
	case *izar.ExecutionPayloadEnvelope:
		domainType, epoch = domainBeaconBuilder, at(types.Slot(o.Payload.SlotNumber))
	case *izar.ProposerPreferences:
		domainType, epoch = domainProposerPreferences, at(o.ProposalSlot)
	case *heze.SyncCommitteeMessage:
		domainType, epoch, object = domainSyncCommittee, at(o.Slot), &o.BeaconBlockRoot
	case *SyncAggregatorSelection:
		domainType, epoch = domainSyncCommitteeSelectionProof, at(o.Slot)
	case *heze.ContributionAndProof:
		domainType, epoch = domainContributionAndProof, at(o.Contribution.Slot)
	default:
		return types.Root{}, fmt.Errorf("validators do not sign %T with BLS keys", object)
	}
	if c.ForkAt(epoch) == types.Izar {
		return types.Root{}, fmt.Errorf("epoch %d is of Izar, in which nobody signs %T with a BLS key", epoch, object)
	}
	return computeSigningRoot(c, object, transition.ComputeDomain(domainType, c.ComputeForkVersion(epoch), genesisValidatorsRoot))
}
