package fiskal

import (
	"slices"

	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/cal"
	"github.com/invopop/gobl/cbc"
	"github.com/invopop/gobl/org"
	"github.com/invopop/gobl/tax"
)

// CIS corrects an invoice it has received with a storno (storniranje): a
// new invoice, with its own number, time and operator, that gives the items
// of the invoice it cancels with their amounts negative. Only the payment
// method and the buyer's OIB can change otherwise, on the day of issue,
// with a method racun does not implement; after that day they change with
// a storno and a new invoice (spec v2.7, §2.1.6). The QR code of a storno
// has its negative total (§2.7).
//
// In GOBL a storno is a credit note of the invoice it cancels, given in
// preceding. A credit note gives the amounts it cancels as positive, and
// racun sends them to CIS negative. A credit note of some of the items
// cancels only those. The CIS message has no element for the invoice a
// storno cancels: only the printed storno names it.

// invoiceCorrectionDefinitions let GOBL's Correct turn an invoice into its
// storno, and only into a credit note.
var invoiceCorrectionDefinitions = tax.CorrectionSet{
	{
		Schema:     bill.ShortSchemaInvoice,
		Types:      []cbc.Key{bill.InvoiceTypeCreditNote},
		Normalizer: new(correctionNormalizer),
	},
}

// correctionNormalizer leaves out of a storno what it can't share with the
// invoice it cancels. The storno is issued now, so the issue time goes, and
// rule 02 asks for the storno's own: it goes into the ZKI. Without an issue
// date option GOBL dates the storno today in UTC, so that date goes too and
// GOBL dates it again in Croatian time. The operator is the person who
// issues the storno, so the cancelled invoice's operator goes, and rule 14
// asks for one.
type correctionNormalizer struct{}

func (*correctionNormalizer) Normalize(doc any) {
	in, ok := doc.(*bill.CorrectionNormalize)
	if !ok || in.Invoice == nil {
		return
	}
	in.Invoice.IssueTime = nil
	if in.Opts == nil || in.Opts.IssueDate == nil {
		in.Invoice.IssueDate = cal.Date{}
	}
	if sup := in.Invoice.Supplier; sup != nil {
		sup.People = slices.DeleteFunc(sup.People, func(p *org.Person) bool {
			return isOperator(p)
		})
	}
}

func invoiceIsCreditNote(val any) bool {
	inv, ok := val.(*bill.Invoice)
	return ok && inv != nil && inv.Type == bill.InvoiceTypeCreditNote
}
