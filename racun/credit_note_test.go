package racun

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/cal"
	"github.com/invopop/gobl/cbc"
	"github.com/invopop/gobl/rules"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/invopop/gobl.hr.fiskal/addon/fiskal"
)

// stornoNumber and stornoIssuedAt are the number and issue time of the
// storno of each example, a day after it.
const (
	stornoNumber   = "2001"
	stornoIssuedAt = "07.11.2026T14:00:00"
)

// storno is the storno of an example numbered stornoNumber and issued at
// stornoIssuedAt.
func storno(t *testing.T, name string) *bill.Invoice {
	t.Helper()
	return stornoAt(t, name, stornoNumber, time.Date(2026, 11, 7, 14, 0, 0, 0, zagreb))
}

// stornoAt cancels an example with GOBL's Correct: a credit note of the
// whole invoice, given its number, its issue time at (as a Croatian clock
// shows it) and its operator at the till, and valid.
func stornoAt(t *testing.T, name, number string, at time.Time) *bill.Invoice {
	t.Helper()
	inv := loadExample(t, name).Extract().(*bill.Invoice)
	op := fiskal.Operator(inv.Supplier.People)
	require.NotNil(t, op)
	now := at.In(zagreb)
	require.NoError(t, inv.Correct(bill.Credit, bill.WithIssueDate(cal.DateOf(now))))
	inv.Code = cbc.Code(number)
	inv.IssueTime = cal.NewTime(now.Hour(), now.Minute(), now.Second())
	inv.Supplier.People = append(inv.Supplier.People, op)
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	return inv
}

// negative turns the sign of an amount as the schema writes it (IznosType):
// "1.00" becomes "-1.00" and back, and a zero keeps no sign.
func negative(a string) string {
	switch {
	case a == "":
		return ""
	case strings.HasPrefix(a, "-"):
		return a[1:]
	case strings.Trim(a, "0.") == "":
		return a
	}
	return "-" + a
}

// negativeTaxes is a copy of taxes with their bases and amounts negative and
// their rates as they are.
func negativeTaxes(taxes []*Tax) []*Tax {
	var out []*Tax
	for _, tx := range taxes {
		out = append(out, &Tax{Rate: tx.Rate, Base: negative(tx.Base), Amount: negative(tx.Amount)})
	}
	return out
}

// stornoOf is the Invoice CIS receives for the storno of r: r with every
// amount negative, the storno's number and issue time, and its ZKI.
func stornoOf(t *testing.T, r *Invoice) *Invoice {
	t.Helper()
	s := *r
	s.Number = &Number{Sequential: stornoNumber, Premises: r.Number.Premises, Device: r.Number.Device}
	s.IssuedAt = stornoIssuedAt
	s.VAT = negativeTaxes(r.VAT)
	s.ConsumptionTax = negativeTaxes(r.ConsumptionTax)
	s.OtherTaxes = nil
	for _, o := range r.OtherTaxes {
		s.OtherTaxes = append(s.OtherTaxes, &OtherTax{Name: o.Name, Rate: o.Rate, Base: negative(o.Base), Amount: negative(o.Amount)})
	}
	s.VATExemptAmount = negative(r.VATExemptAmount)
	s.MarginAmount = negative(r.MarginAmount)
	s.NotSubjectAmount = negative(r.NotSubjectAmount)
	s.Fees = nil
	for _, f := range r.Fees {
		s.Fees = append(s.Fees, &Fee{Name: f.Name, Amount: negative(f.Amount)})
	}
	s.Total = negative(r.Total)
	zki, err := ZKI(testKey(t), &ZKIInput{
		IssuerOIB: s.IssuerOIB,
		IssuedAt:  cal.MakeDateTime(2026, 11, 7, 14, 0, 0),
		Number:    s.Number,
		Total:     s.Total,
	})
	require.NoError(t, err)
	s.ZKI = zki
	return &s
}

func creditNoteOutName(example string) string {
	return outName("credit-note-" + example)
}

// TestCreditNoteExamples converts the storno of each example: CIS receives
// the example with every amount negative, and the storno's own number,
// issue time and ZKI. Run with -update to write the requests in
// testdata/out again.
func TestCreditNoteExamples(t *testing.T) {
	key := testKey(t)
	for _, name := range examples(t) {
		t.Run(name, func(t *testing.T) {
			r, err := NewInvoice(loadExample(t, name), key)
			require.NoError(t, err)
			s, err := FromInvoice(storno(t, name), key)
			require.NoError(t, err)
			assert.Equal(t, stornoOf(t, r), s)

			data, err := xml.MarshalIndent(requestFor(s), "", "\t")
			require.NoError(t, err)
			data = append(data, '\n')
			if *update {
				require.NoError(t, os.WriteFile(creditNoteOutName(name), data, 0o644)) //nolint:gosec
				return
			}
			want, err := os.ReadFile(creditNoteOutName(name))
			require.NoError(t, err, "run with -update to write it")
			assert.Equal(t, string(want), string(data))
		})
	}
}

func TestCreditNoteValues(t *testing.T) {
	key := testKey(t)
	t.Run("VAT at two rates", func(t *testing.T) {
		r, err := FromInvoice(storno(t, "cash-prices-include-vat.json"), key)
		require.NoError(t, err)
		assert.Equal(t, []*Tax{
			{Rate: "25.00", Base: "-4.00", Amount: "-1.00"},
			{Rate: "13.00", Base: "-5.00", Amount: "-0.65"},
		}, r.VAT)
		assert.Equal(t, "-10.65", r.Total)
		qr, err := r.QR("")
		require.NoError(t, err)
		assert.Equal(t, "https://porezna.gov.hr/rn?zki="+r.ZKI+"&datv=20261107_1400&izn=-1065", qr)
	})
	t.Run("PP and a fee", func(t *testing.T) {
		r, err := FromInvoice(storno(t, "deposit-card.json"), key)
		require.NoError(t, err)
		require.NotEmpty(t, r.Fees)
		for _, f := range r.Fees {
			assert.True(t, strings.HasPrefix(f.Amount, "-"), "fee %s", f.Name)
		}
		r, err = FromInvoice(storno(t, "consumption-tax-bar.json"), key)
		require.NoError(t, err)
		require.NotEmpty(t, r.ConsumptionTax)
		for _, pp := range r.ConsumptionTax {
			assert.False(t, strings.HasPrefix(pp.Rate, "-"), "the rate keeps its sign")
			assert.True(t, strings.HasPrefix(pp.Base, "-"))
			assert.True(t, strings.HasPrefix(pp.Amount, "-"))
		}
	})
	t.Run("a standard invoice keeps its amounts", func(t *testing.T) {
		r, err := NewInvoice(loadExample(t, "cash-prices-include-vat.json"), key)
		require.NoError(t, err)
		assert.Equal(t, "10.65", r.Total)
	})
}
