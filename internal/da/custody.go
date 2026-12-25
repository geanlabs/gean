// Package da decides whether a block's blob data is available: it picks the columns a node samples,
// checks them against the commitments in the block, and rebuilds the rest from half of them.
package da

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// NumberOfColumns is CELLS_PER_EXT_BLOB, which both presets share.
const NumberOfColumns = 128

// CustodyGroups returns the groups, in ascending order, that the node with this discovery ID holds
// when it advertises count of them.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/das-core.md#get_custody_groups
func CustodyGroups(c *types.Config, nodeID [32]byte, count uint64) ([]uint64, error) {
	if count > c.NumberOfCustodyGroups {
		return nil, fmt.Errorf("%d custody groups of %d", count, c.NumberOfCustodyGroups)
	}
	groups := make([]uint64, 0, count)
	if count == c.NumberOfCustodyGroups {
		for group := range count {
			groups = append(groups, group)
		}
		return groups, nil
	}
	// The ID is a number, big-endian in the ENR and little-endian where the spec hashes it.
	id := nodeID
	slices.Reverse(id[:])
	for uint64(len(groups)) < count {
		digest := sha256.Sum256(id[:])
		if group := binary.LittleEndian.Uint64(digest[:8]) % c.NumberOfCustodyGroups; !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
		for i := range id {
			if id[i]++; id[i] != 0 {
				break
			}
		}
	}
	slices.Sort(groups)
	return groups, nil
}

// ColumnsForCustodyGroup returns the columns of a group.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/das-core.md#compute_columns_for_custody_group
func ColumnsForCustodyGroup(c *types.Config, group uint64) ([]types.ColumnIndex, error) {
	if group >= c.NumberOfCustodyGroups {
		return nil, fmt.Errorf("custody group %d of %d", group, c.NumberOfCustodyGroups)
	}
	var columns []types.ColumnIndex
	for i := range NumberOfColumns / c.NumberOfCustodyGroups {
		columns = append(columns, types.ColumnIndex(c.NumberOfCustodyGroups*i+group))
	}
	return columns, nil
}

// SampledColumns returns the columns, in ascending order, that a node must have before it takes a
// block's data as available.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/das-core.md#custody-sampling
func SampledColumns(c *types.Config, nodeID [32]byte, custodyGroupCount uint64) ([]types.ColumnIndex, error) {
	groups, err := CustodyGroups(c, nodeID, max(c.SamplesPerSlot, custodyGroupCount))
	if err != nil {
		return nil, err
	}
	var columns []types.ColumnIndex
	for _, group := range groups {
		of, err := ColumnsForCustodyGroup(c, group)
		if err != nil {
			return nil, err
		}
		columns = append(columns, of...)
	}
	slices.Sort(columns)
	return columns, nil
}

// ValidatorsCustodyRequirement returns how many groups a node must hold for the validators attached
// to it. The state is the latest finalized one.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/validator.md#validator-custody
func ValidatorsCustodyRequirement(c *types.Config, s *izar.BeaconState, indices []types.ValidatorIndex) uint64 {
	total := types.Gwei(0)
	for _, index := range indices {
		if uint64(index) < uint64(len(s.Validators)) {
			total += s.Validators[index].EffectiveBalance
		}
	}
	return min(max(uint64(total/c.BalancePerAdditionalCustodyGroup), c.ValidatorCustodyRequirement), c.NumberOfCustodyGroups)
}

// SubnetForColumn returns the gossip subnet a column is sent on.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#new-compute_subnet_for_data_column_sidecar
func SubnetForColumn(c *types.Config, column types.ColumnIndex) uint64 {
	return uint64(column) % c.DataColumnSidecarSubnetCount
}
