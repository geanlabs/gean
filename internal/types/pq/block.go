package pq

import "github.com/geanlabs/gean/internal/types"

type Checkpoint struct {
	Epoch types.Epoch
	Root  types.Root
}

type AttestationData struct {
	Slot            types.Slot
	Index           types.CommitteeIndex
	BeaconBlockRoot types.Root
	Source          Checkpoint
	Target          Checkpoint
}

// Attestation's gap (2) is its removed signature: the block's proof covers it.
type Attestation struct {
	AggregationBits []byte          `ssz-index:"0" ssz-type:"progressive-bitlist"`
	Data            AttestationData `ssz-index:"1"`
	CommitteeBits   []byte          `ssz-index:"3" ssz-type:"bitvector" ssz-bitsize:"16" dynssz-bitsize:"MAX_COMMITTEES_PER_SLOT_PQ"`
}

type SingleAttestation struct {
	CommitteeIndex types.CommitteeIndex
	AttesterIndex  types.ValidatorIndex
	Data           AttestationData
	Signature      XMSSSignature
}

type IndexedAttestation struct {
	AttestingIndices []types.ValidatorIndex `ssz-index:"0" ssz-type:"progressive-list"`
	Data             AttestationData        `ssz-index:"1"`
	Proof            []byte                 `ssz-index:"2" ssz-max:"1048576" dynssz-max:"MAX_STARK_PROOF_SIZE"`
}

type AttesterSlashing struct {
	Attestation1 IndexedAttestation
	Attestation2 IndexedAttestation
}

type AggregateAndProof struct {
	AggregatorIndex types.ValidatorIndex
	Aggregate       Attestation
	Proof           []byte `ssz-max:"1048576" dynssz-max:"MAX_STARK_PROOF_SIZE"`
}

type SignedAggregateAndProof struct {
	Message   AggregateAndProof
	Signature XMSSSignature
}

type Eth1Data struct {
	DepositRoot  types.Root
	DepositCount uint64
	BlockHash    types.Hash32
}

type BeaconBlockHeader struct {
	Slot          types.Slot
	ProposerIndex types.ValidatorIndex
	ParentRoot    types.Root
	StateRoot     types.Root
	BodyRoot      types.Root
}

type SignedBeaconBlockHeader struct {
	Message   BeaconBlockHeader
	Signature XMSSSignature
}

type ProposerSlashing struct {
	SignedHeader1 SignedBeaconBlockHeader
	SignedHeader2 SignedBeaconBlockHeader
}

type DepositData struct {
	Pubkey                types.BLSPubkey
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
	Signature             types.BLSSignature
}

type DepositMessage struct {
	Pubkey                types.BLSPubkey
	WithdrawalCredentials [32]byte
	Amount                types.Gwei
}

type Deposit struct {
	// Proof is a Merkle branch of DEPOSIT_CONTRACT_TREE_DEPTH + 1 nodes.
	Proof [33][32]byte
	Data  DepositData
}

// BeaconBlockBody's gaps are the removed voluntary exits, sync aggregate, BLS to execution
// changes (7 to 9) and payload attestations (11).
type BeaconBlockBody struct {
	RandaoReveal              VRFProof                  `ssz-index:"0"`
	Eth1Data                  Eth1Data                  `ssz-index:"1"`
	Graffiti                  [32]byte                  `ssz-index:"2"`
	ProposerSlashings         []ProposerSlashing        `ssz-index:"3" ssz-type:"progressive-list"`
	AttesterSlashings         []AttesterSlashing        `ssz-index:"4" ssz-type:"progressive-list"`
	Attestations              []Attestation             `ssz-index:"5" ssz-type:"progressive-list"`
	Deposits                  []Deposit                 `ssz-index:"6" ssz-type:"progressive-list"`
	SignedExecutionPayloadBid SignedExecutionPayloadBid `ssz-index:"10"`
	ParentExecutionRequests   ExecutionRequests         `ssz-index:"12"`
	Proof                     []byte                    `ssz-index:"13" ssz-max:"1048576" dynssz-max:"MAX_STARK_PROOF_SIZE"`
}

type BeaconBlock struct {
	Slot          types.Slot
	ProposerIndex types.ValidatorIndex
	ParentRoot    types.Root
	StateRoot     types.Root
	Body          BeaconBlockBody
}

type SignedBeaconBlock struct {
	Message   BeaconBlock
	Signature XMSSSignature
}

type PayloadAttestationData struct {
	BeaconBlockRoot   types.Root
	Slot              types.Slot
	PayloadPresent    bool
	BlobDataAvailable bool
}

type PayloadAttestationMessage struct {
	ValidatorIndex types.ValidatorIndex
	Data           PayloadAttestationData
	Signature      XMSSSignature
}

type Fork struct {
	PreviousVersion types.Version
	CurrentVersion  types.Version
	Epoch           types.Epoch
}

type ForkData struct {
	CurrentVersion        types.Version
	GenesisValidatorsRoot types.Root
}

type SigningData struct {
	ObjectRoot types.Root
	Domain     types.Domain
}
