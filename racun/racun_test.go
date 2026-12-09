package racun

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// testCertificate makes a self-signed RSA certificate shaped like a FINA
// fiscalization certificate. It is valid from before the cassettes were
// recorded until an hour from now, so that a client whose clock is a
// cassette's time can sign with it.
func testCertificate(t *testing.T) *Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      finaSubject("FISKAL TEST", "HR"+invopopOIB),
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &Certificate{Cert: cert, Key: key}
}

// finaSubject is a subject shaped like a FINA Fiskal certificate's, with
// the given organizationIdentifier.
func finaSubject(commonName, organizationID string) pkix.Name {
	return pkix.Name{
		CommonName:   commonName,
		Organization: []string{"INVOPOP"},
		Country:      []string{"HR"},
		ExtraNames:   []pkix.AttributeTypeAndValue{{Type: oidOrganizationIdentifier, Value: organizationID}},
	}
}

// invopopOIB is Invopop's own OIB, the issuer of the test invoices and the
// one the demo certificate carries.
const invopopOIB = "80432461483"

// testBase is the taxable base of every tax in the test invoices.
const (
	testBase     = "10.00"
	testTotal    = "12.50"
	testPremises = "SHOP1"
)

// testRequest is a cash invoice of €12.50 with 25 % VAT, issued by
// Invopop's demo OIB.
func testRequest() *InvoiceRequest {
	issued := time.Date(2026, 11, 6, 13, 58, 10, 0, time.UTC)
	return &InvoiceRequest{
		ID: InvoiceRequestID,
		Header: &Header{
			MessageID: "24d544c5-859a-47e2-85dc-0e1ce881b819",
			SentAt:    issued.Format(DateTimeFormat),
		},
		Invoice: &Invoice{
			IssuerOIB:     "80432461483",
			InVATSystem:   true,
			IssuedAt:      issued.Format(DateTimeFormat),
			SequenceScope: SequencePremises,
			Number:        &Number{Sequential: "1", Premises: testPremises, Device: "1"},
			VAT:           []*Tax{{Rate: "25.00", Base: testBase, Amount: "2.50"}},
			Total:         testTotal,
			PaymentMethod: PaymentCash,
			OperatorOIB:   "80432461483",
			ZKI:           "8b55b3586e66d00b33266e44a774a408",
		},
	}
}

// fullRequest is testRequest with every optional element filled.
func fullRequest() *InvoiceRequest {
	req := testRequest()
	r := req.Invoice
	r.ConsumptionTax = []*Tax{{Rate: "3.00", Base: testBase, Amount: "0.30"}}
	r.OtherTaxes = []*OtherTax{{Name: "Porez na luksuz", Rate: "15.00", Base: testBase, Amount: "1.50"}}
	r.VATExemptAmount = "1.00"
	r.MarginAmount = "2.00"
	r.NotSubjectAmount = "3.00"
	r.Fees = []*Fee{{Name: "Povratna naknada", Amount: "0.10"}}
	r.LateDelivery = true
	r.BuyerOIB = "12345678903"
	return req
}
