package gossip

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"maps"
	"runtime"
	"testing"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/reqresp"
)

// Any topic strings do; these have the shape of real ones.
const (
	blockTopic       = "/eth2/12345678/beacon_block/ssz_snappy"
	aggregationTopic = "/eth2/12345678/beacon_aggregate_and_proof/ssz_snappy"
)

func TestSnappyRawRoundtrip(t *testing.T) {
	data := []byte("hello consensus world")
	compressed := Compress(data)
	decompressed, err := Decompress(compressed)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(data, decompressed) {
		t.Fatal("roundtrip mismatch")
	}
}

func TestComputeMessageIDDeterministic(t *testing.T) {
	topic := blockTopic
	data := Compress([]byte("block data"))

	id1 := MessageID(topic, data)
	id2 := MessageID(topic, data)

	if !bytes.Equal(id1, id2) {
		t.Fatal("message IDs should be deterministic")
	}
	if len(id1) != 20 {
		t.Fatalf("message ID should be 20 bytes, got %d", len(id1))
	}
}

func TestComputeMessageIDDifferentTopics(t *testing.T) {
	data := Compress([]byte("same data"))
	id1 := MessageID(blockTopic, data)
	id2 := MessageID(aggregationTopic, data)

	if bytes.Equal(id1, id2) {
		t.Fatal("different topics should produce different IDs")
	}
}

func TestComputeMessageIDInvalidSnappy(t *testing.T) {
	id := MessageID(blockTopic, []byte{0xff, 0xfe, 0xfd})
	if len(id) != 20 {
		t.Fatalf("should still produce 20-byte ID, got %d", len(id))
	}
}

func TestComputeMessageIDMatchesWireFormula(t *testing.T) {
	topic := blockTopic
	payload := []byte("block data")
	raw := Compress(payload)

	got := MessageID(topic, raw)
	want := messageIDDigest(domainValidSnappy, topic, payload)
	if !bytes.Equal(got, want) {
		t.Fatalf("valid snappy message ID=%x, want %x", got, want)
	}

	invalidRaw := []byte{0xff, 0xfe, 0xfd}
	got = MessageID(topic, invalidRaw)
	want = messageIDDigest(domainInvalidSnappy, topic, invalidRaw)
	if !bytes.Equal(got, want) {
		t.Fatalf("invalid snappy message ID=%x, want %x", got, want)
	}
}

func messageIDDigest(domain [4]byte, topic string, data []byte) []byte {
	h := sha256.New()
	var topicLen [8]byte
	topicBytes := []byte(topic)
	binary.LittleEndian.PutUint64(topicLen[:], uint64(len(topicBytes)))
	h.Write(domain[:])
	h.Write(topicLen[:])
	h.Write(topicBytes)
	h.Write(data)
	return h.Sum(nil)[:20]
}

// A payload declaring more than its bytes could decode to is refused before
// the declared length is allocated, while the most compressible valid
// payload, the largest run of zeros, still decodes.
func TestDecompressBoundsTheDeclaredLength(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Decompress(binary.AppendUvarint(nil, reqresp.MaxPayloadSize))
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("decoded a bare header declaring MaxPayloadSize")
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > reqresp.MaxPayloadSize/2 {
		t.Errorf("refusing a bare header allocated %d bytes", allocated)
	}

	zeros := make([]byte, reqresp.MaxPayloadSize)
	if decoded, err := Decompress(Compress(zeros)); err != nil || !bytes.Equal(decoded, zeros) {
		t.Errorf("the most compressible valid payload did not decode: %v", err)
	}
}

// FuzzDecompress feeds arbitrary bytes to gossip decompression, which must not
// panic.
func FuzzDecompress(f *testing.F) {
	f.Add(Compress([]byte("a gossip payload")))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0x0f})
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _ = Decompress(raw)
	})
}

func TestMesh(t *testing.T) {
	m := new(Mesh)
	m.Graft("a", "left before")
	m.Join("blocks")
	m.Join("votes")
	for _, p := range []peer.ID{"a", "b", "c"} {
		m.Graft(p, "blocks")
		m.Graft(p, "votes")
	}
	m.Prune("a", "blocks")
	m.OnClosedOutboundStream("b")
	if got, want := m.Sizes(), map[string]int{"blocks": 1, "votes": 2}; !maps.Equal(got, want) {
		t.Errorf("sizes %v, want %v", got, want)
	}
	m.Leave("votes")
	m.Prune("a", "votes")
	if got, want := m.Sizes(), map[string]int{"blocks": 1}; !maps.Equal(got, want) {
		t.Errorf("sizes %v after leaving, want %v", got, want)
	}
}
