package keys

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/crypto/vrf"
)

// Range is the leaves or slots that a key is made over, both ends included. It is a network's choice,
// and part of the key.
type Range struct{ First, Last uint32 }

// ParseRange reads a range in the form first:last.
func ParseRange(text string) (Range, error) {
	first, last, _ := strings.Cut(text, ":")
	a, err := strconv.ParseUint(first, 10, 32)
	if err != nil {
		return Range{}, fmt.Errorf("range %q: want first:last", text)
	}
	b, err := strconv.ParseUint(last, 10, 32)
	if err != nil || b < a {
		return Range{}, fmt.Errorf("range %q: want first:last", text)
	}
	return Range{uint32(a), uint32(b)}, nil
}

// Key is what a validator signs with.
type Key struct {
	PublicKey xmss.PublicKey
	XMSS      *xmss.SecretKey
	VRF       *vrf.Key
}

// Close releases the key.
func (k *Key) Close() {
	k.XMSS.Close()
	k.VRF.Close()
}

// Options says where keys are.
type Options struct {
	// KeysDir has a keystore 0x<public key>/voting-keystore.json for each key, and SecretsDir its
	// password in 0x<public key>.
	KeysDir, SecretsDir string
	// CacheDir is where to keep what makes the next start fast.
	CacheDir string
	Leaves   Range
	Slots    Range
}

// Load reads every key. Deriving one takes a second for every 40,000 leaves the first time.
func Load(ctx context.Context, o Options) (_ []*Key, err error) {
	files, err := filepath.Glob(filepath.Join(o.KeysDir, "0x*", "voting-keystore.json"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no keystores at %s", filepath.Join(o.KeysDir, "0x*", "voting-keystore.json"))
	}
	if err := os.MkdirAll(o.CacheDir, 0o700); err != nil {
		return nil, err
	}
	keys := make([]*Key, len(files))
	defer func() {
		if err != nil {
			for _, key := range keys {
				if key != nil {
					key.Close()
				}
			}
		}
	}()
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, file := range files {
		g.Go(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			key, err := o.load(file)
			if err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			keys[i] = key
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	seen := map[xmss.PublicKey]bool{}
	for i, key := range keys {
		if seen[key.PublicKey] {
			return nil, fmt.Errorf("%s has the key of another keystore", files[i])
		}
		seen[key.PublicKey] = true
	}
	return keys, nil
}

func (o Options) load(file string) (*Key, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(filepath.Dir(file))
	password, err := os.ReadFile(filepath.Join(o.SecretsDir, name))
	if err != nil {
		return nil, err
	}
	publicKey, account, err := openKeystore(data, []byte(strings.TrimRight(string(password), "\r\n")))
	if err != nil {
		return nil, err
	}
	xmssSeed, vrfSeed, err := seeds(account)
	if err != nil {
		return nil, err
	}
	secret, err := o.xmssKey(xmssSeed, publicKey)
	if err != nil {
		return nil, err
	}
	// The whole range of slots takes much less than the leaves, so it is not kept.
	proofs, err := vrf.KeyFromSeed(vrfSeed, o.Slots.First, o.Slots.Last)
	if err != nil {
		secret.Close()
		return nil, err
	}
	return &Key{PublicKey: publicKey, XMSS: secret, VRF: proofs}, nil
}

// xmssKey returns the XMSS key of a public key, from the cache if it is there.
func (o Options) xmssKey(seed [32]byte, publicKey xmss.PublicKey) (*xmss.SecretKey, error) {
	path := filepath.Join(o.CacheDir, hex.EncodeToString(publicKey[:])+".xmss")
	cache, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		// One that does not fit is made again.
		if key, err := xmss.SecretKeyFromCache(seed, publicKey, cache); err == nil {
			if first, last, err := key.Leaves(); err == nil && (Range{first, last}) == o.Leaves {
				return key, nil
			}
			key.Close()
		}
	}
	key, err := xmss.SecretKeyFromSeed(seed, o.Leaves.First, o.Leaves.Last)
	if err != nil {
		return nil, err
	}
	got, err := key.PublicKey()
	if err == nil && got != publicKey {
		err = fmt.Errorf("over the leaves %d to %d the public key is %x, not the keystore's: is the range the network's?", o.Leaves.First, o.Leaves.Last, got)
	}
	if err == nil {
		cache, err = key.Cache()
	}
	if err == nil {
		err = os.WriteFile(path, cache, 0o600)
	}
	if err != nil {
		key.Close()
		return nil, err
	}
	return key, nil
}
