package jsstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
)

// checkBlockKeys returns an error unless one of keys opens each message block key
// (msgs/<n>.key) in dir. A block key that is too short is skipped: its block is lost with
// any key.
func checkBlockKeys(dir, info string, keys []string) error {
	msgs := filepath.Join(dir, "msgs")
	entries, err := os.ReadDir(msgs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		index, ok := strings.CutSuffix(e.Name(), ".key")
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(msgs, e.Name())) // #nosec G304 -- a file nats-server wrote in its store
		if err != nil {
			return err
		}
		if len(data) >= minKeySize && !opens(data, info, filepath.Base(dir)+":"+index, keys) {
			return fmt.Errorf("the encryption key in the server config does not open its messages (msgs/%s)", e.Name())
		}
	}
	return nil
}

// opens reports whether one of keys decrypts a key file, with either cipher. It follows
// jsKeyGen and genEncryptionKey of nats-server: the file is a nonce and a sealed key, and
// the key that seals it is an HMAC of info and context.
func opens(data []byte, info, context string, keys []string) bool {
	for _, key := range keys {
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = mac.Write([]byte(info + context))
		sum := mac.Sum(nil)
		for _, newAEAD := range []func([]byte) (cipher.AEAD, error){chacha20poly1305.NewX, newAES} {
			aead, err := newAEAD(sum)
			if err != nil {
				continue
			}
			n := aead.NonceSize()
			if _, err := aead.Open(nil, data[:n], data[n:], nil); err == nil {
				return true
			}
		}
	}
	return false
}

func newAES(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithNonceSize(block, block.BlockSize())
}
