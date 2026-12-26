package execution

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// quantity is a number as the JSON-RPC API writes it: hex with no leading zeros.
type quantity uint64

func (q quantity) MarshalText() ([]byte, error) {
	return []byte("0x" + strconv.FormatUint(uint64(q), 16)), nil
}

func (q *quantity) UnmarshalText(text []byte) error {
	digits, ok := strings.CutPrefix(string(text), "0x")
	if !ok {
		return fmt.Errorf("quantity %q has no 0x", text)
	}
	v, err := strconv.ParseUint(digits, 16, 64)
	*q = quantity(v)
	return err
}

// data is a byte string in hex.
type data []byte

func (d data) MarshalText() ([]byte, error) {
	return append([]byte("0x"), hex.EncodeToString(d)...), nil
}

func (d *data) UnmarshalText(text []byte) error {
	digits, ok := strings.CutPrefix(string(text), "0x")
	if !ok {
		return errors.New("data has no 0x")
	}
	b, err := hex.DecodeString(digits)
	*d = b
	return err
}

// hash is data of 32 bytes.
type hash [32]byte

func (h hash) MarshalText() ([]byte, error) { return data(h[:]).MarshalText() }

func (h *hash) UnmarshalText(text []byte) error {
	var d data
	if err := d.UnmarshalText(text); err != nil {
		return err
	}
	return setFixed(h[:], d)
}

func setFixed(dst []byte, src data) error {
	if len(src) != len(dst) {
		return fmt.Errorf("%d bytes, want %d", len(src), len(dst))
	}
	copy(dst, src)
	return nil
}

// fixed converts byte strings that must all have the length of T.
func fixed[T ~[48]byte](list []data) ([]T, error) {
	out := make([]T, len(list))
	for i, d := range list {
		if len(d) != len(out[i]) {
			return nil, fmt.Errorf("%d bytes, want %d", len(d), len(out[i]))
		}
		out[i] = T([48]byte(d))
	}
	return out, nil
}

// uint256 is a 256-bit quantity, which SSZ holds in little-endian bytes.
type uint256 types.Uint256

func (u uint256) int() *big.Int {
	bigEndian := u
	slices.Reverse(bigEndian[:])
	return new(big.Int).SetBytes(bigEndian[:])
}

func (u uint256) MarshalText() ([]byte, error) { return []byte("0x" + u.int().Text(16)), nil }

func (u *uint256) UnmarshalText(text []byte) error {
	digits, ok := strings.CutPrefix(string(text), "0x")
	v, valid := new(big.Int).SetString(digits, 16)
	if !ok || !valid || v.Sign() < 0 || v.BitLen() > 256 {
		return fmt.Errorf("%q is not a 256-bit quantity", text)
	}
	v.FillBytes(u[:])
	slices.Reverse(u[:])
	return nil
}

// payloadJSON is ExecutionPayloadV4. Its pointers tell a missing field from a zero one.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/amsterdam.md#executionpayloadv4
type payloadJSON struct {
	ParentHash      *hash             `json:"parentHash"`
	FeeRecipient    data              `json:"feeRecipient"`
	StateRoot       *hash             `json:"stateRoot"`
	ReceiptsRoot    *hash             `json:"receiptsRoot"`
	LogsBloom       data              `json:"logsBloom"`
	PrevRandao      *hash             `json:"prevRandao"`
	BlockNumber     *quantity         `json:"blockNumber"`
	GasLimit        *quantity         `json:"gasLimit"`
	GasUsed         *quantity         `json:"gasUsed"`
	Timestamp       *quantity         `json:"timestamp"`
	ExtraData       data              `json:"extraData"`
	BaseFeePerGas   *uint256          `json:"baseFeePerGas"`
	BlockHash       *hash             `json:"blockHash"`
	Transactions    []data            `json:"transactions"`
	Withdrawals     []*withdrawalJSON `json:"withdrawals"`
	BlobGasUsed     *quantity         `json:"blobGasUsed"`
	ExcessBlobGas   *quantity         `json:"excessBlobGas"`
	BlockAccessList data              `json:"blockAccessList"`
	SlotNumber      *quantity         `json:"slotNumber"`
}

// payloadV3JSON is ExecutionPayloadV3, which is the same without the last two fields.
//
// https://github.com/ethereum/execution-apis/blob/main/src/engine/cancun.md#executionpayloadv3
type payloadV3JSON struct {
	*payloadJSON
	// These hide the fields of that name.
	BlockAccessList *struct{} `json:"blockAccessList,omitempty"`
	SlotNumber      *struct{} `json:"slotNumber,omitempty"`
}

type withdrawalJSON struct {
	Index          quantity `json:"index"`
	ValidatorIndex quantity `json:"validatorIndex"`
	Address        data     `json:"address"`
	Amount         quantity `json:"amount"`
}

func ptr[T any](v T) *T { return &v }

func payloadToJSON(p *izar.ExecutionPayload) *payloadJSON {
	transactions := make([]data, len(p.Transactions))
	for i, transaction := range p.Transactions {
		transactions[i] = transaction
	}
	return &payloadJSON{
		ParentHash:      ptr(hash(p.ParentHash)),
		FeeRecipient:    p.FeeRecipient[:],
		StateRoot:       ptr(hash(p.StateRoot)),
		ReceiptsRoot:    ptr(hash(p.ReceiptsRoot)),
		LogsBloom:       p.LogsBloom[:],
		PrevRandao:      ptr(hash(p.PrevRandao)),
		BlockNumber:     ptr(quantity(p.BlockNumber)),
		GasLimit:        ptr(quantity(p.GasLimit)),
		GasUsed:         ptr(quantity(p.GasUsed)),
		Timestamp:       ptr(quantity(p.Timestamp)),
		ExtraData:       nonNil(p.ExtraData),
		BaseFeePerGas:   ptr(uint256(p.BaseFeePerGas)),
		BlockHash:       ptr(hash(p.BlockHash)),
		Transactions:    transactions,
		Withdrawals:     withdrawalsToJSON(p.Withdrawals),
		BlobGasUsed:     ptr(quantity(p.BlobGasUsed)),
		ExcessBlobGas:   ptr(quantity(p.ExcessBlobGas)),
		BlockAccessList: nonNil(p.BlockAccessList),
		SlotNumber:      ptr(quantity(p.SlotNumber)),
	}
}

// nonNil makes empty data encode as 0x rather than null.
func nonNil(b []byte) data {
	if b == nil {
		return data{}
	}
	return b
}

func withdrawalsToJSON(withdrawals []izar.Withdrawal) []*withdrawalJSON {
	out := make([]*withdrawalJSON, len(withdrawals))
	for i := range withdrawals {
		w := &withdrawals[i]
		out[i] = &withdrawalJSON{quantity(w.Index), quantity(w.ValidatorIndex), w.Address[:], quantity(w.Amount)}
	}
	return out
}

func (j *payloadJSON) payload() (*izar.ExecutionPayload, error) {
	if j.ParentHash == nil || j.StateRoot == nil || j.ReceiptsRoot == nil || j.PrevRandao == nil ||
		j.BlockNumber == nil || j.GasLimit == nil || j.GasUsed == nil || j.Timestamp == nil ||
		j.ExtraData == nil || j.BaseFeePerGas == nil || j.BlockHash == nil || j.Transactions == nil ||
		j.Withdrawals == nil || j.BlobGasUsed == nil || j.ExcessBlobGas == nil || j.BlockAccessList == nil ||
		j.SlotNumber == nil {
		return nil, errors.New("payload lacks a field")
	}
	p := &izar.ExecutionPayload{
		ParentHash:      types.Hash32(*j.ParentHash),
		StateRoot:       *j.StateRoot,
		ReceiptsRoot:    *j.ReceiptsRoot,
		PrevRandao:      *j.PrevRandao,
		BlockNumber:     uint64(*j.BlockNumber),
		GasLimit:        uint64(*j.GasLimit),
		GasUsed:         uint64(*j.GasUsed),
		Timestamp:       uint64(*j.Timestamp),
		ExtraData:       j.ExtraData,
		BaseFeePerGas:   types.Uint256(*j.BaseFeePerGas),
		BlockHash:       types.Hash32(*j.BlockHash),
		BlobGasUsed:     uint64(*j.BlobGasUsed),
		ExcessBlobGas:   uint64(*j.ExcessBlobGas),
		BlockAccessList: j.BlockAccessList,
		SlotNumber:      uint64(*j.SlotNumber),
	}
	if err := setFixed(p.FeeRecipient[:], j.FeeRecipient); err != nil {
		return nil, fmt.Errorf("fee recipient: %w", err)
	}
	if err := setFixed(p.LogsBloom[:], j.LogsBloom); err != nil {
		return nil, fmt.Errorf("logs bloom: %w", err)
	}
	for _, transaction := range j.Transactions {
		p.Transactions = append(p.Transactions, transaction)
	}
	for _, w := range j.Withdrawals {
		if w == nil {
			return nil, errors.New("null withdrawal")
		}
		withdrawal := izar.Withdrawal{
			Index:          types.WithdrawalIndex(w.Index),
			ValidatorIndex: types.ValidatorIndex(w.ValidatorIndex),
			Amount:         types.Gwei(w.Amount),
		}
		if err := setFixed(withdrawal.Address[:], w.Address); err != nil {
			return nil, fmt.Errorf("withdrawal address: %w", err)
		}
		p.Withdrawals = append(p.Withdrawals, withdrawal)
	}
	return p, nil
}
