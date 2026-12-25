package keys

import (
	"bytes"
	"context"
	"encoding/binary"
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

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/crypto/vrf"
	"github.com/geanlabs/gean/internal/types"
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
	// XMSSCache and VRFCache are the network's caches of the keys, each a path or a file, http or https URL,
	// or empty. A key that they do not give a fitting cache for is derived.
	XMSSCache, VRFCache string
}

// Load reads every key. Deriving one takes a second for every 40,000 leaves, unless the network's cache or
// that of an earlier start has it.
func Load(ctx context.Context, o Options) (_ []*Key, err error) {
	files, err := keystores(o.KeysDir)
	if err != nil {
		return nil, err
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
	if err := forEach(ctx, files, func(ctx context.Context, i int) (err error) {
		keys[i], err = o.load(ctx, files[i])
		return err
	}); err != nil {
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

// BLSKey is what a validator signs with before Izar.
type BLSKey struct {
	PublicKey types.BLSPubkey
	Secret    *bls.SecretKey
}

// LoadBLS reads every BLS key. The directories are laid out like those of Options.
func LoadBLS(ctx context.Context, keysDir, secretsDir string) ([]*BLSKey, error) {
	files, err := keystores(keysDir)
	if err != nil {
		return nil, err
	}
	keys := make([]*BLSKey, len(files))
	if err := forEach(ctx, files, func(_ context.Context, i int) error {
		data, password, err := readKeystore(files[i], secretsDir)
		if err != nil {
			return err
		}
		publicKey, secret, err := openBLSKeystore(data, password)
		keys[i] = &BLSKey{publicKey, secret}
		return err
	}); err != nil {
		return nil, err
	}
	seen := map[types.BLSPubkey]bool{}
	for i, key := range keys {
		if seen[key.PublicKey] {
			return nil, fmt.Errorf("%s has the key of another keystore", files[i])
		}
		seen[key.PublicKey] = true
	}
	return keys, nil
}

// keystores returns the files of the keystores in a directory.
func keystores(dir string) ([]string, error) {
	pattern := filepath.Join(dir, "0x*", "voting-keystore.json")
	files, err := filepath.Glob(pattern)
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("no keystores at %s", pattern)
	}
	return files, err
}

// forEach calls f with the index of each file, on every core. It returns the first error, with the file's name.
func forEach(ctx context.Context, files []string, f func(ctx context.Context, i int) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, file := range files {
		g.Go(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := f(ctx, i); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// readKeystore returns a keystore and its password.
func readKeystore(file, secretsDir string) (data, password []byte, err error) {
	if data, err = os.ReadFile(file); err != nil {
		return nil, nil, err
	}
	password, err = os.ReadFile(filepath.Join(secretsDir, filepath.Base(filepath.Dir(file))))
	return data, bytes.TrimRight(password, "\r\n"), err
}

func (o Options) load(ctx context.Context, file string) (*Key, error) {
	data, password, err := readKeystore(file, o.SecretsDir)
	if err != nil {
		return nil, err
	}
	publicKey, account, err := openKeystore(data, password)
	if err != nil {
		return nil, err
	}
	xmssSeed, vrfSeed, err := seeds(account)
	if err != nil {
		return nil, err
	}
	n, ok := keystoreAccount(data)
	secret, err := o.xmssKey(ctx, xmssSeed, publicKey, n, ok)
	if err != nil {
		return nil, err
	}
	proofs, err := o.vrfKey(ctx, vrfSeed, n, ok)
	if err != nil {
		secret.Close()
		return nil, err
	}
	return &Key{PublicKey: publicKey, XMSS: secret, VRF: proofs}, nil
}

// xmssKey returns the XMSS key of a public key, from the cache of an earlier start or else from the
// network's cache of the account if either has it.
func (o Options) xmssKey(ctx context.Context, seed [32]byte, publicKey xmss.PublicKey, account uint32, hasAccount bool) (*xmss.SecretKey, error) {
	path := filepath.Join(o.CacheDir, hex.EncodeToString(publicKey[:])+".xmss")
	cache, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if key := o.xmssFromCache(seed, publicKey, cache); key != nil {
		return key, nil
	}
	if o.XMSSCache != "" && hasAccount {
		cache, err := record(ctx, o.XMSSCache, account, xmssRecord(o.Leaves))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if key := o.xmssFromCache(seed, publicKey, cache); key != nil {
			if err := os.WriteFile(path, cache, 0o600); err != nil {
				key.Close()
				return nil, err
			}
			return key, nil
		}
		if err == nil {
			err = fmt.Errorf("the record does not lead to %x over the leaves %d to %d", publicKey, o.Leaves.First, o.Leaves.Last)
		}
		logger.Warn(logger.Validator, "deriving the XMSS tree of account %d, which %s does not give: %v", account, o.XMSSCache, err)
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

// xmssFromCache returns the key that a cache leads to, or nil if it does not lead to the public key over
// the leaves.
func (o Options) xmssFromCache(seed [32]byte, publicKey xmss.PublicKey, cache []byte) *xmss.SecretKey {
	if cache == nil {
		return nil
	}
	key, err := xmss.SecretKeyFromCache(seed, publicKey, cache)
	if err != nil {
		return nil
	}
	if first, last, err := key.Leaves(); err != nil || (Range{first, last}) != o.Leaves {
		key.Close()
		return nil
	}
	return key
}

// vrfKey returns the VRF key of a seed, from the network's cache of the account if it has it. Its root is
// the cache's: the validator client checks that it is the registered one.
func (o Options) vrfKey(ctx context.Context, seed [32]byte, account uint32, hasAccount bool) (*vrf.Key, error) {
	if o.VRFCache != "" && hasAccount {
		cache, err := record(ctx, o.VRFCache, account, vrfRecord(o.Slots))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil && (Range{binary.LittleEndian.Uint32(cache[40:]), binary.LittleEndian.Uint32(cache[44:])}) != o.Slots {
			err = fmt.Errorf("the record is not over the slots %d to %d", o.Slots.First, o.Slots.Last)
		}
		if err == nil {
			var key *vrf.Key
			if key, err = vrf.KeyFromCache(seed, [40]byte(cache), cache[40:]); err == nil {
				return key, nil
			}
		}
		logger.Warn(logger.Validator, "deriving the VRF tree of account %d, which %s does not give: %v", account, o.VRFCache, err)
	}
	// Deriving takes much less than for the leaves, so it is not kept.
	return vrf.KeyFromSeed(seed, o.Slots.First, o.Slots.Last)
}
