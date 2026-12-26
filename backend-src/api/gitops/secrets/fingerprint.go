package secrets

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sort"
)

// fingerprintKey lives only in this process, so a fingerprint cannot be checked against guessed
// values outside it and is useless once stored. Fingerprints are compared within one run only.
var fingerprintKey = func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails on supported platforms

	return key
}()

// FingerprintValues returns an HMAC of the values, to tell whether a secret without versions
// (KV v1) changed. Never store or log it.
func FingerprintValues(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	mac := hmac.New(sha256.New, fingerprintKey)
	for _, k := range keys {
		// Length-prefixed, so different splits of the same bytes do not collide
		for _, part := range []string{k, values[k]} {
			var n [8]byte
			for i, l := 0, uint64(len(part)); i < 8; i++ {
				n[i] = byte(l >> (8 * i))
			}
			mac.Write(n[:])
			mac.Write([]byte(part))
		}
	}

	return hex.EncodeToString(mac.Sum(nil))
}
