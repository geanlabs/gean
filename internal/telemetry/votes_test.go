package telemetry

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
)

func TestVotes(t *testing.T) {
	c := &testcollector.Collector{}
	r := newTestRecorder(t, c, Events{Attestations: true, PTC: true, AttestationSlots: []uint64{1}})
	const attestations, ptc = "/eth2/01020304/beacon_attestation_7/ssz_snappy", "/eth2/01020304/payload_attestation_message/ssz_snappy"
	perEpoch := types.Slot(r.options.Config.SlotsPerEpoch)
	vote := &izar.SingleAttestation{CommitteeIndex: 2, AttesterIndex: 12345, Data: izar.AttestationData{Slot: perEpoch + 1}}
	unmeasured := &izar.SingleAttestation{Data: izar.AttestationData{Slot: perEpoch + 2}}
	payloadVote := &izar.PayloadAttestationMessage{ValidatorIndex: 6, Data: izar.PayloadAttestationData{Slot: 9, PayloadPresent: true}}
	receive := func(message any, topic, id string, err error) {
		a := r.Received(message, topic, id)
		a.Decoded(message, err)
		a.Judged(false, err)
	}
	receive(vote, attestations, "1", nil)
	receive(vote, attestations, "1", nil)
	receive(unmeasured, attestations, "2", nil)
	receive(vote, attestations, "3", errors.New("bad"))
	receive(payloadVote, ptc, "1", nil)
	if r.Received(new(izar.SignedBeaconBlock), "blocks", "1") != nil {
		t.Error("measures blocks")
	}
	sent := r.Publishing(vote)
	sent.Sending(attestations, []byte("not snappy"))
	sent.Sent(nil)
	r.Publishing(vote).Refused(true, errors.New("bad"))
	r.Publishing(unmeasured).Refused(true, errors.New("bad"))
	r.Publishing(payloadVote).Refused(true, errors.New("bad"))
	r.Close()
	c.Save(t)

	type event struct{ name, kind, digest, subnet, slot any }
	missing := map[string]any{"missing": "not_exposed"}
	want := []event{
		{eventReceived, attestationKind, "0x01020304", int64(7), int64(perEpoch + 1)}, //nolint:gosec // It is small.
		{eventReceived, ptcKind, "0x01020304", nil, int64(9)},
		{eventPublication, attestationKind, "0x01020304", int64(7), int64(perEpoch + 1)}, //nolint:gosec // It is small.
		{eventPublication, attestationKind, missing, missing, int64(perEpoch + 1)},       //nolint:gosec // It is small.
		{eventPublication, ptcKind, missing, nil, int64(9)},
	}
	var got []event
	for _, record := range slices.Concat(c.Records(eventReceived), c.Records(eventPublication)) {
		got = append(got, event{
			record["event_name"], record.At("data.object.kind"), record.At("data.object.fork_digest"),
			record.At("data.attestation_subnet"), record.At("data.object.slot"),
		})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events\n%v, want\n%v", got, want)
	}
}

func TestSubscriptions(t *testing.T) {
	c := &testcollector.Collector{}
	r := newTestRecorder(t, c, Events{Attestations: true})
	topic := func(digest, name string) string { return "/eth2/" + digest + "/" + name + "/ssz_snappy" }
	r.EpochStarted()
	r.Joined(topic("0a", "beacon_attestation_3"))
	r.Joined(topic("0a", "beacon_attestation_4"))
	r.Joined(topic("0a", "beacon_block"))
	r.Joined(topic("0b", "beacon_attestation_1"))
	r.EpochStarted()
	r.Left(topic("0a", "beacon_attestation_3"))
	r.Left(topic("0a", "beacon_attestation_4"))
	r.EpochStarted()
	r.EpochStarted()
	r.Close()

	type change struct {
		seq       int64
		operation string
		subnets   []any
	}
	got := map[string][]change{}
	for _, record := range c.Records(eventSubscription) {
		digest, _ := record.At("data.fork_digest").(string)
		seq, _ := record.At("data.subscription_seq").(int64)
		operation, _ := record.At("data.operation").(string)
		subnets, _ := record.At("data.subnets").([]any)
		got[digest] = append(got[digest], change{seq, operation, subnets})
	}
	want := map[string][]change{
		"0x0a": {
			{0, "snapshot", []any{int64(3)}}, {1, "subscribe", []any{int64(4)}}, {2, "snapshot", []any{int64(3), int64(4)}},
			{3, "unsubscribe", []any{int64(3)}}, {4, "unsubscribe", []any{int64(4)}}, {5, "snapshot", []any{}},
		},
		"0x0b": {
			{0, "snapshot", []any{int64(1)}}, {1, "snapshot", []any{int64(1)}}, {2, "snapshot", []any{int64(1)}},
			{3, "snapshot", []any{int64(1)}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("history\n%v, want\n%v", got, want)
	}
}

func TestSelection(t *testing.T) {
	perEpoch := testchain.Config(t).SlotsPerEpoch
	for _, tt := range []struct {
		events, attestationSlots, ptcSlots string
		want                               Events // Or none for an error.
	}{
		{"cl", "", "", Events{Objects: true}},
		{"cl-ptc,cl,cl", "", "", Events{Objects: true, PTC: true}},
		{"cl-attestation,cl-ptc", "5,03", "0", Events{Attestations: true, PTC: true, AttestationSlots: []uint64{3, 5}, PTCSlots: []uint64{0}}},
		{"cl, cl-ptc", "", "", Events{}},
		{"cl,", "", "", Events{}},
		{"CL", "", "", Events{}},
		{"cl", "1", "", Events{}},
		{"cl-attestation", "", "1", Events{}},
		{"cl-attestation", "1,01", "", Events{}},
		{"cl-attestation", "+1", "", Events{}},
		{"cl-attestation", "64", "", Events{}},
	} {
		var got Events
		err := got.Select(tt.events)
		if err == nil && tt.attestationSlots != "" {
			err = ParseSlots(&got.AttestationSlots, tt.attestationSlots)
		}
		if err == nil && tt.ptcSlots != "" {
			err = ParseSlots(&got.PTCSlots, tt.ptcSlots)
		}
		if err == nil {
			err = got.check(perEpoch)
		}
		if (err != nil) != tt.want.None() || err == nil && !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%+v: %+v, %v", tt, got, err)
		}
	}
}
