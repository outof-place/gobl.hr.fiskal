package fiskal

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/cbc"
	"github.com/invopop/gobl/currency"
	"github.com/invopop/gobl/l10n"
	"github.com/invopop/gobl/num"
	"github.com/invopop/gobl/org"
	"github.com/invopop/gobl/regimes/hr"
	"github.com/invopop/gobl/rules"
	"github.com/invopop/gobl/rules/is"
	"github.com/invopop/gobl/tax"
)

// sequentialPattern is the sequential number of an invoice, its code: digits
// with no leading zero (BrOznRac).
var sequentialPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

// PersonKeyOperator marks the supplier person who issued the invoice, the
// operator. Exactly one supplier person has it. The hr-eracun-v1 addon
// uses the same key.
const PersonKeyOperator cbc.Key = "operator"

// Operator provides the person who issued the invoice: the supplier person
// with the operator key, when exactly one has it. No other person is taken
// in their place; the rules require exactly one, with an OIB identity.
func Operator(people []*org.Person) *org.Person {
	var op *org.Person
	for _, p := range people {
		if !isOperator(p) {
			continue
		}
		if op != nil {
			return nil
		}
		op = p
	}
	return op
}

// -- Normalization --------------------------------------------------------

func normalizeInvoice(inv *bill.Invoice) {
	if inv == nil {
		return
	}
	inv.Code = normalizeCode(inv.Code)
	if inv.Supplier != nil {
		normalizeSupplier(inv.Supplier)
		if inv.Series == cbc.CodeEmpty {
			inv.Series = Series(inv.Supplier.Ext)
		}
	}
}

// normalizeSupplier sets the numbering scope to its default, per business
// premises.
func normalizeSupplier(p *org.Party) {
	if !p.Ext.Has(ExtKeySequenceScope) {
		p.Ext = p.Ext.Set(ExtKeySequenceScope, SequencePremises)
	}
}

// normalizeCode removes the leading zeros of a code made only of digits,
// so "000042" becomes "42". CIS refuses leading zeros in the sequential
// number (BrOznRac), and a sequence often pads its numbers, such as to six
// digits. When the invoice is numbered before it is validated, a padded
// code would use up a number that is never issued.
// A code with other characters, or with only zeros, is left for rule 01
// to refuse.
func normalizeCode(code cbc.Code) cbc.Code {
	s := code.String()
	for _, c := range s {
		if c < '0' || c > '9' {
			return code
		}
	}
	if t := strings.TrimLeft(s, "0"); t != "" {
		return cbc.Code(t)
	}
	return code
}

// Series provides the invoice series that matches the numbering scope, from
// the supplier's extensions: the business premises label for scope P, such
// as "SHOP1", or the premises and device labels for scope N, such as
// "SHOP1/1". It is empty without the labels.
//
// An invoice sequence belongs to one series. A sequence that runs per
// supplier tax ID and series then numbers each business premises, or each
// device, on its own, as the numbering scope requires. A till that numbers
// its own invoices can leave the series empty.
func Series(ext tax.Extensions) cbc.Code {
	premises := ext.Get(ExtKeyPremises)
	if premises == cbc.CodeEmpty {
		return cbc.CodeEmpty
	}
	if ext.Get(ExtKeySequenceScope) != SequenceDevice {
		return premises
	}
	device := ext.Get(ExtKeyDevice)
	if device == cbc.CodeEmpty {
		return cbc.CodeEmpty
	}
	return premises + "/" + device
}

// -- Rule set -------------------------------------------------------------

// billInvoiceRules are the rules of an invoice. Each fault code, such as 17,
// keeps its meaning for good: the numbers are not in order, and a
// removed rule leaves its number unused, never given to another rule.
func billInvoiceRules() *rules.Set {
	return rules.For(new(bill.Invoice),
		// The code is not required: a draft has none until it is numbered,
		// and GOBL signs an invoice only with a code.
		rules.Field("code",
			rules.AssertIfPresent("01", "invoice code must be the sequential number: digits with no leading zero (BrOznRac)",
				is.MatchesRegexp(sequentialPattern),
			),
		),
		// A till that numbers its own invoices can leave the series empty.
		rules.When(is.Func("has a series", invoiceHasSeries),
			rules.Assert("17", "invoice series must match the numbering scope: the premises label for scope P, or <premises>/<device> for scope N, so that each counter numbers one premises or one device (OznSlijed)",
				is.Func("series matches the numbering scope", seriesMatchesScope),
			),
		),
		// The addon does not fill in a missing issue time with the current
		// time: the invoice must arrive with it. A normalizer runs on every
		// calculation, so it would take the time a draft is first
		// calculated, not the time the invoice is issued.
		rules.Field("issue_time",
			rules.Assert("02", "invoice issue time is required: it goes into the ZKI (DatVrijeme)", is.Present),
		),
		// CIS receives the amounts in euros (spec v2.7, p. 10), but the VAT Act
		// (Art. 81) lets an invoice show them in another currency too. The
		// racun conversion converts the invoice with its exchange rate.
		rules.Assert("03", "invoice must be in EUR or provide an exchange rate to EUR: CIS receives the amounts in euros",
			currency.CanConvertTo(currency.EUR),
		),
		// The payment method is an element of the invoice, reported and
		// printed (Fiscalization Act, Art. 2(7) and Art. 7(1)(3)). The till
		// knows it, so the addon does not fill it in: CIS uses O (other) for
		// several methods or one not on its list, not for an unknown one.
		rules.Assert("34", "invoice payment requires the payment method: an advance, for a sale paid at the till, or payment instructions (NacinPlac)",
			is.Func("has a payment method", hasPaymentMethod),
		),
		rules.Field("payment",
			rules.Field("advances",
				rules.Each(
					rules.Field("key",
						rules.Assert("35", "invoice payment advance requires the payment means key, such as cash or card; other for a method CIS does not list (NacinPlac)", is.Present),
					),
				),
			),
		),
		rules.Field("supplier",
			rules.Field("tax_id",
				rules.Assert("11", "invoice supplier tax ID is required, with country HR and the supplier's OIB (Oib)", is.Present),
				rules.Field("country",
					rules.Assert("12", "invoice supplier tax ID must be Croatian (Oib)", is.In(l10n.HR.Tax())),
				),
				rules.Field("code",
					rules.Assert("13", "invoice supplier tax ID code is required: the supplier's OIB, also when it is not registered for VAT (Oib)", is.Present),
				),
			),
			// No default: a wrong status reaches CIS with no error, and only
			// the supplier knows it.
			// The premises and device change with each sale, so the supplier
			// of each invoice gives the ones of that sale: they have no
			// default, and a supplier stored with the labels of one till
			// must be changed for a sale at another.
			rules.Field("ext",
				rules.Assert("05", fmt.Sprintf("invoice supplier ext requires the business premises (%s) and device (%s) labels (BrRac)", ExtKeyPremises, ExtKeyDevice),
					tax.ExtensionsRequire(ExtKeyPremises, ExtKeyDevice),
				),
				rules.Assert("06", fmt.Sprintf("invoice supplier ext %s must be up to 20 letters and digits (OznPosPr)", ExtKeyPremises),
					tax.ExtensionHasValidCode(ExtKeyPremises),
				),
				rules.Assert("07", fmt.Sprintf("invoice supplier ext %s must be up to 20 digits with no leading zero (OznNapUr)", ExtKeyDevice),
					tax.ExtensionHasValidCode(ExtKeyDevice),
				),
				rules.Assert("08", fmt.Sprintf("invoice supplier ext %s must be P or N (OznSlijed)", ExtKeySequenceScope),
					tax.ExtensionHasValidCode(ExtKeySequenceScope),
				),
				rules.Assert("30", fmt.Sprintf("invoice supplier ext requires %s: whether the supplier is registered for VAT (USustPdv)", ExtKeyVATStatus),
					tax.ExtensionsRequire(ExtKeyVATStatus),
				),
				rules.Assert("31", fmt.Sprintf("invoice supplier ext %s must be %s or %s (USustPdv)", ExtKeyVATStatus, VATStatusRegistered, VATStatusNotRegistered),
					tax.ExtensionHasValidCode(ExtKeyVATStatus),
				),
			),
			rules.Field("people",
				rules.Assert("14", "invoice supplier requires exactly one person with the operator key: the person at the till, or the supplier for a self-service device (OibOper)",
					is.Func("has one operator", peopleHaveOneOperator),
				),
				rules.Each(
					rules.When(is.Func("operator", isOperator),
						rules.Field("identities",
							rules.Assert("15", "invoice supplier operator requires an identity of type OIB (OibOper)",
								is.Func("has OIB", identitiesHaveOIB),
							),
						),
					),
				),
			),
		),
		// A customer with a Croatian tax ID is a Croatian business, whose OIB
		// the invoice must report when paid in cash or by card (spec v2.7,
		// p. 10). CIS can't tell a business without its OIB from a private
		// person, so it would accept the invoice: a tax ID with no code is a
		// mistake that only this rule catches.
		rules.Field("customer",
			rules.When(is.Func("has a Croatian tax ID", partyHasCroatianTaxID),
				rules.Field("tax_id",
					rules.Field("code",
						rules.Assert("29", "invoice customer with a Croatian tax ID requires its OIB as the tax ID code (OibPrimateljaRacuna)", is.Present),
					),
				),
			),
		),
		// CIS receives only the total from an issuer not registered for VAT,
		// so VAT charged on its invoice would not be reported. Such an issuer
		// must not show VAT anyway (Art. 90.g of the VAT Act).
		rules.When(is.Func("supplier not registered for VAT", supplierNotRegisteredForVAT),
			rules.Field("totals",
				rules.Assert("16", "invoice from a supplier not registered for VAT must not charge VAT: CIS receives only its total (Art. 90.g of the VAT Act)",
					is.Func("charges no VAT", totalsChargeNoVAT),
				),
			),
		),
		// Rules 18 to 23 refuse what the racun conversion can't convert.
		// racun does not check them again: these rules are the only check,
		// and a valid invoice must always convert. An invoice is numbered
		// before it is fiscalized, and a numbered invoice that is never issued
		// leaves a gap in the sequence, which Art. 9(2) of the
		// Fiscalization Act forbids.
		//
		// Rules 18 and 19 leave a correction one shape: a storno, a credit
		// note with the amounts it cancels as positive, which racun sends
		// negative (see corrections.go). Rule 21, a charge without taxes,
		// went when racun began to report fees.
		//
		// Rules 20, 22 and 23 stay: the invoice request has no element for a
		// rounding amount, a discount without taxes or a line without taxes.
		// Each changes the total but no tax breakdown, and CIS checks that
		// the total is the sum of the breakdowns (check v166, spec v2.7,
		// p. 212). A line must say how VAT applies to it, even when it is
		// exempt or outside its scope, for racun to put its amount in the
		// right breakdown.
		rules.Field("type",
			rules.Assert("18", "invoice type must be standard, or credit-note for a storno, the only correction CIS receives as an invoice",
				is.In(bill.InvoiceTypeStandard, bill.InvoiceTypeCreditNote),
			),
		),
		rules.Field("totals",
			rules.Assert("19", "invoice total must not be negative: a storno is a credit note, which gives the amounts it cancels as positive",
				is.Func("payable not negative", totalsPayableNotNegative),
			),
			rules.Assert("20", "invoice rounding is not supported: the invoice request has no element for it",
				is.Func("no rounding", totalsHaveNoRounding),
			),
		),
		// A storno names the invoice it cancels, which the CIS message has
		// no element for: only the printed storno ties the two.
		rules.When(is.Func("credit note", invoiceIsCreditNote),
			rules.Field("preceding",
				rules.Assert("43", "invoice credit note requires the one invoice it cancels in preceding: a storno cancels the items of one invoice",
					is.Present, is.Length(1, 1),
				),
				rules.Each(
					rules.Field("issue_date",
						rules.Assert("44", "invoice credit note preceding requires the issue date of the invoice it cancels", is.Present),
					),
				),
			),
		),
		// The consumption tax (PP) is a charge on the whole invoice, labelled
		// PP in hr-fiskal-tax-category, as hr-eracun-v1 writes it. GOBL works
		// out its amount from its percent and base, and racun sends each one
		// as a Pnp entry, with no other check: these rules are the only one.
		//
		// PP is not part of the VAT base, so the charge has no taxes. CIS
		// receives one entry for each rate, so the drinks at one rate share
		// one charge: two charges would round twice, and CIS would get a
		// total that is not the sum of its entries (check v166).
		rules.Field("charges",
			rules.Assert("41", "invoice charges must have one consumption tax (PP) charge for each rate, with the amount without VAT of all its drinks as its base: CIS receives one Pnp entry for each rate",
				is.Func("one PP charge per rate", chargesHaveOnePPPerRate),
			),
			rules.Each(
				rules.Field("ext",
					rules.Assert("36", fmt.Sprintf("invoice charge ext %s must be %s, the consumption tax", ExtKeyTaxCategory, TaxLabelPP),
						tax.ExtensionHasValidCode(ExtKeyTaxCategory),
					),
				),
				rules.When(is.Func("consumption tax", chargeIsConsumptionTax),
					rules.Field("taxes",
						rules.Assert("37", "invoice charge with the consumption tax (PP) must have no taxes: PP is not part of the VAT base, and CIS receives it apart (Pnp)",
							is.Empty,
						),
					),
					rules.Field("percent",
						rules.Assert("38", "invoice charge with the consumption tax (PP) requires the municipality's rate as its percent, from 0 to 3 %: CIS refuses other rates (errors 183 and 184)",
							is.Present, is.Func("allowed PP percent", ppPercentAllowed),
						),
					),
					rules.Field("base",
						rules.Assert("39", "invoice charge with the consumption tax (PP) requires a base greater than zero: the amount without VAT of the drinks it taxes (Pnp Osnovica), also on a storno, which gives it as positive",
							is.Present, is.Func("positive PP base", ppBasePositive),
						),
					),
					rules.Field("informative",
						rules.Assert("40", "invoice charge with the consumption tax (PP) must not be informative: CIS receives it as part of the total",
							is.Empty,
						),
					),
				),
				// A charge without taxes and without a tax label is a fee,
				// such as a bottle deposit, which racun reports by its name
				// and amount (Naknada). The name is the charge's reason, up
				// to the 100 characters NazivN takes. A charge with the key
				// tax, such as the motor vehicle tax (PPMV), is a tax, not a
				// fee: it belongs in OstaliPor, which racun does not support
				// yet.
				rules.When(is.Func("fee", chargeIsFee),
					rules.Field("reason",
						rules.Assert("26", "invoice charge without taxes is a fee and needs a reason of up to 100 characters: CIS takes it as the fee's name (NazivN)",
							is.Present, is.RuneLength(1, 100),
						),
					),
					rules.Field("key",
						rules.Assert("27", "invoice charge without taxes must not have the key tax: other taxes (OstaliPor) are not supported yet",
							is.NotIn(bill.ChargeKeyTax),
						),
					),
				),
			),
		),
		rules.Field("discounts",
			rules.Each(
				rules.Field("taxes",
					rules.Assert("22", "invoice discount requires VAT: the invoice request has no element for a discount without VAT",
						is.Present, is.Func("has VAT", taxesHaveVAT),
					),
				),
			),
		),
		rules.Field("lines",
			rules.Each(
				// PP is a tax on the drinks the invoice sells, which CIS
				// receives as one entry for each rate, not per line.
				rules.Field("charges",
					rules.Each(
						rules.Field("ext",
							rules.Assert("42", fmt.Sprintf("invoice line charge must not have %s: the consumption tax (PP) is a charge on the whole invoice", ExtKeyTaxCategory),
								tax.ExtensionsExclude(ExtKeyTaxCategory),
							),
						),
					),
				),
				rules.Field("taxes",
					rules.Assert("23", "invoice line requires VAT, with the key exempt or outside-scope when no VAT applies: the invoice request has no element for a line without VAT",
						is.Present, is.Func("has VAT", taxesHaveVAT),
					),
				),
			),
		),
	)
}

// allowedVATPercents are the VAT rates CIS accepts: 0, 5, 13 and 25 %
// (error 182, spec v2.7, p. 213).
var allowedVATPercents = []num.Percentage{
	num.MakePercentage(0, 2),
	num.MakePercentage(5, 2),
	num.MakePercentage(13, 2),
	num.MakePercentage(25, 2),
}

// taxComboRules refuse the taxes that the racun conversion does not support
// yet, for the same reason as rules 18 to 23 of the invoice: taxes other
// than VAT, and reverse charge, whose report to CIS is still to confirm.
// Rule 03 refuses a rate that CIS refuses (error 182), as the invoice would
// be numbered and then never fiscalized.
//
// The consumption tax (PP) is a charge on the whole invoice, not a tax of a
// line, discount or charge. The hr regime has no PP tax category since gobl
// v0.513.0 (invopop/gobl#1055), so GOBL itself refuses PP in a tax set, and
// rule 06, which gave that category its own message, is gone.
func taxComboRules() *rules.Set {
	return rules.For(new(tax.Combo),
		rules.Field("cat",
			rules.Assert("01", "tax category must be VAT: other taxes are not supported yet",
				is.In(tax.CategoryVAT),
			),
		),
		rules.Field("key",
			rules.Assert("02", "VAT key must not be reverse-charge or intra-community: not supported yet",
				is.NotIn(tax.KeyReverseCharge, tax.KeyIntraCommunity),
			),
		),
		rules.When(is.Func("category is VAT", taxComboIsVAT),
			rules.Field("percent",
				rules.AssertIfPresent("03", "VAT percent must be 0, 5, 13 or 25 %: CIS refuses other rates (error 182)",
					is.Func("allowed VAT percent", percentAllowed),
				),
			),
		),
	)
}

// -- Predicates -----------------------------------------------------------

func totalsPayableNotNegative(val any) bool {
	t, ok := val.(*bill.Totals)
	return ok && t != nil && !t.Payable.IsNegative()
}

func totalsHaveNoRounding(val any) bool {
	t, ok := val.(*bill.Totals)
	return ok && t != nil && (t.Rounding == nil || t.Rounding.IsZero())
}

func percentAllowed(val any) bool {
	p, ok := val.(*num.Percentage)
	return ok && p != nil && slices.ContainsFunc(allowedVATPercents, p.Equals)
}

// IsFee reports whether a charge is a fee (Naknada): a charge without taxes
// that adds to the total and is not the consumption tax. An informative
// charge adds nothing, so it is not one.
func IsFee(c *bill.Charge) bool {
	return c != nil && !c.Informative && len(c.Taxes) == 0 && !IsConsumptionTax(c)
}

func chargeIsFee(val any) bool {
	c, ok := val.(*bill.Charge)
	return ok && IsFee(c)
}

// taxesHaveVAT is true when the set has a VAT combo. With no VAT, the
// amount is in the total but in no VAT breakdown, and CIS refuses the
// invoice (check v166).
func taxesHaveVAT(val any) bool {
	ts, ok := val.(tax.Set)
	return ok && ts.Get(tax.CategoryVAT) != nil
}

func taxComboIsVAT(val any) bool {
	tc, ok := val.(*tax.Combo)
	return ok && tc != nil && tc.Category == tax.CategoryVAT
}

func peopleHaveOneOperator(val any) bool {
	people, _ := val.([]*org.Person)
	return Operator(people) != nil
}

func isOperator(val any) bool {
	p, ok := val.(*org.Person)
	return ok && p != nil && p.Key == PersonKeyOperator
}

func identitiesHaveOIB(val any) bool {
	ids, _ := val.([]*org.Identity)
	return org.IdentityForType(ids, hr.IdentityTypeOIB) != nil
}

func partyHasCroatianTaxID(val any) bool {
	p, ok := val.(*org.Party)
	return ok && p != nil && p.TaxID != nil && p.TaxID.Country == l10n.HR.Tax()
}

func invoiceHasSeries(val any) bool {
	inv, ok := val.(*bill.Invoice)
	return ok && inv != nil && inv.Series != cbc.CodeEmpty
}

func seriesMatchesScope(val any) bool {
	inv, ok := val.(*bill.Invoice)
	return ok && inv != nil && inv.Supplier != nil && inv.Series == Series(inv.Supplier.Ext)
}

func hasPaymentMethod(val any) bool {
	inv, ok := val.(*bill.Invoice)
	return ok && inv != nil && inv.Payment != nil &&
		(len(inv.Payment.Advances) > 0 || inv.Payment.Instructions != nil)
}

func supplierNotRegisteredForVAT(val any) bool {
	inv, ok := val.(*bill.Invoice)
	return ok && inv != nil && notRegisteredForVAT(inv.Supplier)
}

// totalsChargeNoVAT is true when no VAT rate in the totals has a percentage
// above zero. Exempt and outside-scope amounts are allowed, and totals with
// no VAT charge none.
func totalsChargeNoVAT(val any) bool {
	t, ok := val.(*bill.Totals)
	if !ok || t == nil {
		return false
	}
	vat := t.Taxes.Category(tax.CategoryVAT)
	return vat == nil || !slices.ContainsFunc(vat.Rates, rateChargesVAT)
}

func rateChargesVAT(r *tax.RateTotal) bool {
	return r != nil && r.Percent != nil && !r.Percent.IsZero()
}
