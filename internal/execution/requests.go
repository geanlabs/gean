package execution

import (
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// The types of execution requests, in the order a payload lists them.
const (
	depositRequestType = iota
	withdrawalRequestType
	consolidationRequestType
	builderDepositRequestType
	builderExitRequestType
	validatorPQRegistrationRequestType
	builderPQRegistrationRequestType
)

// encodeRequests writes each kind of request that has any as its type and its SSZ list.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze/beacon-chain.md#modified-get_execution_requests_list
func encodeRequests(c *types.Config, r *izar.ExecutionRequests) ([]data, error) {
	out := []data{}
	err := errors.Join(
		encodeList(c, &out, depositRequestType, r.Deposits),
		encodeList(c, &out, withdrawalRequestType, r.Withdrawals),
		encodeList(c, &out, consolidationRequestType, r.Consolidations),
		encodeList(c, &out, builderDepositRequestType, r.BuilderDeposits),
		encodeList(c, &out, builderExitRequestType, r.BuilderExits),
		encodeList(c, &out, validatorPQRegistrationRequestType, r.ValidatorPQRegistrations),
		encodeList(c, &out, builderPQRegistrationRequestType, r.BuilderPQRegistrations),
	)
	return out, err
}

// encodeList relies on every request having a fixed size: such a list is its elements' encodings,
// one after another.
func encodeList[T any](c *types.Config, out *[]data, requestType byte, requests []T) error {
	if len(requests) == 0 {
		return nil
	}
	encoded := data{requestType}
	for i := range requests {
		b, err := c.SSZ().MarshalSSZ(&requests[i])
		if err != nil {
			return err
		}
		encoded = append(encoded, b...)
	}
	*out = append(*out, encoded)
	return nil
}

// decodeRequests reads what encodeRequests writes, with the types in strictly ascending order.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze/validator.md#modified-get_execution_requests
func decodeRequests(c *types.Config, list []data) (*izar.ExecutionRequests, error) {
	r := &izar.ExecutionRequests{}
	previous := -1
	for _, request := range list {
		if len(request) < 2 {
			return nil, errors.New("execution request without data")
		}
		requestType, encoded := int(request[0]), request[1:]
		if requestType <= previous {
			return nil, fmt.Errorf("execution request type %d after %d", requestType, previous)
		}
		previous = requestType
		var err error
		switch requestType {
		case depositRequestType:
			r.Deposits, err = decodeList[izar.DepositRequest](c, encoded)
		case withdrawalRequestType:
			r.Withdrawals, err = decodeList[izar.WithdrawalRequest](c, encoded)
		case consolidationRequestType:
			r.Consolidations, err = decodeList[izar.ConsolidationRequest](c, encoded)
		case builderDepositRequestType:
			r.BuilderDeposits, err = decodeList[izar.BuilderDepositRequest](c, encoded)
		case builderExitRequestType:
			r.BuilderExits, err = decodeList[izar.BuilderExitRequest](c, encoded)
		case validatorPQRegistrationRequestType:
			r.ValidatorPQRegistrations, err = decodeList[izar.ValidatorPQRegistrationRequest](c, encoded)
		case builderPQRegistrationRequestType:
			r.BuilderPQRegistrations, err = decodeList[izar.BuilderPQRegistrationRequest](c, encoded)
		default:
			err = errors.New("unknown type")
		}
		if err != nil {
			return nil, fmt.Errorf("execution requests of type %d: %w", requestType, err)
		}
	}
	return r, nil
}

func decodeList[T any](c *types.Config, encoded []byte) ([]T, error) {
	var zero T
	size, err := c.SSZ().SizeSSZ(&zero)
	if err != nil {
		return nil, err
	}
	if len(encoded)%size != 0 {
		return nil, fmt.Errorf("%d bytes, not a multiple of %d", len(encoded), size)
	}
	requests := make([]T, len(encoded)/size)
	for i := range requests {
		if err := c.SSZ().UnmarshalSSZ(&requests[i], encoded[i*size:(i+1)*size]); err != nil {
			return nil, err
		}
	}
	return requests, nil
}
