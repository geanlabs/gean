package types_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// A field that one container has and the other lacks, or has with another type, is not copied. These are all there are.
func TestSharedFields(t *testing.T) {
	for _, tt := range []struct {
		earlier, later         reflect.Type
		onlyEarlier, onlyLater []string
	}{
		{
			reflect.TypeFor[fulu.BeaconState](), reflect.TypeFor[gloas.BeaconState](),
			[]string{"LatestExecutionPayloadHeader"},
			[]string{
				"LatestBlockHash", "Builders", "NextWithdrawalBuilderIndex", "ExecutionPayloadAvailability", "BuilderPendingPayments",
				"BuilderPendingWithdrawals", "LatestExecutionPayloadBid", "PayloadExpectedWithdrawals", "PTCWindow",
			},
		},
		{
			reflect.TypeFor[fulu.BeaconState](), reflect.TypeFor[heze.BeaconState](),
			[]string{"Eth1Data", "Eth1DataVotes", "Eth1DepositIndex", "LatestExecutionPayloadHeader", "DepositRequestsStartIndex"},
			[]string{
				"LatestBlockHash", "Builders", "NextWithdrawalBuilderIndex", "ExecutionPayloadAvailability", "BuilderPendingPayments",
				"BuilderPendingWithdrawals", "LatestExecutionPayloadBid", "PayloadExpectedWithdrawals", "PTCWindow",
				"ValidatorPQRegistrations", "BuilderPQRegistrations",
			},
		},
		// The body, and its attestations and slashings, are copied by themselves.
		{reflect.TypeFor[fulu.BeaconBlock](), reflect.TypeFor[heze.BeaconBlock](), []string{"Body"}, []string{"Body"}},
		{
			reflect.TypeFor[fulu.BeaconBlockBody](), reflect.TypeFor[heze.BeaconBlockBody](),
			[]string{"Eth1Data", "AttesterSlashings", "Attestations", "Deposits", "ExecutionPayload", "BlobKZGCommitments", "ExecutionRequests"},
			[]string{"AttesterSlashings", "Attestations", "SignedExecutionPayloadBid", "PayloadAttestations", "ParentExecutionRequests"},
		},
		{
			reflect.TypeFor[fulu.ExecutionRequests](), reflect.TypeFor[izar.ExecutionRequests](),
			nil, []string{"BuilderDeposits", "BuilderExits", "ValidatorPQRegistrations", "BuilderPQRegistrations"},
		},
		{
			reflect.TypeFor[fulu.ExecutionPayload](), reflect.TypeFor[fulu.ExecutionPayloadHeader](),
			[]string{"Transactions", "Withdrawals"}, []string{"TransactionsRoot", "WithdrawalsRoot"},
		},
		{
			reflect.TypeFor[gloas.BeaconState](), reflect.TypeFor[heze.BeaconState](),
			[]string{"Eth1Data", "Eth1DataVotes", "Eth1DepositIndex", "DepositRequestsStartIndex"},
			[]string{"ValidatorPQRegistrations", "BuilderPQRegistrations"},
		},
		// The body and the requests are copied by themselves.
		{reflect.TypeFor[gloas.BeaconBlock](), reflect.TypeFor[heze.BeaconBlock](), []string{"Body"}, []string{"Body"}},
		{
			reflect.TypeFor[gloas.BeaconBlockBody](), reflect.TypeFor[heze.BeaconBlockBody](),
			[]string{"Eth1Data", "Deposits", "ParentExecutionRequests"}, []string{"ParentExecutionRequests"},
		},
		{
			reflect.TypeFor[gloas.ExecutionRequests](), reflect.TypeFor[izar.ExecutionRequests](),
			nil, []string{"ValidatorPQRegistrations", "BuilderPQRegistrations"},
		},
	} {
		if got := notShared(tt.earlier, tt.later); !slices.Equal(got, tt.onlyEarlier) {
			t.Errorf("only %s has %q, want %q", tt.earlier, got, tt.onlyEarlier)
		}
		if got := notShared(tt.later, tt.earlier); !slices.Equal(got, tt.onlyLater) {
			t.Errorf("%s has %q that %s lacks, want %q", tt.later, got, tt.earlier, tt.onlyLater)
		}
	}
}

func notShared(of, with reflect.Type) []string {
	var names []string
	for i := range of.NumField() {
		if field, ok := with.FieldByName(of.Field(i).Name); !ok || field.Type != of.Field(i).Type {
			names = append(names, of.Field(i).Name)
		}
	}
	return names
}
