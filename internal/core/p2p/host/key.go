package host

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	libp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
)

// EnsureKey makes a node's key at path if there is no file.
func EnsureKey(path string) error {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// All but one in 2^128 values are keys.
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(hex.EncodeToString(key[:])), 0o600)
}

func loadNodeKey(path string) (libp2pcrypto.PrivKey, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read key file: %w", err)
	}

	hexStr := strings.TrimPrefix(strings.TrimSpace(string(content)), "0x")
	keyBytes, err := hex.DecodeString(hexStr)
	if err != nil {
		return nil, fmt.Errorf("decode hex key: %w", err)
	}

	privKey, err := libp2pcrypto.UnmarshalSecp256k1PrivateKey(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("parse secp256k1 key: %w", err)
	}
	return privKey, nil
}
