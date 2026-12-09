package racun

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invopop/gobl"
	"github.com/invopop/gobl/bill"
	"github.com/invopop/gobl/cal"
	"github.com/invopop/gobl/cbc"
	"github.com/invopop/gobl/currency"
	"github.com/invopop/gobl/num"
	"github.com/invopop/gobl/org"
	"github.com/invopop/gobl/pay"
	"github.com/invopop/gobl/regimes/hr"
	"github.com/invopop/gobl/rules"
	"github.com/invopop/gobl/tax"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/invopop/gobl.hr.fiskal/addon/fiskal"
)

var (
	update      = flag.Bool("update", false, "write the expected invoices in testdata/out")
	validateXSD = flag.Bool("xsd", false, "validate the expected and the signed requests against the schema with xmllint in Docker")
)

const (
	examplesDir = "testdata/examples"
	outDir      = "testdata/out"
	// fiveEuros is an amount several examples share.
	fiveEuros = "5.00"
)

// testKey is a fixed RSA key, used only by tests, so that the ZKI of an
// example does not change between runs.
func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	data, err := os.ReadFile("testdata/test-key.pem")
	require.NoError(t, err)
	block, _ := pem.Decode(data)
	require.NotNil(t, block)
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	require.NoError(t, err)
	return key
}

// loadExample reads and calculates the example invoice in name.
func loadExample(t *testing.T, name string) *gobl.Envelope {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(examplesDir, name))
	require.NoError(t, err)
	inv := new(bill.Invoice)
	require.NoError(t, json.Unmarshal(data, inv))
	env, err := gobl.Envelop(inv)
	require.NoError(t, err)
	return env
}

// requestFor wraps an invoice in a request with a fixed header.
func requestFor(r *Invoice) *InvoiceRequest {
	return &InvoiceRequest{
		ID: InvoiceRequestID,
		Header: &Header{
			MessageID: "00000000-0000-4000-8000-000000000000",
			SentAt:    r.IssuedAt,
		},
		Invoice: r,
	}
}

func examples(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(examplesDir, "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, names)
	for i, n := range names {
		names[i] = filepath.Base(n)
	}
	return names
}

func outName(example string) string {
	return filepath.Join(outDir, strings.TrimSuffix(example, ".json")+".xml")
}

// TestExamples converts each example invoice and compares the request with
// the one in testdata/out. Run with -update to write them again.
func TestExamples(t *testing.T) {
	key := testKey(t)
	for _, name := range examples(t) {
		t.Run(name, func(t *testing.T) {
			r, err := NewInvoice(loadExample(t, name), key)
			require.NoError(t, err)
			data, err := xml.MarshalIndent(requestFor(r), "", "\t")
			require.NoError(t, err)
			data = append(data, '\n')
			if *update {
				require.NoError(t, os.MkdirAll(outDir, 0o755))
				require.NoError(t, os.WriteFile(outName(name), data, 0o644)) //nolint:gosec
				return
			}
			want, err := os.ReadFile(outName(name))
			require.NoError(t, err, "run with -update to write it")
			assert.Equal(t, string(want), string(data))
		})
	}
}

func TestExampleValues(t *testing.T) {
	key := testKey(t)
	t.Run("prices with VAT included, paid in cash", func(t *testing.T) {
		r, err := NewInvoice(loadExample(t, "cash-prices-include-vat.json"), key)
		require.NoError(t, err)
		assert.Equal(t, invopopOIB, r.IssuerOIB)
		assert.True(t, r.InVATSystem)
		assert.Equal(t, "06.11.2026T13:58:10", r.IssuedAt)
		assert.Equal(t, SequencePremises, r.SequenceScope)
		assert.Equal(t, &Number{Sequential: "1001", Premises: "SHOP1", Device: "1"}, r.Number)
		assert.Equal(t, []*Tax{
			{Rate: "25.00", Base: "4.00", Amount: "1.00"},
			{Rate: "13.00", Base: fiveEuros, Amount: "0.65"},
		}, r.VAT)
		assert.Equal(t, "10.65", r.Total)
		assert.Equal(t, PaymentCash, r.PaymentMethod)
		assert.Equal(t, invopopOIB, r.OperatorOIB)
		assert.Len(t, r.ZKI, 32)
		assert.Empty(t, r.BuyerOIB)
	})
	t.Run("an exempt line, paid by card and in cash", func(t *testing.T) {
		r, err := NewInvoice(loadExample(t, "exempt-card-and-cash.json"), key)
		require.NoError(t, err)
		assert.Equal(t, []*Tax{{Rate: "25.00", Base: "10.00", Amount: "2.50"}}, r.VAT)
		assert.Equal(t, "20.00", r.VATExemptAmount)
		assert.Equal(t, "32.50", r.Total)
		assert.Equal(t, PaymentOther, r.PaymentMethod)
	})
	t.Run("a Croatian business buyer, paid by card", func(t *testing.T) {
		r, err := NewInvoice(loadExample(t, "business-buyer-card.json"), key)
		require.NoError(t, err)
		assert.Equal(t, []*Tax{{Rate: "5.00", Base: "100.00", Amount: fiveEuros}}, r.VAT)
		assert.Equal(t, "105.00", r.Total)
		assert.Equal(t, PaymentCard, r.PaymentMethod)
		assert.Equal(t, "12345678903", r.BuyerOIB)
	})
}

// withCharges is the cash-prices-include-vat example with document-level
// charges and discounts added, calculated again.
func withCharges(t *testing.T, charges []*bill.Charge, discounts []*bill.Discount) *bill.Invoice {
	t.Helper()
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	inv.Charges = charges
	inv.Discounts = discounts
	require.NoError(t, inv.Calculate())
	return inv
}

func TestChargesAndDiscountsWithVAT(t *testing.T) {
	key := testKey(t)
	general := tax.Set{{Category: tax.CategoryVAT, Rate: tax.RateGeneral}}
	t.Run("a charge", func(t *testing.T) {
		inv := withCharges(t, []*bill.Charge{{Amount: num.MakeAmount(100, 2), Reason: "Service", Taxes: general}}, nil)
		r, err := FromInvoice(inv, key)
		require.NoError(t, err)
		assert.Equal(t, []*Tax{
			{Rate: "25.00", Base: "4.80", Amount: "1.20"},
			{Rate: "13.00", Base: fiveEuros, Amount: "0.65"},
		}, r.VAT)
		assert.Equal(t, "11.65", r.Total)
	})
	t.Run("a discount", func(t *testing.T) {
		inv := withCharges(t, nil, []*bill.Discount{{Amount: num.MakeAmount(100, 2), Reason: "Promo", Taxes: general}})
		r, err := FromInvoice(inv, key)
		require.NoError(t, err)
		assert.Equal(t, []*Tax{
			{Rate: "25.00", Base: "3.20", Amount: "0.80"},
			{Rate: "13.00", Base: fiveEuros, Amount: "0.65"},
		}, r.VAT)
		assert.Equal(t, "9.65", r.Total)
	})
}

func TestZKIMatchesInvoice(t *testing.T) {
	key := testKey(t)
	r, err := NewInvoice(loadExample(t, "cash-prices-include-vat.json"), key)
	require.NoError(t, err)
	zki, err := ZKI(key, &ZKIInput{
		IssuerOIB: invopopOIB,
		IssuedAt:  cal.MakeDateTime(2026, 11, 6, 13, 58, 10),
		Number:    r.Number,
		Total:     "10.65",
	})
	require.NoError(t, err)
	assert.Equal(t, zki, r.ZKI)
}

// The issue time is copied as it is, never converted: 02:30 on 29 March
// 2026 does not exist in Croatia, since clocks go from 02:00 to 03:00, and
// a time.Time in Europe/Zagreb would move it to 03:30.
func TestIssueTimeInClockChange(t *testing.T) {
	key := testKey(t)
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	inv.IssueDate = cal.MakeDate(2026, 3, 29)
	inv.IssueTime = cal.NewTime(2, 30, 0)
	r, err := FromInvoice(inv, key)
	require.NoError(t, err)
	assert.Equal(t, "29.03.2026T02:30:00", r.IssuedAt)
	zki, err := ZKI(key, &ZKIInput{
		IssuerOIB: invopopOIB,
		IssuedAt:  cal.MakeDateTime(2026, 3, 29, 2, 30, 0),
		Number:    r.Number,
		Total:     r.Total,
	})
	require.NoError(t, err)
	assert.Equal(t, zki, r.ZKI)
}

// An invoice issued at midnight is valid and converts: 00:00:00 is the zero
// value of cal.Time, but not a missing time.
func TestIssueTimeAtMidnight(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	inv.IssueTime = cal.NewTime(0, 0, 0)
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Equal(t, "T00:00:00", r.IssuedAt[len(r.IssuedAt)-9:])
}

// The exempt total keeps its cents.
func TestExemptCents(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	for _, l := range inv.Lines {
		l.Taxes = tax.Set{{Category: tax.CategoryVAT, Key: tax.KeyExempt}}
	}
	require.NoError(t, inv.Calculate())
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Empty(t, r.VAT)
	assert.Equal(t, "10.65", r.VATExemptAmount)
	assert.Equal(t, "10.65", r.Total)
}

func TestAddonExtensions(t *testing.T) {
	key := testKey(t)
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	inv.Supplier.Ext = inv.Supplier.Ext.Set(fiskal.ExtKeySequenceScope, fiskal.SequenceDevice)
	notRegistered(inv)
	r, err := FromInvoice(inv, key)
	require.NoError(t, err)
	assert.Equal(t, SequenceDevice, r.SequenceScope)
	assert.False(t, r.InVATSystem)
	assert.False(t, r.LateDelivery, "a new invoice is not late")
}

// A small taxpayer is exempt from VAT (Art. 90(1) of the VAT Act), so its
// sales are reported as the exempt amount, with no VAT breakdown. The amount
// has cents, which the exempt total once rounded away.
func TestSmallTaxpayer(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	notRegistered(inv)
	inv.Tax.PricesInclude = ""
	for _, l := range inv.Lines {
		l.Taxes = tax.Set{{Category: tax.CategoryVAT, Key: tax.KeyExempt}}
	}
	require.NoError(t, inv.Calculate())
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.False(t, r.InVATSystem)
	assert.Empty(t, r.VAT)
	assert.Empty(t, r.VATExemptAmount)
	assert.Empty(t, r.NotSubjectAmount)
	assert.Equal(t, "10.65", r.Total)
}

// A small taxpayer's invoice has only its total, whichever VAT key its
// lines use: CIS gets no breakdown from an issuer not registered for VAT.
func TestSmallTaxpayerSendsOnlyTheTotal(t *testing.T) {
	for _, key := range []cbc.Key{tax.KeyExempt, tax.KeyOutsideScope, tax.KeyZero} {
		t.Run(key.String(), func(t *testing.T) {
			inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
			notRegistered(inv)
			inv.Tax.PricesInclude = ""
			for _, l := range inv.Lines {
				l.Taxes = tax.Set{{Category: tax.CategoryVAT, Key: key}}
			}
			require.NoError(t, inv.Calculate())
			require.NoError(t, rules.Validate(inv))
			r, err := FromInvoice(inv, testKey(t))
			require.NoError(t, err)
			assert.Empty(t, r.VAT)
			assert.Empty(t, r.VATExemptAmount)
			assert.Empty(t, r.NotSubjectAmount)
			assert.Equal(t, "10.65", r.Total)
		})
	}
}

// An exempt line and an outside-scope line are reported apart, each with
// its cents.
func TestExemptAndOutsideScope(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	inv.Lines[0].Taxes = tax.Set{{Category: tax.CategoryVAT, Key: tax.KeyExempt}}
	inv.Lines[1].Taxes = tax.Set{{Category: tax.CategoryVAT, Key: tax.KeyOutsideScope}}
	require.NoError(t, inv.Calculate())
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Empty(t, r.VAT)
	assert.Equal(t, "5.00", r.VATExemptAmount)
	assert.Equal(t, "5.65", r.NotSubjectAmount)
	assert.Equal(t, "10.65", r.Total)
}

// ppCharge is the consumption tax as a charge on the whole invoice: rate
// percent on base, the amount without VAT of the drinks it taxes.
func ppCharge(base string, percent num.Percentage) *bill.Charge {
	b, err := num.AmountFromString(base)
	if err != nil {
		panic(err)
	}
	return &bill.Charge{
		Reason:  "Porez na potrošnju",
		Base:    &b,
		Percent: &percent,
		Ext:     tax.ExtensionsOf(cbc.CodeMap{fiskal.ExtKeyTaxCategory: fiskal.TaxLabelPP}),
	}
}

// drinksWithPPCharge makes the invoice two drinks with VAT, as a bar
// receipt: 2 × 4.00 on the menu, which includes VAT and a 3 % PP, so a net
// price of 4.00 / 1.28, and PP as a charge on their net amount.
func drinksWithPPCharge(inv *bill.Invoice, vat *tax.Combo) {
	inv.Tax.PricesInclude = ""
	inv.Lines = []*bill.Line{{
		Quantity: num.MakeAmount(2, 0),
		Item:     &org.Item{Name: "Pelinkovac 0,03 l", Price: num.NewAmount(3125, 3)},
		Taxes:    tax.Set{vat},
	}}
	inv.Charges = []*bill.Charge{ppCharge("6.25", num.MakePercentage(3, 2))}
}

// The consumption tax charge goes to Pnp, apart from VAT, and the total
// holds both taxes, as on a real receipt of a Trogir bar (Feb 2025): CIS
// checks that the total is the VAT bases, VAT and PP (check v166).
func TestConsumptionTaxCharge(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	drinksWithPPCharge(inv, &tax.Combo{Category: tax.CategoryVAT, Rate: tax.RateGeneral})
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Equal(t, []*Tax{{Rate: "25.00", Base: "6.25", Amount: "1.56"}}, r.VAT)
	assert.Equal(t, []*Tax{{Rate: "3.00", Base: "6.25", Amount: "0.19"}}, r.ConsumptionTax)
	assert.Empty(t, r.Fees)
	assert.Empty(t, r.VATExemptAmount)
	assert.Empty(t, r.NotSubjectAmount)
	assert.Equal(t, "8.00", r.Total)
}

// Each rate is its own Pnp entry, next to a fee, which stays a fee.
func TestConsumptionTaxChargesAtTwoRates(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	drinksWithPPCharge(inv, &tax.Combo{Category: tax.CategoryVAT, Rate: tax.RateGeneral})
	inv.Charges = []*bill.Charge{
		ppCharge("4.00", num.MakePercentage(3, 2)),
		{Amount: num.MakeAmount(20, 2), Reason: "Povratna naknada"},
		ppCharge("2.00", num.MakePercentage(15, 3)),
	}
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Equal(t, []*Tax{
		{Rate: "3.00", Base: "4.00", Amount: "0.12"},
		{Rate: "1.50", Base: "2.00", Amount: "0.03"},
	}, r.ConsumptionTax)
	assert.Equal(t, []*Fee{{Name: "Povratna naknada", Amount: "0.20"}}, r.Fees)
	assert.Equal(t, []*Tax{{Rate: "25.00", Base: "6.25", Amount: "1.56"}}, r.VAT)
	assert.Equal(t, "8.16", r.Total) // 6.25 + 1.5625 + 0.12 + 0.03 + 0.20
}

// An issuer not registered for VAT pays the consumption tax too, so CIS
// gets the PP charge without the VAT breakdown, as with the PP tax.
func TestSmallTaxpayerConsumptionTaxCharge(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	notRegistered(inv)
	drinksWithPPCharge(inv, &tax.Combo{Category: tax.CategoryVAT, Key: tax.KeyExempt})
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.False(t, r.InVATSystem)
	assert.Empty(t, r.VAT)
	assert.Empty(t, r.VATExemptAmount)
	assert.Empty(t, r.Fees)
	assert.Equal(t, []*Tax{{Rate: "3.00", Base: "6.25", Amount: "0.19"}}, r.ConsumptionTax)
	assert.Equal(t, "6.44", r.Total)
}

// An invoice in another currency sends its PP charge in euros too: its
// base as well as its amount.
func TestConsumptionTaxChargeInAnotherCurrency(t *testing.T) {
	inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
	drinksWithPPCharge(inv, &tax.Combo{Category: tax.CategoryVAT, Rate: tax.RateGeneral})
	inv.Currency = "USD"
	inv.ExchangeRates = []*currency.ExchangeRate{{From: "USD", To: "EUR", Amount: num.MakeAmount(8, 1)}}
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	// USD 6.25 at 0.8 is EUR 5.00: 1.25 VAT and 0.15 PP.
	assert.Equal(t, []*Tax{{Rate: "25.00", Base: "5.00", Amount: "1.25"}}, r.VAT)
	assert.Equal(t, []*Tax{{Rate: "3.00", Base: "5.00", Amount: "0.15"}}, r.ConsumptionTax)
	assert.Equal(t, "6.40", r.Total)
	assert.Equal(t, "6.25", inv.Charges[0].Base.String(), "the caller's invoice keeps its currency")
	assert.Equal(t, "8.00", inv.Totals.Payable.String(), "the caller's invoice keeps its totals")
}

// A charge without taxes, such as a bottle deposit, is a fee (Naknada): it
// adds to the total, and to no tax breakdown.
func TestFees(t *testing.T) {
	deposit := &bill.Charge{Amount: num.MakeAmount(20, 2), Reason: "Povratna naknada"}
	t.Run("registered for VAT", func(t *testing.T) {
		inv := withCharges(t, []*bill.Charge{deposit}, nil)
		r, err := FromInvoice(inv, testKey(t))
		require.NoError(t, err)
		assert.Equal(t, []*Fee{{Name: "Povratna naknada", Amount: "0.20"}}, r.Fees)
		assert.Equal(t, []*Tax{
			{Rate: "25.00", Base: "4.00", Amount: "1.00"},
			{Rate: "13.00", Base: fiveEuros, Amount: "0.65"},
		}, r.VAT)
		assert.Equal(t, "10.85", r.Total)
	})
	t.Run("not registered for VAT", func(t *testing.T) {
		inv := loadExample(t, "cash-prices-include-vat.json").Extract().(*bill.Invoice)
		notRegistered(inv)
		inv.Tax.PricesInclude = ""
		for _, l := range inv.Lines {
			l.Taxes = tax.Set{{Category: tax.CategoryVAT, Key: tax.KeyExempt}}
		}
		inv.Charges = []*bill.Charge{deposit}
		require.NoError(t, inv.Calculate())
		require.NoError(t, rules.Validate(inv))
		r, err := FromInvoice(inv, testKey(t))
		require.NoError(t, err)
		assert.Empty(t, r.VAT)
		assert.Equal(t, []*Fee{{Name: "Povratna naknada", Amount: "0.20"}}, r.Fees)
		assert.Equal(t, "10.85", r.Total)
	})
	t.Run("an informative charge is not sent", func(t *testing.T) {
		inv := withCharges(t, []*bill.Charge{{Amount: num.MakeAmount(20, 2), Reason: "Info", Informative: true}}, nil)
		r, err := FromInvoice(inv, testKey(t))
		require.NoError(t, err)
		assert.Empty(t, r.Fees)
		assert.Equal(t, "10.65", r.Total)
	})
}

// TestAnotherCurrency checks that an invoice in another currency is sent to
// CIS in euros, converted with its exchange rate, and that the caller's
// invoice keeps its currency.
func TestAnotherCurrency(t *testing.T) {
	inv := loadExample(t, "business-buyer-card.json").Extract().(*bill.Invoice)
	inv.Currency = "USD"
	inv.ExchangeRates = []*currency.ExchangeRate{{From: "USD", To: "EUR", Amount: num.MakeAmount(875, 3)}}
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))

	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	// USD 100.00 at 0.875 is EUR 87.50; 5 % VAT on it is EUR 4.38.
	assert.Equal(t, []*Tax{{Rate: "5.00", Base: "87.50", Amount: "4.38"}}, r.VAT)
	assert.Equal(t, "91.88", r.Total)
	assert.Equal(t, currency.Code("USD"), inv.Currency)
	assert.Equal(t, "105.00", inv.Totals.Payable.String())
}

// A discount given as a percent of a base of its own is converted to euros
// with its base, which GOBL's ConvertInto leaves in the invoice's currency.
func TestDiscountBaseInAnotherCurrency(t *testing.T) {
	inv := loadExample(t, "business-buyer-card.json").Extract().(*bill.Invoice)
	inv.Currency = "USD"
	inv.ExchangeRates = []*currency.ExchangeRate{{From: "USD", To: "EUR", Amount: num.MakeAmount(8, 1)}}
	inv.Discounts = []*bill.Discount{{
		Reason:  "Promo",
		Base:    num.NewAmount(5000, 2),
		Percent: num.NewPercentage(10, 2),
		Taxes:   inv.Lines[0].Taxes,
	}}
	require.NoError(t, inv.Calculate())
	require.NoError(t, rules.Validate(inv))
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	// USD 100.00 - 10 % of USD 50.00 is USD 95.00, EUR 76.00.
	assert.Equal(t, []*Tax{{Rate: "5.00", Base: "76.00", Amount: "3.80"}}, r.VAT)
	assert.Equal(t, "79.80", r.Total)
}

func TestBuyerOIBNotWithTransfer(t *testing.T) {
	inv := loadExample(t, "business-buyer-card.json").Extract().(*bill.Invoice)
	inv.Payment.Instructions.Key = pay.MeansKeyCreditTransfer
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Equal(t, PaymentTransfer, r.PaymentMethod)
	assert.Empty(t, r.BuyerOIB)
}

// TestErrors covers what the conversion refuses: an input that breaks its
// contract in a way the addon rules can't see, and a technical failure.
// The addon rules check the invoice's content, in addon/fiskal.
func TestErrors(t *testing.T) {
	key := testKey(t)
	tests := []struct {
		name string
		inv  func(*bill.Invoice)
		err  error
		msg  string
	}{
		{name: "no code", inv: func(i *bill.Invoice) { i.Code = "" }, err: ErrMissing, msg: "invoice code"},
		{name: "no addon", inv: func(i *bill.Invoice) { i.Addons = tax.Addons{} }, err: ErrMissing, msg: "hr-fiskal-b2c-v1"},
		{name: "another currency without an exchange rate", inv: func(i *bill.Invoice) { i.Currency = "USD" }, err: ErrInvalid, msg: "CIS receives euros"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := loadExample(t, "cash-prices-include-vat.json")
			inv := env.Extract().(*bill.Invoice)
			tt.inv(inv)
			_, err := FromInvoice(inv, key)
			require.ErrorIs(t, err, tt.err)
			assert.ErrorContains(t, err, tt.msg)
		})
	}

	t.Run("not an invoice", func(t *testing.T) {
		_, err := NewInvoice(nil, key)
		assert.ErrorIs(t, err, ErrNotInvoice)
	})
}

func TestPaymentMethod(t *testing.T) {
	advances := func(keys ...cbc.Key) *bill.PaymentDetails {
		p := new(bill.PaymentDetails)
		for _, k := range keys {
			p.Advances = append(p.Advances, &pay.Record{Key: k})
		}
		return p
	}
	tests := []struct {
		name string
		p    *bill.PaymentDetails
		want PaymentMethod
	}{
		{"no payment", nil, PaymentOther},
		{"cash", advances("cash"), PaymentCash},
		{"card", advances("card"), PaymentCard},
		{"debit card", advances("card+debit"), PaymentCard},
		{"two card payments", advances("card", "card"), PaymentCard},
		{"credit transfer", advances("credit-transfer+sepa"), PaymentTransfer},
		{"direct debit", advances("direct-debit"), PaymentTransfer},
		{"online", advances("online"), PaymentOther},
		{"card and cash", advances("card", "cash"), PaymentOther},
		{"card instructions", &bill.PaymentDetails{Instructions: &pay.Instructions{Key: "card"}}, PaymentCard},
		{"advances win over instructions", &bill.PaymentDetails{
			Instructions: &pay.Instructions{Key: "credit-transfer"},
			Advances:     []*pay.Record{{Key: "cash"}},
		}, PaymentCash},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, paymentMethod(tt.p))
		})
	}
}

// TestExamplesAgainstSchema checks the requests of the examples, and of
// their stornos, against FiskalizacijaSchema.xsd. It needs Docker and runs
// with -xsd only.
func TestExamplesAgainstSchema(t *testing.T) {
	if !*validateXSD {
		t.Skip("run with -xsd to validate against the schema (needs Docker)")
	}
	key := testKey(t)
	docs := make(map[string][]byte)
	for _, name := range examples(t) {
		r, err := NewInvoice(loadExample(t, name), key)
		require.NoError(t, err)
		docs[name], err = xml.Marshal(requestFor(r))
		require.NoError(t, err)
		s, err := FromInvoice(storno(t, name), key)
		require.NoError(t, err)
		docs["credit-note-"+name], err = xml.Marshal(requestFor(s))
		require.NoError(t, err)
	}
	checkSchema(t, docs)
}

// checkSchema checks each document with xmllint, run in Docker, against
// FiskalizacijaSchema.xsd.
func checkSchema(t *testing.T, docs map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"FiskalizacijaSchema.xsd", "xmldsig-core-schema.xsd"} {
		data, err := os.ReadFile(filepath.Join("testdata", "schema", name))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o644)) //nolint:gosec
	}
	var files []string
	for name, doc := range docs {
		file := strings.TrimSuffix(name, ".json") + ".xml"
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), doc, 0o644)) //nolint:gosec
		files = append(files, "/w/"+file)
	}
	script := "apk add -q libxml2-utils && xmllint --noout --nonet --schema /w/FiskalizacijaSchema.xsd " + strings.Join(files, " ")
	out, err := exec.Command("docker", "run", "--rm", "-v", dir+":/w:ro", "alpine:3.20", "sh", "-c", script).CombinedOutput() //nolint:gosec
	t.Logf("xmllint:\n%s", out)
	require.NoError(t, err)
}

// notRegistered makes the supplier one not registered for VAT. Its tax ID
// keeps its OIB.
func notRegistered(inv *bill.Invoice) {
	inv.Supplier.Ext = inv.Supplier.Ext.Set(fiskal.ExtKeyVATStatus, fiskal.VATStatusNotRegistered)
}

// A Croatian business buyer not registered for VAT gives its OIB in its tax
// ID, as one registered for VAT does.
func TestBuyerOIBNotRegisteredForVAT(t *testing.T) {
	inv := loadExample(t, "business-buyer-card.json").Extract().(*bill.Invoice)
	inv.Customer.TaxID = &tax.Identity{Country: "HR", Code: "12345678903"}
	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Equal(t, "12345678903", r.BuyerOIB)
}

// A private person has no tax ID, so its OIB identity is not sent: CIS takes
// the buyer's OIB only for a B2B invoice.
func TestPrivateBuyerOIB(t *testing.T) {
	env := loadExample(t, "cash-prices-include-vat.json")
	inv := env.Extract().(*bill.Invoice)
	inv.Customer = &org.Party{
		Name:       "Ivana Horvat",
		Identities: []*org.Identity{{Type: hr.IdentityTypeOIB, Code: "12345678903"}},
	}
	require.NoError(t, env.Calculate())
	require.NoError(t, env.Validate())

	r, err := FromInvoice(inv, testKey(t))
	require.NoError(t, err)
	assert.Empty(t, r.BuyerOIB)
}
