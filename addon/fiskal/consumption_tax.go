package fiskal

import (
	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/num"
)

// The consumption tax (porez na potrošnju, PP) is a local tax on drinks
// served in catering, at a rate up to 3 % that each municipality sets
// (Local Taxes Act, NN 115/16, Arts. 22 to 24). Its base is the price
// without VAT (Art. 23(2)), and it is not part of the VAT base, so a menu
// price that includes both is the net price × (1 + VAT + PP).
//
// The invoice carries PP as a charge on the whole invoice, with no taxes,
// labelled PP in ExtKeyTaxCategory: the shape hr-eracun-v1 uses. The charge
// gives the municipality's rate as its percent and the drinks' amount
// without VAT as its base, and GOBL works out its amount. The hr regime has
// no PP tax category (removed in gobl v0.513.0), so an invoice can't carry
// PP twice.

// maxPPPercent is the highest consumption tax rate: a municipality sets its
// rate up to 3 % (Local Taxes Act, Art. 24), and CIS refuses a higher one
// (error 184, spec v2.7, p. 22).
var maxPPPercent = num.MakePercentage(3, 2)

// IsConsumptionTax reports whether a charge is the consumption tax (PP,
// Pnp): a charge labelled PP in ExtKeyTaxCategory. The addon rules give it
// no taxes, a percent and a base.
func IsConsumptionTax(c *bill.Charge) bool {
	return c != nil && c.Ext.Get(ExtKeyTaxCategory) == TaxLabelPP
}

func chargeIsConsumptionTax(val any) bool {
	c, ok := val.(*bill.Charge)
	return ok && IsConsumptionTax(c)
}

func ppPercentAllowed(val any) bool {
	p, ok := val.(*num.Percentage)
	return ok && p != nil && !p.IsNegative() && p.Compare(maxPPPercent) <= 0
}

// ppBasePositive is true for a base above zero. A negative base would
// lower the total of a standard invoice, and the CIS schema takes a negative
// Pnp without an error, so the Tax Administration would record it. A zero
// base adds an empty Pnp entry. A storno, a credit note, gives its base as
// positive too, and racun sends it negative.
func ppBasePositive(val any) bool {
	b, ok := val.(*num.Amount)
	return ok && b != nil && b.IsPositive()
}

// chargesHaveOnePPPerRate is true when no two consumption tax charges have
// the same percent.
func chargesHaveOnePPPerRate(val any) bool {
	cs, ok := val.([]*bill.Charge)
	if !ok {
		return false
	}
	var seen []num.Percentage
	for _, c := range cs {
		if !IsConsumptionTax(c) || c.Percent == nil {
			continue
		}
		for _, p := range seen {
			if p.Equals(*c.Percent) {
				return false
			}
		}
		seen = append(seen, *c.Percent)
	}
	return true
}
