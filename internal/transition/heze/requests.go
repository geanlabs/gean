package heze

import (
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

const (
	builderWithdrawalPrefix = 0xb0
	payloadBuilderVersion   = 0
	fullExitRequestAmount   = 0
)

// ProcessParentExecutionPayload applies the parent's payload if block builds on it, and otherwise checks that block
// has no requests.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/beacon-chain.md#modified-process_parent_execution_payload
func (p *BlockProcessor) ProcessParentExecutionPayload(block *heze.BeaconBlock) error {
	c, requests, parent := p.config, &block.Body.ParentExecutionRequests, &p.state.LatestExecutionPayloadBid
	registrations := len(requests.ValidatorPQRegistrations) + len(requests.BuilderPQRegistrations)
	if block.Body.SignedExecutionPayloadBid.Message.ParentBlockHash != parent.BlockHash {
		if registrations+len(requests.Deposits)+len(requests.Withdrawals)+len(requests.Consolidations)+
			len(requests.BuilderDeposits)+len(requests.BuilderExits) != 0 {
			return errors.New("block has requests of a payload it does not build on")
		}
		return nil
	}
	var committed any = requests
	if computeEpochAtSlot(c, parent.Slot) < c.ForkEpoch(types.Heze) {
		if registrations != 0 {
			return errors.New("a payload from before Heze has no PQ registrations")
		}
		committed = gloas.NewExecutionRequests(requests)
	}
	root, err := c.SSZ().HashTreeRoot(committed)
	if err != nil {
		return err
	}
	if root != parent.ExecutionRequestsRoot {
		return fmt.Errorf("execution requests root %x, want %x", root, parent.ExecutionRequestsRoot)
	}
	return p.applyParentExecutionPayload(requests)
}

// ApplyParentPayload does to a state at the slot of a proposal what a block does first if it builds on
// the parent's payload, which has the given requests. It returns the withdrawals that the new payload
// has to have.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/validator.md#executionpayload
func ApplyParentPayload(c *types.Config, cache *CommitteeCache, s *heze.BeaconState, requests *izar.ExecutionRequests, verify SignatureVerifier) ([]izar.Withdrawal, error) {
	p, err := NewBlockProcessor(c, cache, s, verify)
	if err != nil {
		return nil, err
	}
	if err := p.applyParentExecutionPayload(requests); err != nil {
		return nil, err
	}
	w, err := sweepWithdrawals(c, s)
	if err != nil {
		return nil, err
	}
	return w.withdrawals, nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/beacon-chain.md#modified-apply_parent_execution_payload
func (p *BlockProcessor) applyParentExecutionPayload(requests *izar.ExecutionRequests) error {
	c, s := p.config, p.state
	bid, parentSlot := &s.LatestExecutionPayloadBid, s.LatestBlockHeader.Slot
	// The builder is paid before the requests, so its exit request is refused while the payment is pending.
	switch computeEpochAtSlot(c, parentSlot) {
	case getCurrentEpoch(c, s):
		settleBuilderPayment(s, c.SlotsPerEpoch+uint64(parentSlot)%c.SlotsPerEpoch)
	case getPreviousEpoch(c, s):
		settleBuilderPayment(s, uint64(parentSlot)%c.SlotsPerEpoch)
	default:
		// An older parent's payment has left the window, so it is paid from its bid.
		if bid.Value > 0 {
			s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, izar.BuilderPendingWithdrawal{
				FeeRecipient: bid.FeeRecipient, Amount: bid.Value, BuilderIndex: bid.BuilderIndex,
			})
		}
	}
	if err := p.ProcessExecutionRequests(requests); err != nil {
		return err
	}
	transition.SetBit(s.ExecutionPayloadAvailability, uint64(parentSlot)%c.SlotsPerHistoricalRoot, true)
	s.LatestBlockHash = bid.BlockHash
	return nil
}

// ProcessExecutionRequests applies the requests of a payload.
func (p *BlockProcessor) ProcessExecutionRequests(requests *izar.ExecutionRequests) error {
	p.lookUp(requestedValidators(requests))
	p.lookUpRegistrations(requests.ValidatorPQRegistrations)
	for _, process := range []func() error{
		func() error { return each(requests.Deposits, p.ProcessDepositRequest) },
		func() error { return each(requests.Withdrawals, p.ProcessWithdrawalRequest) },
		func() error { return each(requests.Consolidations, p.ProcessConsolidationRequest) },
		func() error { return each(requests.BuilderDeposits, p.ProcessBuilderDepositRequest) },
		func() error { return each(requests.BuilderExits, p.ProcessBuilderExitRequest) },
		func() error { return each(requests.ValidatorPQRegistrations, p.ProcessValidatorPQRegistrationRequest) },
		func() error { return each(requests.BuilderPQRegistrations, p.ProcessBuilderPQRegistrationRequest) },
	} {
		if err := process(); err != nil {
			return err
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-settle_builder_payment
func settleBuilderPayment(s *heze.BeaconState, index uint64) {
	payment := &s.BuilderPendingPayments[index]
	if payment.Withdrawal.Amount > 0 {
		s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, payment.Withdrawal)
	}
	*payment = izar.BuilderPendingPayment{}
}

// requestedValidators returns the public keys that a payload's requests look up.
func requestedValidators(requests *izar.ExecutionRequests) []types.BLSPubkey {
	var pubkeys []types.BLSPubkey
	for i := range requests.Withdrawals {
		pubkeys = append(pubkeys, requests.Withdrawals[i].ValidatorPubkey)
	}
	for i := range requests.Consolidations {
		pubkeys = append(pubkeys, requests.Consolidations[i].SourcePubkey, requests.Consolidations[i].TargetPubkey)
	}
	for i := range requests.ValidatorPQRegistrations {
		request := &requests.ValidatorPQRegistrations[i]
		pubkeys = append(pubkeys, request.ValidatorPubkey)
		if target, ok := consolidationTarget(request); ok {
			pubkeys = append(pubkeys, target)
		}
	}
	return pubkeys
}

// lookUp finds the validators of pubkeys in one pass over all validators. A block adds none, and changes no key.
func (p *BlockProcessor) lookUp(pubkeys []types.BLSPubkey) {
	missing := 0
	for _, pubkey := range pubkeys {
		if _, ok := p.validators[pubkey]; ok {
			continue
		}
		if i, ok := p.cache.place(p.state, pubkey); ok {
			p.validators[pubkey] = i
			continue
		}
		p.validators[pubkey] = -1
		missing++
	}
	for i := 0; i < len(p.state.Validators) && missing > 0; i++ {
		pubkey := p.state.Validators[i].Pubkey
		if index, ok := p.validators[pubkey]; ok && index < 0 {
			p.validators[pubkey] = i
			p.cache.found(pubkey, i)
			missing--
		}
	}
}

func (p *BlockProcessor) findValidator(pubkey types.BLSPubkey) (types.ValidatorIndex, bool) {
	p.lookUp([]types.BLSPubkey{pubkey})
	index := p.validators[pubkey]
	return types.ValidatorIndex(max(index, 0)), index >= 0
}

// canExit reports whether v is active, has not begun to exit and has been active for long enough to.
func canExit(c *types.Config, v *heze.Validator, epoch types.Epoch) bool {
	return isActiveValidator(v, epoch) && v.ExitEpoch == types.FarFutureEpoch &&
		uint64(epoch-v.ActivationEpoch) >= c.ShardCommitteePeriod
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-get_pending_balance_to_withdraw
func GetPendingBalanceToWithdraw(s *heze.BeaconState, index types.ValidatorIndex) (types.Gwei, error) {
	var balance types.Gwei
	for i := range s.PendingPartialWithdrawals {
		if s.PendingPartialWithdrawals[i].ValidatorIndex == index {
			var err error
			if balance, err = transition.CheckedAdd(balance, s.PendingPartialWithdrawals[i].Amount, "pending withdrawals"); err != nil {
				return 0, err
			}
		}
	}
	return balance, nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/fulu/beacon-chain.md#modified-process_deposit_request
func (p *BlockProcessor) ProcessDepositRequest(request *izar.DepositRequest) error {
	p.state.PendingDeposits = append(p.state.PendingDeposits, izar.PendingDeposit{
		Pubkey: request.Pubkey, WithdrawalCredentials: request.WithdrawalCredentials, Amount: request.Amount,
		Signature: request.Signature, Slot: p.state.Slot,
	})
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-process_withdrawal_request
func (p *BlockProcessor) ProcessWithdrawalRequest(request *izar.WithdrawalRequest) error {
	c, s := p.config, p.state
	fullExit := request.Amount == fullExitRequestAmount
	// While the queue of partial withdrawals is full, only full exits are processed.
	if uint64(len(s.PendingPartialWithdrawals)) == c.PendingPartialWithdrawalsLimit && !fullExit {
		return nil
	}
	index, ok := p.findValidator(request.ValidatorPubkey)
	if !ok {
		return nil
	}
	v := &s.Validators[index]
	if !hasExecutionWithdrawalCredential(v) || withdrawalAddress(v) != request.SourceAddress || !canExit(c, v, getCurrentEpoch(c, s)) {
		return nil
	}
	pending, err := GetPendingBalanceToWithdraw(s, index)
	if err != nil {
		return err
	}
	if fullExit {
		if pending != 0 {
			return nil
		}
		return initiateValidatorExit(c, s, p.active, index)
	}
	kept, err := transition.CheckedAdd(c.MinActivationBalance, pending, "balance kept from a withdrawal")
	if err != nil {
		return err
	}
	if v.WithdrawalCredentials[0] != compoundingWithdrawalPrefix || v.EffectiveBalance < c.MinActivationBalance || s.Balances[index] <= kept {
		return nil
	}
	amount := min(s.Balances[index]-kept, request.Amount)
	exit, err := computeExitEpochAndUpdateChurn(c, s, p.active, amount)
	if err != nil {
		return err
	}
	withdrawable, err := transition.CheckedAdd(exit, types.Epoch(c.MinValidatorWithdrawabilityDelay), "withdrawable epoch")
	if err != nil {
		return err
	}
	s.PendingPartialWithdrawals = append(s.PendingPartialWithdrawals,
		izar.PendingPartialWithdrawal{ValidatorIndex: index, Amount: amount, WithdrawableEpoch: withdrawable})
	return nil
}

// ProcessConsolidationRequest takes a request to consolidate a validator into itself as one to switch it to compounding.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-process_consolidation_request
func (p *BlockProcessor) ProcessConsolidationRequest(request *izar.ConsolidationRequest) error {
	c, s, epoch := p.config, p.state, getCurrentEpoch(p.config, p.state)
	sourceIndex, ok := p.findValidator(request.SourcePubkey)
	if !ok {
		return nil
	}
	source := &s.Validators[sourceIndex]
	if withdrawalAddress(source) != request.SourceAddress || !isActiveValidator(source, epoch) || source.ExitEpoch != types.FarFutureEpoch {
		return nil
	}
	if request.SourcePubkey == request.TargetPubkey {
		if source.WithdrawalCredentials[0] == eth1WithdrawalPrefix {
			switchToCompoundingValidator(c, s, sourceIndex)
		}
		return nil
	}

	churn := getConsolidationChurnLimit(c, s, p.active)
	if uint64(len(s.PendingConsolidations)) == c.PendingConsolidationsLimit || churn <= c.MinActivationBalance {
		return nil
	}
	targetIndex, ok := p.findValidator(request.TargetPubkey)
	if !ok {
		return nil
	}
	target := &s.Validators[targetIndex]
	if !hasExecutionWithdrawalCredential(source) || !canExit(c, source, epoch) ||
		target.WithdrawalCredentials[0] != compoundingWithdrawalPrefix || !isActiveValidator(target, epoch) || target.ExitEpoch != types.FarFutureEpoch {
		return nil
	}
	pending, err := GetPendingBalanceToWithdraw(s, sourceIndex)
	if err != nil || pending > 0 {
		return err
	}
	return initiateValidatorConsolidation(c, s, churn, sourceIndex, targetIndex)
}

// switchToCompoundingValidator also queues what the validator has above the minimum as a deposit, so that it passes the
// activation churn before it counts.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-switch_to_compounding_validator
func switchToCompoundingValidator(c *types.Config, s *heze.BeaconState, index types.ValidatorIndex) {
	v := &s.Validators[index]
	v.WithdrawalCredentials[0] = compoundingWithdrawalPrefix
	if s.Balances[index] <= c.MinActivationBalance {
		return
	}
	// Slot 0 tells it from a deposit request.
	s.PendingDeposits = append(s.PendingDeposits, izar.PendingDeposit{
		Pubkey: v.Pubkey, WithdrawalCredentials: v.WithdrawalCredentials, Amount: s.Balances[index] - c.MinActivationBalance,
		Signature: infinitySignature,
	})
	s.Balances[index] = c.MinActivationBalance
}

// getConsolidationChurnLimit takes the total active balance.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-get_consolidation_churn_limit
func getConsolidationChurnLimit(c *types.Config, s *heze.BeaconState, active types.Gwei) types.Gwei {
	if beforeGloas(c, s) {
		return balanceChurnLimit(c, active, c.ChurnLimitQuotient) - getExitChurnLimit(c, s, active)
	}
	churn := active / types.Gwei(c.ConsolidationChurnLimitQuotient)
	return churn - churn%c.EffectiveBalanceIncrement
}

// initiateValidatorConsolidation takes the consolidation churn limit.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-initiate_validator_consolidation
func initiateValidatorConsolidation(c *types.Config, s *heze.BeaconState, churn types.Gwei, source, target types.ValidatorIndex) error {
	// This is the spec's compute_consolidation_epoch_and_update_churn.
	earliest := max(s.EarliestConsolidationEpoch, computeActivationExitEpoch(c, getCurrentEpoch(c, s)))
	toConsume := s.ConsolidationBalanceToConsume
	// A later epoch has none of its churn spent yet.
	if s.EarliestConsolidationEpoch < earliest {
		toConsume = churn
	}
	v := &s.Validators[source]
	var err error
	if s.ConsolidationBalanceToConsume, s.EarliestConsolidationEpoch, err = transition.ConsumeChurn(v.EffectiveBalance, toConsume, churn, earliest); err != nil {
		return err
	}
	v.ExitEpoch = s.EarliestConsolidationEpoch
	if v.WithdrawableEpoch, err = transition.CheckedAdd(v.ExitEpoch, types.Epoch(c.MinValidatorWithdrawabilityDelay), "withdrawable epoch"); err != nil {
		return err
	}
	s.PendingConsolidations = append(s.PendingConsolidations, izar.PendingConsolidation{SourceIndex: source, TargetIndex: target})
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-is_active_builder
func isActiveBuilder(s *heze.BeaconState, builder *heze.Builder) bool {
	return builder.DepositEpoch < s.FinalizedCheckpoint.Epoch && builder.WithdrawableEpoch == types.FarFutureEpoch
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-get_pending_balance_to_withdraw_for_builder
func getPendingBalanceToWithdrawForBuilder(s *heze.BeaconState, index types.BuilderIndex) (types.Gwei, error) {
	var balance types.Gwei
	var err error
	add := func(w *izar.BuilderPendingWithdrawal) {
		if w.BuilderIndex == index && err == nil {
			balance, err = transition.CheckedAdd(balance, w.Amount, "builder's pending withdrawals")
		}
	}
	for i := range s.BuilderPendingWithdrawals {
		add(&s.BuilderPendingWithdrawals[i])
	}
	for i := range s.BuilderPendingPayments {
		add(&s.BuilderPendingPayments[i].Withdrawal)
	}
	return balance, err
}

func findBuilder(s *heze.BeaconState, pubkey types.BLSPubkey) int {
	for i := range s.Builders {
		if s.Builders[i].Pubkey == pubkey {
			return i
		}
	}
	return -1
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-process_builder_deposit_request
func (p *BlockProcessor) ProcessBuilderDepositRequest(request *izar.BuilderDepositRequest) error {
	c, s := p.config, p.state
	if request.WithdrawalCredentials[0] != builderWithdrawalPrefix {
		return nil
	}
	epoch := getCurrentEpoch(c, s)
	if index := findBuilder(s, request.Pubkey); index >= 0 {
		builder := &s.Builders[index]
		// A builder that has exited and was swept to zero is swept again later.
		if builder.WithdrawableEpoch != types.FarFutureEpoch && builder.Balance == 0 {
			builder.WithdrawableEpoch = epoch + types.Epoch(c.MinBuilderWithdrawabilityDelay)
		}
		var err error
		builder.Balance, err = transition.CheckedAdd(builder.Balance, request.Amount, "builder balance")
		return err
	}
	message := heze.DepositMessage{Pubkey: request.Pubkey, WithdrawalCredentials: request.WithdrawalCredentials, Amount: request.Amount}
	valid, err := isValidDepositSignature(c, domainBuilderDeposit, &message, request.Signature)
	if err != nil || !valid {
		return err
	}
	builder := heze.Builder{
		Pubkey: request.Pubkey, Version: payloadBuilderVersion, ExecutionAddress: types.ExecutionAddress(request.WithdrawalCredentials[12:]),
		Balance: request.Amount, DepositEpoch: epoch, WithdrawableEpoch: types.FarFutureEpoch,
	}
	// A new builder takes the place of one that has left. This is the spec's get_index_for_new_builder.
	left := slices.IndexFunc(s.Builders, func(b heze.Builder) bool { return b.WithdrawableEpoch <= epoch && b.Balance == 0 })
	if left >= 0 {
		s.Builders[left] = builder
	} else {
		s.Builders = append(s.Builders, builder)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-process_builder_exit_request
func (p *BlockProcessor) ProcessBuilderExitRequest(request *izar.BuilderExitRequest) error {
	c, s := p.config, p.state
	index := findBuilder(s, request.Pubkey)
	if index < 0 {
		return nil
	}
	builder := &s.Builders[index]
	if !isActiveBuilder(s, builder) || builder.ExecutionAddress != request.SourceAddress {
		return nil
	}
	pending, err := getPendingBalanceToWithdrawForBuilder(s, types.BuilderIndex(index))
	if err != nil || pending != 0 {
		return err
	}
	builder.WithdrawableEpoch = getCurrentEpoch(c, s) + types.Epoch(c.MinBuilderWithdrawabilityDelay)
	return nil
}

// pqKey is the XMSS public key that PQ data starts with.
type pqKey [40]byte

// lookUpRegistrations finds what the requests need of the registrations in one pass: there may be as many as validators.
func (p *BlockProcessor) lookUpRegistrations(requests []izar.ValidatorPQRegistrationRequest) {
	validators, keys := map[types.ValidatorIndex]bool{}, map[pqKey]bool{}
	want := func(pubkey types.BLSPubkey) {
		if index, ok := p.findValidator(pubkey); ok {
			if _, known := p.registrations[index]; !known {
				p.registrations[index], validators[index] = -1, true
			}
		}
	}
	for i := range requests {
		want(requests[i].ValidatorPubkey)
		if target, ok := consolidationTarget(&requests[i]); ok {
			want(target)
		} else if key := pqKey(requests[i].PQData[:40]); !keys[key] {
			if _, known := p.registeredKeys[key]; !known {
				p.registeredKeys[key], keys[key] = 0, true
			}
		}
	}
	if len(validators)+len(keys) == 0 {
		return
	}
	for i := range p.state.ValidatorPQRegistrations {
		registration := &p.state.ValidatorPQRegistrations[i]
		if validators[registration.ValidatorIndex] {
			p.registrations[registration.ValidatorIndex] = i
		}
		if key := pqKey(registration.PQData[:40]); keys[key] {
			p.registeredKeys[key]++
		}
	}
}

// consolidationTarget returns the public key of the validator that a request asks to be consolidated into, or false if
// it registers keys.
func consolidationTarget(request *izar.ValidatorPQRegistrationRequest) (types.BLSPubkey, bool) {
	return types.BLSPubkey(request.PQData[32:]), [32]byte(request.PQData[:32]) == [32]byte{}
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/beacon-chain.md#new-process_validator_pq_registration_request
func (p *BlockProcessor) ProcessValidatorPQRegistrationRequest(request *izar.ValidatorPQRegistrationRequest) error {
	s := p.state
	index, ok := p.findValidator(request.ValidatorPubkey)
	if !ok {
		return nil
	}
	v := &s.Validators[index]
	if v.ExitEpoch != types.FarFutureEpoch || !hasExecutionWithdrawalCredential(v) || withdrawalAddress(v) != request.SourceAddress {
		return nil
	}
	p.lookUpRegistrations([]izar.ValidatorPQRegistrationRequest{*request})
	position := p.registrations[index]
	// The key that the validator has registered, which may be none.
	var registered pqKey
	if position >= 0 {
		registered = pqKey(s.ValidatorPQRegistrations[position].PQData[:40])
	}
	registration := heze.ValidatorPQRegistration{
		ValidatorIndex: index, PQData: request.PQData, TargetIndex: index, SweepThreshold: request.SweepThreshold, Slot: s.Slot,
	}
	if targetPubkey, ok := consolidationTarget(request); ok {
		target, ok := p.findValidator(targetPubkey)
		if !ok || target == index || request.SweepThreshold != 0 {
			return nil
		}
		if t := &s.Validators[target]; !isActiveValidator(t, getCurrentEpoch(p.config, s)) || t.ExitEpoch != types.FarFutureEpoch {
			return nil
		}
		// The target has to be registered for itself.
		if i := p.registrations[target]; i < 0 || s.ValidatorPQRegistrations[i].TargetIndex != target {
			return nil
		}
		registration.PQData, registration.TargetIndex = [80]byte{}, target
	} else {
		key := pqKey(request.PQData[:40])
		others := p.registeredKeys[key]
		if registered == key {
			others--
		}
		if others > 0 {
			return nil
		}
	}

	if position >= 0 {
		p.countKey(registered, -1)
		s.ValidatorPQRegistrations[position] = registration
	} else {
		p.registrations[index] = len(s.ValidatorPQRegistrations)
		s.ValidatorPQRegistrations = append(s.ValidatorPQRegistrations, registration)
	}
	p.countKey(pqKey(registration.PQData[:40]), 1)
	return nil
}

// countKey keeps the count of a key that was looked up. Any other key is counted when it is.
func (p *BlockProcessor) countKey(key pqKey, change int) {
	if count, ok := p.registeredKeys[key]; ok {
		p.registeredKeys[key] = count + change
	}
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/beacon-chain.md#new-process_builder_pq_registration_request
func (p *BlockProcessor) ProcessBuilderPQRegistrationRequest(request *izar.BuilderPQRegistrationRequest) error {
	s := p.state
	index := findBuilder(s, request.BuilderPubkey)
	if index < 0 || s.Builders[index].WithdrawableEpoch != types.FarFutureEpoch || s.Builders[index].ExecutionAddress != request.SourceAddress {
		return nil
	}
	own := -1
	for i := range s.BuilderPQRegistrations {
		registration := &s.BuilderPQRegistrations[i]
		if registration.PQData == request.PQData {
			return nil
		}
		if own < 0 && registration.BuilderPubkey == request.BuilderPubkey {
			own = i
		}
	}
	registration := heze.BuilderPQRegistration{BuilderPubkey: request.BuilderPubkey, PQData: request.PQData, Slot: s.Slot}
	if own >= 0 {
		s.BuilderPQRegistrations[own] = registration
	} else {
		s.BuilderPQRegistrations = append(s.BuilderPQRegistrations, registration)
	}
	return nil
}
