package ca

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// capturedAt is when testdata/chains was captured. The servers' certificates
// last a year, so they are checked at that time.
var capturedAt = time.Date(2026, time.November, 11, 12, 0, 0, 0, time.UTC)

// TestChains checks that each environment's pool trusts the TLS certificate
// its CIS server sends, and that the other environment's pool does not.
// Each server sends its certificate alone, so only the embedded chain can
// complete it. The same certificate serves every port of a host.
//
// To capture the chains again, after CIS renews its certificates, run for
// each host:
//
//	openssl s_client -connect <host>:8449 -servername <host> -showcerts </dev/null \
//	  | awk '/BEGIN CERT/,/END CERT/' > testdata/chains/<host>.pem
//
// and set capturedAt to the time of the capture.
func TestChains(t *testing.T) {
	tests := []struct {
		host        string
		trusted     *x509.CertPool
		untrusted   *x509.CertPool
		environment string
	}{
		{"cistest.apis-it.hr", Demo(), Production(), "test"},
		{"cis.porezna-uprava.hr", Production(), Demo(), "production"},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			certs := loadCerts(t, filepath.Join("testdata", "chains", tt.host+".pem"))
			leaf := certs[0]
			intermediates := x509.NewCertPool()
			for _, c := range certs[1:] {
				intermediates.AddCert(c)
			}
			opts := x509.VerifyOptions{
				DNSName:       tt.host,
				Intermediates: intermediates,
				CurrentTime:   capturedAt,
			}

			opts.Roots = tt.trusted
			_, err := leaf.Verify(opts)
			assert.NoError(t, err, "the %s chain does not trust %s", tt.environment, tt.host)

			opts.Roots = tt.untrusted
			_, err = leaf.Verify(opts)
			assert.Error(t, err, "the other environment's chain trusts %s", tt.host)
		})
	}
}

// TestContents checks that each embedded file holds exactly the CAs FINA
// publishes for its environment, by the SHA-256 of the certificate on
// FINA's own pages: fina-ca-root-certifikati for the RSA hierarchy,
// fina-ca-certifikati-ecc for G2 TLS and TLS CA 2026, and
// certifikati-za-testiranje-i-demonstraciju/fina-demo-ca-certifikati for
// the demo ones, all under https://www.fina.hr/finadigicert/.
func TestContents(t *testing.T) {
	tests := map[string]map[string]string{
		"fina-demo.pem": {
			"Fina Demo CA 2020":        "9771586d69dca73d70e196b7aa059def3d47b2de4bc080e738e5b1bc8a105bd2",
			"Fina Demo Root CA":        "a0628e66bcfc6ded7b6d8457df57ad5477ee55b7d6e1161e25212bd5b1b1e14d",
			"Fina Demo TLS CA 2024":    "fffd7e6bb76b92ec041d639a4e0fb781abe762211731f8ff7eb92fd84ba692fc",
			"Fina Demo Root CA G2 TLS": "80342882ce5e573e96cd7e3479d26e4b00b230bd2fc2900c4947e9a9755b8189",
		},
		"fina.pem": {
			"Fina RDC 2020":       "4140b70629fda4b8a36fd53fb0aa53237157869931b8b2308fd05df3ff7d78ab",
			"Fina RDC 2025":       "ecd2605cfe4a0b27abeb670513850cb048e486815cce4bdfbf698ad82403c2fe",
			"Fina Root CA":        "5ab4fcdb180b5b6af0d262a2375a2c77d25602015d96648756611e2e78c53ad3",
			"Fina TLS CA 2026":    "a2dafdd06cb178e66dd8116f3bbec6b8590c671301a658f7134b632936d8e26b",
			"Fina Root CA G2 TLS": "6900fcb33ef70323c2af207d3fcb68cabd88679e62420d327d98872e57dbccca",
		},
	}
	for file, want := range tests {
		t.Run(file, func(t *testing.T) {
			got := map[string]string{}
			for _, c := range loadCerts(t, file) {
				got[c.Subject.CommonName] = fmt.Sprintf("%x", sha256.Sum256(c.Raw))
				assert.True(t, c.IsCA, "%s is not a CA", c.Subject.CommonName)
				assert.Equal(t, "Financijska agencija", c.Subject.Organization[0])
			}
			assert.Equal(t, want, got)
		})
	}
}

// TestIntermediates checks that each intermediate chains to a root of its own
// file and to none of the other: a pool with an intermediate and not its
// root trusts nothing that intermediate issues.
func TestIntermediates(t *testing.T) {
	pools := map[string]*x509.CertPool{"fina-demo.pem": roots(t, "fina-demo.pem"), "fina.pem": roots(t, "fina.pem")}
	for file := range pools {
		for _, c := range loadCerts(t, file) {
			for other, pool := range pools {
				_, err := c.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: capturedAt.AddDate(0, 0, 7),
					KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
				if other == file {
					assert.NoError(t, err, "%s has no root in %s", c.Subject.CommonName, file)
				} else {
					assert.Error(t, err, "%s of %s chains to a root in %s", c.Subject.CommonName, file, other)
				}
			}
		}
	}
}

// roots returns a pool with only the self-signed certificates of a file.
func roots(t *testing.T, file string) *x509.CertPool {
	t.Helper()
	p := x509.NewCertPool()
	for _, c := range loadCerts(t, file) {
		if c.CheckSignatureFrom(c) == nil {
			p.AddCert(c)
		}
	}
	return p
}

// loadCerts parses every PEM certificate in a file, in order.
func loadCerts(t *testing.T, path string) []*x509.Certificate {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var certs []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		c, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		certs = append(certs, c)
	}
	require.NotEmpty(t, certs, "no certificate in %s", path)
	return certs
}
