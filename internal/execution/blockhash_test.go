package execution

import (
	"bytes"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// The roots are go-ethereum v1.17.10's StackTrie's for the same lists. The lengths are those where
// the index gains a byte or a branch, and short values are ones a node holds rather than hashes.
func TestOrderedTrieRoot(t *testing.T) {
	for _, tc := range []struct {
		count, size int
		want        string
	}{
		{0, 0, "56e81f171bcc55a6ff8345e692c0f86e5b48e01b996cadc001622fb5e363b421"},
		{1, 1, "ac92bc8d02906a87a573c32c72bb427036f0e43d7a7375c5c491ebba064add15"},
		{2, 1, "08693bf7194a9e5481f518cc27be677512d038ddfb72263e13f0663e299ce2d8"},
		{17, 1, "a87383e5770cdf013b6e22804b06ef4598148f60ce269820130310470c20a0be"},
		{128, 40, "dd524db4fdc265a6464c012d7be3f4dc3500f00f4ebba3de908c829c0b8a39cd"},
		{129, 40, "b3f5f7fa8c8992f8601897320b7b9c2ff8282df6c3d4fa6dd97dfcceebaecef0"},
		{257, 1, "5caa124546d8106a2040a6e5132490e64636b16d2f70dc2a31ca4f428e1b3948"},
		{1000, 40, "c9fe5a51e8713d9de154bf03e4ebee78d117306e919f5be556ca6e59737c0ec8"},
	} {
		values := make([][]byte, tc.count)
		for i := range values {
			values[i] = bytes.Repeat([]byte{byte(i%255) + 1}, tc.size)
		}
		got, err := orderedTrieRoot(values)
		if err != nil || got != common.HexToHash(tc.want) {
			t.Errorf("%d values of %d bytes: root %x, %v, want %s", tc.count, tc.size, got, err, tc.want)
		}
	}
}
