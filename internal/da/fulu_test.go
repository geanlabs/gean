package da

import (
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
)

func TestFuluSidecars(t *testing.T) {
	c := testConfig(t)
	blobs, commitments, proofs := testBlobs(t)
	block := &fulu.SignedBeaconBlock{Message: fulu.BeaconBlock{Slot: 7, ProposerIndex: 3, ParentRoot: types.Root{9}}, Signature: types.BLSSignature{5}}
	block.Message.Body.BlobKZGCommitments = commitments
	block.Message.Body.SyncAggregate.SyncCommitteeBits = make([]byte, c.SyncCommitteeSize/8)
	root, err := c.SSZ().HashTreeRoot(&block.Message)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := Sidecars(7, root, blobs, proofs)
	if err != nil {
		t.Fatal(err)
	}
	toFulu, err := ToFulu(c, block)
	if err != nil {
		t.Fatal(err)
	}
	sidecars := []*fulu.DataColumnSidecar{toFulu(columns[3]), toFulu(columns[4])}
	for i, sidecar := range sidecars {
		got, err := FromFulu(c, sidecar)
		if err != nil || !reflect.DeepEqual(got, columns[3+i]) {
			t.Errorf("column %d came back as another one, err %v", 3+i, err)
		}
		if err := VerifyFulu(c, sidecar); err != nil || sidecar.SignedBlockHeader.Signature != block.Signature {
			t.Errorf("column %d: %v", 3+i, err)
		}
	}
	for name, change := range map[string]func(*fulu.DataColumnSidecar){
		"other commitments": func(s *fulu.DataColumnSidecar) {
			s.KZGCommitments = []types.KZGCommitment{commitments[1], commitments[0]}
		},
		"another branch": func(s *fulu.DataColumnSidecar) { s.KZGCommitmentsInclusionProof[3][0] ^= 1 },
		"another body":   func(s *fulu.DataColumnSidecar) { s.SignedBlockHeader.Message.BodyRoot[0] ^= 1 },
		"another column": func(s *fulu.DataColumnSidecar) { s.Index++ },
	} {
		bad := *sidecars[0]
		if change(&bad); VerifyFulu(c, &bad) == nil {
			t.Errorf("took a column with %s", name)
		}
	}
	over := *sidecars[0]
	over.KZGCommitments = make([]types.KZGCommitment, c.GetBlobParameters(0).MaxBlobsPerBlock+1)
	if _, err := FromFulu(c, &over); err == nil {
		t.Error("took a column of more blobs than a block may have")
	}
}

// A column with more blobs than a block may have is refused, whatever its proofs.
func TestFuluBlobLimit(t *testing.T) {
	c := testConfig(t)
	limit := c.GetBlobParameters(0).MaxBlobsPerBlock
	for count, ok := range map[uint64]bool{limit: true, limit + 1: false} {
		sidecar := &fulu.DataColumnSidecar{
			Column: make([]izar.Cell, count), KZGCommitments: make([]types.KZGCommitment, count), KZGProofs: make([]types.KZGProof, count),
		}
		if _, err := FromFulu(c, sidecar); (err == nil) != ok {
			t.Errorf("%d blobs with a limit of %d: %v", count, limit, err)
		}
	}
}
