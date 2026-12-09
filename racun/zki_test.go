package racun

import (
	"crypto"
	"crypto/md5" //nolint:gosec // the ZKI is defined with MD5
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"

	"github.com/invopop/gobl/cal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testZKIInput() *ZKIInput {
	return &ZKIInput{
		IssuerOIB: "80432461483",
		IssuedAt:  cal.MakeDateTime(2026, 11, 6, 9, 5, 3),
		Number:    &Number{Sequential: "123", Premises: testPremises, Device: "2"},
		Total:     "1245.56",
	}
}

func TestZKIData(t *testing.T) {
	assert.Equal(t, "8043246148306.11.2026 09:05:03123SHOP121245.56", zkiData(testZKIInput()))
}

func TestZKI(t *testing.T) {
	key := testKey(t)

	t.Run("is the MD5 of the RSA-SHA256 signature, in lowercase hex", func(t *testing.T) {
		zki, err := ZKI(key, testZKIInput())
		require.NoError(t, err)
		assert.Regexp(t, `^[0-9a-f]{32}$`, zki)

		digest := sha256.Sum256([]byte(zkiData(testZKIInput())))
		sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest[:])
		require.NoError(t, err)
		sum := md5.Sum(sig) //nolint:gosec // see import
		assert.Equal(t, hex.EncodeToString(sum[:]), zki)
	})

	t.Run("is the same every time for the same invoice", func(t *testing.T) {
		a, err := ZKI(key, testZKIInput())
		require.NoError(t, err)
		b, err := ZKI(key, testZKIInput())
		require.NoError(t, err)
		assert.Equal(t, a, b)
	})

	t.Run("changes with the invoice data", func(t *testing.T) {
		a, err := ZKI(key, testZKIInput())
		require.NoError(t, err)
		in := testZKIInput()
		in.Total = "1245.57"
		b, err := ZKI(key, in)
		require.NoError(t, err)
		assert.NotEqual(t, a, b)
	})

	t.Run("changes with the key", func(t *testing.T) {
		a, err := ZKI(key, testZKIInput())
		require.NoError(t, err)
		other, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		b, err := ZKI(other, testZKIInput())
		require.NoError(t, err)
		assert.NotEqual(t, a, b)
	})

	t.Run("needs a key and a number", func(t *testing.T) {
		_, err := ZKI(nil, testZKIInput())
		assert.EqualError(t, err, "no key")
		in := testZKIInput()
		in.Number = nil
		_, err = ZKI(key, in)
		assert.EqualError(t, err, "no invoice number")
	})
}

// testZKI is the ZKI of testZKIInput with the test key, from OpenSSL, an
// implementation of RSA-SHA256 of its own:
//
//	printf '%s' '8043246148306.11.2026 09:05:03123SHOP121245.56' |
//	  openssl dgst -sha256 -sign testdata/test-key.pem -binary | openssl dgst -md5
const testZKI = "b0f66b6706c3cecc5f7004e2cbc49070"

// digestSigner holds only the public half of a key and signs SHA-256
// digests with sign, as a key in a KMS or an HSM does.
type digestSigner struct {
	pub  *rsa.PublicKey
	sign func(digest []byte) ([]byte, error)
}

func (s digestSigner) Public() crypto.PublicKey { return s.pub }

func (s digestSigner) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if opts.HashFunc() != crypto.SHA256 {
		return nil, errors.New("only SHA-256 digests")
	}
	return s.sign(digest)
}

// TestZKISigner checks that the ZKI is the same from any crypto.Signer of
// the key, and that a signer that signs otherwise is refused: the ZKI it
// gave would not be the invoice's, and nothing else would tell.
func TestZKISigner(t *testing.T) {
	key := testKey(t)
	pkcs1 := func(k *rsa.PrivateKey) func([]byte) ([]byte, error) {
		return func(digest []byte) ([]byte, error) { return rsa.SignPKCS1v15(nil, k, crypto.SHA256, digest) }
	}

	t.Run("from the local key, as OpenSSL computes it", func(t *testing.T) {
		zki, err := ZKI(key, testZKIInput())
		require.NoError(t, err)
		assert.Equal(t, testZKI, zki)
	})

	for _, tt := range []struct {
		name string
		key  crypto.Signer
	}{
		{"from a signer that holds the key", signer{key}},
		{"from a signer that signs digests elsewhere", digestSigner{pub: &key.PublicKey, sign: pkcs1(key)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			zki, err := ZKI(tt.key, testZKIInput())
			require.NoError(t, err)
			assert.Equal(t, testZKI, zki)
		})
	}

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	for _, tt := range []struct {
		name string
		key  crypto.Signer
	}{
		{"a signer that signs with PSS", digestSigner{pub: &key.PublicKey, sign: func(digest []byte) ([]byte, error) {
			return rsa.SignPSS(rand.Reader, key, crypto.SHA256, digest, nil)
		}}},
		{"a signer that hashes the digest again", digestSigner{pub: &key.PublicKey, sign: func(digest []byte) ([]byte, error) {
			again := sha256.Sum256(digest)
			return rsa.SignPKCS1v15(nil, key, crypto.SHA256, again[:])
		}}},
		{"a signer of another key", digestSigner{pub: &key.PublicKey, sign: pkcs1(other)}},
	} {
		t.Run(tt.name+" is refused", func(t *testing.T) {
			_, err := ZKI(tt.key, testZKIInput())
			assert.ErrorContains(t, err, "RSA PKCS#1 v1.5 with SHA-256")
		})
	}
}
