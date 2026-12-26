package execution

import (
	"bytes"
	"crypto/sha256"
	"math/big"
	"slices"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// orderedTrieRoot returns the root of the Merkle Patricia trie that maps the RLP encoding of each index
// to the value there. go-ethereum has one, in a package that brings its database with it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#new-compute_ordered_trie_root
func orderedTrieRoot(values [][]byte) (common.Hash, error) {
	if len(values) == 0 {
		return crypto.Keccak256Hash(rlp.EmptyString), nil
	}
	entries := make([]trieEntry, len(values))
	for i, value := range values {
		for _, b := range rlp.AppendUint64(nil, uint64(i)) {
			entries[i].key = append(entries[i].key, b>>4, b&0xf)
		}
		entries[i].value = value
	}
	slices.SortFunc(entries, func(a, b trieEntry) int { return bytes.Compare(a.key, b.key) })
	root, err := trieNode(entries, 0)
	return crypto.Keccak256Hash(root), err
}

type trieEntry struct {
	key   []byte // one nibble a byte
	value []byte
}

// trieNode encodes the node that holds entries, which are sorted and share the first depth nibbles.
// No key is the start of another, as they are RLP encodings.
func trieNode(entries []trieEntry, depth int) ([]byte, error) {
	first, last := entries[0].key[depth:], entries[len(entries)-1].key[depth:]
	if len(entries) == 1 {
		return rlp.EncodeToBytes([][]byte{hexPrefix(first, 0x20), entries[0].value})
	}
	shared := 0
	for first[shared] == last[shared] {
		shared++
	}
	if shared > 0 {
		child, err := trieChild(entries, depth+shared)
		if err != nil {
			return nil, err
		}
		return rlp.EncodeToBytes([]any{hexPrefix(first[:shared], 0), child})
	}
	branch := make([]rlp.RawValue, 17)
	for i := range branch {
		branch[i] = rlp.EmptyString
	}
	for start := 0; start < len(entries); {
		nibble, end := entries[start].key[depth], start+1
		for end < len(entries) && entries[end].key[depth] == nibble {
			end++
		}
		child, err := trieChild(entries[start:end], depth+1)
		if err != nil {
			return nil, err
		}
		branch[nibble], start = child, end
	}
	return rlp.EncodeToBytes(branch)
}

// trieChild returns how a node refers to its child: by hash, unless the child is shorter than one.
func trieChild(entries []trieEntry, depth int) (rlp.RawValue, error) {
	node, err := trieNode(entries, depth)
	if err != nil || len(node) < common.HashLength {
		return node, err
	}
	return rlp.EncodeToBytes(crypto.Keccak256(node))
}

// hexPrefix packs a path's nibbles into bytes behind the flag of its node and whether it is odd.
func hexPrefix(path []byte, flag byte) []byte {
	out := []byte{flag}
	if len(path)%2 == 1 {
		out[0] |= 0x10 | path[0]
		path = path[1:]
	}
	for i := 0; i < len(path); i += 2 {
		out = append(out, path[i]<<4|path[i+1])
	}
	return out
}

// emptyListHash is the hash of an empty list, which every header has for its uncles.
var emptyListHash = crypto.Keccak256(rlp.EmptyList)

// BlockHash returns the hash of the execution block that an envelope's payload describes.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#new-compute_execution_block_hash
func BlockHash(c *types.Config, envelope *izar.ExecutionPayloadEnvelope) (types.Hash32, error) {
	p := &envelope.Payload
	transactionsRoot, err := orderedTrieRoot(p.Transactions)
	if err != nil {
		return types.Hash32{}, err
	}
	withdrawals := make([][]byte, len(p.Withdrawals))
	for i, w := range p.Withdrawals {
		if withdrawals[i], err = rlp.EncodeToBytes(w); err != nil {
			return types.Hash32{}, err
		}
	}
	withdrawalsRoot, err := orderedTrieRoot(withdrawals)
	if err != nil {
		return types.Hash32{}, err
	}
	requests, err := encodeRequests(c, &envelope.ExecutionRequests)
	if err != nil {
		return types.Hash32{}, err
	}
	requestsHash := sha256.New()
	for _, request := range requests {
		hash := sha256.Sum256(request)
		requestsHash.Write(hash[:])
	}
	baseFee := slices.Clone(p.BaseFeePerGas[:])
	slices.Reverse(baseFee) // SSZ is little-endian
	fields := []any{
		p.ParentHash,
		emptyListHash,
		p.FeeRecipient,
		p.StateRoot,
		transactionsRoot,
		p.ReceiptsRoot,
		p.LogsBloom,
		uint64(0), // difficulty
		p.BlockNumber,
		p.GasLimit,
		p.GasUsed,
		p.Timestamp,
		p.ExtraData,
		p.PrevRandao,
		[8]byte{}, // nonce
		new(big.Int).SetBytes(baseFee),
		withdrawalsRoot,
		p.BlobGasUsed,
		p.ExcessBlobGas,
		envelope.ParentBeaconBlockRoot,
		requestsHash.Sum(nil),
	}
	if !ofFulu(c, types.Slot(p.SlotNumber)) {
		fields = append(fields, crypto.Keccak256(p.BlockAccessList), p.SlotNumber)
	}
	header, err := rlp.EncodeToBytes(fields)
	return types.Hash32(crypto.Keccak256Hash(header)), err
}
