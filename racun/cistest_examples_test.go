package racun

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/cal"
	"github.com/invopop/gobl/cbc"
	"github.com/stretchr/testify/require"
)

// TestCISTestExamples converts each example and fiscalizes it through the
// whole client, with a number and an issue time taken from when it is sent.
// It replays the cassettes, or records them with -record.
func TestCISTestExamples(t *testing.T) {
	for i, name := range examples(t) {
		t.Run(name, func(t *testing.T) {
			cassette := "example-" + strings.TrimSuffix(name, ".json")
			fiscalizeCassette(t, cassette, true, func(t *testing.T, cert *Certificate, sentAt time.Time, messageID string) *InvoiceRequest {
				inv := loadExample(t, name).Extract().(*bill.Invoice)
				now := sentAt.In(zagreb)
				inv.Code = cbc.Code(invoiceNumber(sentAt, i))
				inv.IssueDate = cal.DateOf(now)
				inv.IssueTime = cal.NewTime(now.Hour(), now.Minute(), now.Second())
				r, err := FromInvoice(inv, cert.Key)
				require.NoError(t, err)
				return &InvoiceRequest{
					ID:      InvoiceRequestID,
					Header:  &Header{MessageID: messageID, SentAt: now.Format(DateTimeFormat)},
					Invoice: r,
				}
			})
		})
	}
}

// stornoCassettes is the prefix of the names of TestCISTestStorno's
// cassettes.
const stornoCassettes = "storno-"

// TestCISTestStorno fiscalizes the storno of each example through the whole
// client, with a number and an issue time taken from when it is sent, and
// expects CIS test to accept it. The request names no invoice it cancels,
// so the storno goes alone. It replays the cassettes, or records them with
// -record and a demo certificate. Until one is recorded it is skipped; then
// a missing one fails, as in the other tests.
func TestCISTestStorno(t *testing.T) {
	recorded, err := filepath.Glob(filepath.Join(cisTestDir, stornoCassettes+"*.json"))
	require.NoError(t, err)
	if len(recorded) == 0 && !*record {
		t.Skipf("no %s* cassettes in %s: record them with a FINA demo certificate, "+
			"go test ./racun/ -run TestCISTestStorno -record with %s and %s set (see README)",
			stornoCassettes, cisTestDir, envCertificate, envPassword)
	}
	for i, name := range examples(t) {
		t.Run(name, func(t *testing.T) {
			cassette := stornoCassettes + strings.TrimSuffix(name, ".json")
			fiscalizeCassette(t, cassette, true, func(t *testing.T, cert *Certificate, sentAt time.Time, messageID string) *InvoiceRequest {
				r, err := FromInvoice(stornoAt(t, name, invoiceNumber(sentAt, i), sentAt), cert.Key)
				require.NoError(t, err)
				return &InvoiceRequest{
					ID:      InvoiceRequestID,
					Header:  &Header{MessageID: messageID, SentAt: sentAt.In(zagreb).Format(DateTimeFormat)},
					Invoice: r,
				}
			})
		})
	}
}
