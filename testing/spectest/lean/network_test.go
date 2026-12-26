//go:build spectests

package lean

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"testing"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/p2p/enode"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	libp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	cryptopb "github.com/libp2p/go-libp2p/core/crypto/pb"
	"github.com/libp2p/go-libp2p/core/peer"
	"google.golang.org/protobuf/proto"

	"github.com/geanlabs/gean/internal/core/p2p/gossip"
	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
	"github.com/geanlabs/gean/internal/lean/p2p"
)

// wireDecoders are gean's, or those of the libraries that decode for it.
var wireDecoders = map[string]func([]byte) error{
	"enr": func(raw []byte) error {
		_, err := enode.Parse(enode.ValidSchemes, "enr:"+base64.RawURLEncoding.EncodeToString(raw))
		return err
	},
	"gossipsub_rpc":   func(raw []byte) error { return proto.Unmarshal(raw, new(pb.RPC)) },
	"reqresp_request": func(raw []byte) error { _, err := reqresp.DecodePayload(raw); return err },
	"snappy_frame": func(raw []byte) error {
		// As in a request, which says how long the data is.
		_, err := reqresp.DecodePayload(append([]byte{1}, raw...))
		return err
	},
	"varint": func(raw []byte) error {
		_, err := reqresp.DecodePayload(raw)
		return err
	},
}

// Compressed data can be written in more than one way, so tests of it are of what gean reads from theirs, and
// from its own.
func runCodec(t *testing.T, raw json.RawMessage) {
	var test struct {
		Codec, Output json.RawMessage
	}
	if err := json.Unmarshal(raw, &test); err != nil {
		t.Fatal(err)
	}
	var in struct {
		Kind                           string
		Decoder                        string
		RawBytes, Data, SSZData, Topic hexutil.Bytes
		Domain, PublicKey              hexutil.Bytes
		Value                          uint64
		TopicKind, NetworkName         string
		SubnetID                       uint64
		KeyType, ENRString             string
		ResponseCode                   byte
		Chunks                         []struct {
			ResponseCode byte
			SSZData      hexutil.Bytes
		}
	}
	// Topics of gossip's RPC are text, and those of its message IDs bytes.
	if err := json.Unmarshal(test.Codec, &in); err != nil {
		t.Fatal(err)
	}
	var want struct {
		Encoded, Compressed, Framed, MessageID, ProtobufEncoded, RLP, NodeID, PublicKey hexutil.Bytes
		TopicString, PeerID                                                             string
		Seq                                                                             uint64
		SignatureValid                                                                  bool
	}
	if err := json.Unmarshal(test.Output, &want); err != nil {
		t.Fatal(err)
	}
	same := func(got, want []byte) {
		t.Helper()
		if !bytes.Equal(got, want) {
			t.Errorf("got %x, want %x", got, want)
		}
	}
	read := func(encoded []byte, code byte, data []byte, r io.Reader) {
		t.Helper()
		if r == nil {
			r = bytes.NewReader(encoded)
		}
		gotCode, got, err := reqresp.DecodeResponse(r, nil, reqresp.MaxPayloadSize)
		if err != nil || gotCode != code {
			t.Fatalf("code %d, want %d: %v", gotCode, code, err)
		}
		same(got, data)
	}

	switch in.Kind {
	case "decode_failure":
		if decode := wireDecoders[in.Decoder]; decode == nil || decode(in.RawBytes) == nil {
			t.Errorf("%s decodes", in.Decoder)
		}
	case "gossipsub_rpc":
		same(encodeRPC(t, test.Codec), want.Encoded)
	case "varint":
		same(binary.AppendUvarint(nil, in.Value), want.Encoded)
	case "snappy_block":
		for _, encoded := range [][]byte{want.Compressed, gossip.Compress(in.Data)} {
			got, err := gossip.Decompress(encoded)
			if err != nil {
				t.Fatal(err)
			}
			same(got, in.Data)
		}
	case "snappy_frame":
		got, err := reqresp.DecodePayload(append(binary.AppendUvarint(nil, uint64(len(in.Data))), want.Framed...))
		if err != nil {
			t.Fatal(err)
		}
		same(got, in.Data)
	case "reqresp_request":
		for _, encoded := range [][]byte{want.Encoded, reqresp.EncodePayload(in.SSZData)} {
			got, err := reqresp.DecodePayload(encoded)
			if err != nil {
				t.Fatal(err)
			}
			same(got, in.SSZData)
		}
	case "reqresp_response":
		read(want.Encoded, in.ResponseCode, in.SSZData, nil)
		read(reqresp.EncodeResponse(in.ResponseCode, nil, in.SSZData), in.ResponseCode, in.SSZData, nil)
	case "reqresp_response_stream":
		r := bytes.NewReader(want.Encoded)
		for _, chunk := range in.Chunks {
			read(nil, chunk.ResponseCode, chunk.SSZData, r)
		}
		if r.Len() != 0 {
			t.Errorf("%d bytes left", r.Len())
		}
	case "gossip_message_id":
		data := []byte(in.Data)
		if in.Domain[0] == 1 {
			data = gossip.Compress(data)
		}
		same(gossip.MessageID(string(in.Topic), data), want.MessageID)
	case "gossip_topic":
		name := in.TopicKind
		if name == "attestation" {
			name = fmt.Sprintf("attestation_%d", in.SubnetID)
		}
		if in.NetworkName != "12345678" {
			t.Skip("all lean networks have one name")
		}
		if got := p2p.Topic(name); got != want.TopicString {
			t.Errorf("got %s, want %s", got, want.TopicString)
		}
	case "enr":
		n, err := enode.Parse(enode.ValidSchemes, in.ENRString)
		if !want.SignatureValid {
			if err == nil {
				t.Error("took a record with a wrong signature")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		same(n.ID().Bytes(), want.NodeID)
		same(crypto.CompressPubkey(n.Pubkey()), want.PublicKey)
		if n.Seq() != want.Seq {
			t.Errorf("sequence number %d, want %d", n.Seq(), want.Seq)
		}
	case "peer_id":
		kind, ok := cryptopb.KeyType_value[map[string]string{"ed25519": "Ed25519", "secp256k1": "Secp256k1", "ecdsa": "ECDSA"}[in.KeyType]]
		if !ok {
			t.Fatalf("key type %s", in.KeyType)
		}
		key, err := libp2pcrypto.PubKeyUnmarshallers[cryptopb.KeyType(kind)](in.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := libp2pcrypto.MarshalPublicKey(key)
		if err != nil {
			t.Fatal(err)
		}
		same(encoded, want.ProtobufEncoded)
		id, err := peer.IDFromPublicKey(key)
		if err != nil || id.String() != want.PeerID {
			t.Errorf("got %s, want %s: %v", id, want.PeerID, err)
		}
	default:
		t.Fatalf("unknown kind %s", in.Kind)
	}
}

// encodeRPC has the gossip library encode what a test describes.
func encodeRPC(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	type ids struct {
		TopicID    *string
		MessageIDs []hexutil.Bytes
		Backoff    uint64
	}
	var in struct {
		Subscriptions []struct {
			Subscribe *bool
			TopicID   *string
		}
		Publish []struct {
			FromPeer, Data, Seqno, Signature, Key hexutil.Bytes
			Topic                                 *string
		}
		Control *struct{ IHave, IWant, Graft, Prune, IDontWant []ids }
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	text := func(list []hexutil.Bytes) (all []string) {
		for _, id := range list {
			all = append(all, string(id))
		}
		return all
	}
	// The spec leaves out what is empty.
	set := func(field hexutil.Bytes) []byte {
		if len(field) == 0 {
			return nil
		}
		return field
	}
	name := func(topic *string) *string {
		if topic != nil && *topic == "" {
			return nil
		}
		return topic
	}
	rpc := new(pb.RPC)
	for _, s := range in.Subscriptions {
		rpc.Subscriptions = append(rpc.Subscriptions, &pb.RPC_SubOpts{Subscribe: s.Subscribe, Topicid: s.TopicID})
	}
	for _, m := range in.Publish {
		rpc.Publish = append(rpc.Publish, &pb.Message{
			From: set(m.FromPeer), Data: set(m.Data), Seqno: set(m.Seqno), Topic: name(m.Topic), Signature: set(m.Signature), Key: set(m.Key),
		})
	}
	if in.Control != nil {
		c := new(pb.ControlMessage)
		for _, m := range in.Control.IHave {
			c.Ihave = append(c.Ihave, &pb.ControlIHave{TopicID: m.TopicID, MessageIDs: text(m.MessageIDs)})
		}
		for _, m := range in.Control.IWant {
			c.Iwant = append(c.Iwant, &pb.ControlIWant{MessageIDs: text(m.MessageIDs)})
		}
		for _, m := range in.Control.Graft {
			c.Graft = append(c.Graft, &pb.ControlGraft{TopicID: name(m.TopicID)})
		}
		for _, m := range in.Control.Prune {
			prune := &pb.ControlPrune{TopicID: m.TopicID}
			if m.Backoff != 0 {
				prune.Backoff = &m.Backoff
			}
			c.Prune = append(c.Prune, prune)
		}
		for _, m := range in.Control.IDontWant {
			c.Idontwant = append(c.Idontwant, &pb.ControlIDontWant{MessageIDs: text(m.MessageIDs)})
		}
		if proto.Size(c) > 0 {
			rpc.Control = c
		}
	}
	encoded, err := proto.Marshal(rpc)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
