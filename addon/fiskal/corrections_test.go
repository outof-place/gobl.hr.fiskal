package fiskal_test

import (
	"testing"

	"github.com/invopop/gobl.hr.fiskal/addon/fiskal"
	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/cal"
	"github.com/invopop/gobl/cbc"
	"github.com/invopop/gobl/l10n"
	"github.com/invopop/gobl/num"
	"github.com/invopop/gobl/org"
	"github.com/invopop/gobl/rules"
	"github.com/invopop/gobl/schema"
	"github.com/invopop/gobl/tax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// creditNote is the storno of testInvoice: a credit note of the whole
// invoice, numbered 1002, with the amounts it cancels as positive.
func creditNote() *bill.Invoice {
	inv := testInvoice()
	inv.Type = bill.InvoiceTypeCreditNote
	inv.Code = "1002"
	inv.Preceding = []*org.DocumentRef{{Series: "SHOP1", Code: "1001", IssueDate: cal.NewDate(2026, 11, 6)}}
	return inv
}

func TestCreditNote(t *testing.T) {
	t.Run("of the invoice it cancels", func(t *testing.T) {
		inv := creditNote()
		require.NoError(t, inv.Calculate())
		require.NoError(t, rules.Validate(inv))
		assert.Equal(t, "6.25", inv.Totals.Payable.String(), "a credit note gives the amounts it cancels as positive")
	})

	tests := []struct {
		name string
		edit func(*bill.Invoice)
		code string
	}{
		{"without the invoice it cancels", func(inv *bill.Invoice) { inv.Preceding = nil }, "43"},
		{"of two invoices", func(inv *bill.Invoice) {
			inv.Preceding = append(inv.Preceding, &org.DocumentRef{Code: "1000", IssueDate: cal.NewDate(2026, 11, 5)})
		}, "43"},
		{"without the issue date of the invoice it cancels", func(inv *bill.Invoice) { inv.Preceding[0].IssueDate = nil }, "44"},
		{"with negative amounts", func(inv *bill.Invoice) { inv.Lines[0].Item.Price = num.NewAmount(-250, 2) }, "19"},
		{"with a PP charge whose base is negative", func(inv *bill.Invoice) {
			base := num.MakeAmount(-500, 2)
			inv.Charges = []*bill.Charge{{
				Ext:     tax.ExtensionsOf(cbc.CodeMap{fiskal.ExtKeyTaxCategory: fiskal.TaxLabelPP}),
				Percent: num.NewPercentage(3, 2),
				Base:    &base,
			}}
		}, "39"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := creditNote()
			tt.edit(inv)
			assertFault(t, inv, faultCode(tt.code))
		})
	}
}

// GOBL's Correct turns a fiscalized invoice into its storno. The storno is a
// new invoice, issued now by the person at the till, so it keeps neither the
// time nor the operator of the invoice it cancels.
func TestCorrect(t *testing.T) {
	zagreb := tax.RegimeDefFor(l10n.HR).TimeLocation()

	t.Run("credit note", func(t *testing.T) {
		inv := testInvoice()
		require.NoError(t, inv.Calculate())
		before := cal.TodayIn(zagreb)
		require.NoError(t, inv.Correct(bill.Credit, bill.WithReason("Storno")))
		after := cal.TodayIn(zagreb)

		assert.Equal(t, bill.InvoiceTypeCreditNote, inv.Type)
		require.Len(t, inv.Preceding, 1)
		assert.Equal(t, cbc.Code("1001"), inv.Preceding[0].Code)
		assert.Equal(t, cal.NewDate(2026, 11, 6), inv.Preceding[0].IssueDate)
		assert.Contains(t, []cal.Date{before, after}, inv.IssueDate, "the storno is dated today in Croatia")
		assert.Nil(t, inv.IssueTime, "the storno needs its own issue time")
		assert.Nil(t, fiskal.Operator(inv.Supplier.People), "the storno needs its own operator")
		assert.Equal(t, "6.25", inv.Totals.Payable.String())

		faults := rules.Validate(inv)
		require.Error(t, faults)
		assert.True(t, faults.HasCode(faultCode("02")), "got %s", faults)
		assert.True(t, faults.HasCode(faultCode("14")), "got %s", faults)

		inv.Code = "1002"
		inv.IssueTime = cal.NewTime(9, 30, 0)
		inv.Supplier.People = testInvoice().Supplier.People
		require.NoError(t, inv.Calculate())
		require.NoError(t, rules.Validate(inv))
	})

	t.Run("credit note with its issue date", func(t *testing.T) {
		inv := testInvoice()
		require.NoError(t, inv.Calculate())
		date := cal.MakeDate(2026, 11, 7)
		require.NoError(t, inv.Correct(bill.Credit, bill.WithIssueDate(date)))
		assert.Equal(t, date, inv.IssueDate)
		assert.Nil(t, inv.IssueTime)
	})

	for _, opt := range []struct {
		name string
		typ  schema.Option
	}{
		{"corrective", bill.Corrective},
		{"debit note", bill.Debit},
	} {
		t.Run(opt.name+" refused", func(t *testing.T) {
			inv := testInvoice()
			require.NoError(t, inv.Calculate())
			assert.ErrorContains(t, inv.Correct(opt.typ), "invalid correction type")
			assert.Equal(t, bill.InvoiceTypeStandard, inv.Type, "a refused correction leaves the invoice as it was")
		})
	}
}
