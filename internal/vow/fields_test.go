package vow

import "testing"

// The offer look-up reads these from the mirror; dropping one would blank a
// line on Form 100 without any error.
func TestFieldsCoverOffers(t *testing.T) {
	have := map[string]bool{}
	for _, f := range Fields {
		if have[f] {
			t.Errorf("%s is listed twice", f)
		}
		have[f] = true
	}
	for _, f := range []string{"TaxLegalDescription", "TransactionBrokerCompensation", "DirectionFaces", "LotWidth", "LotDepth", "LotSizeUnits",
		"ListOfficeName", "Inclusions", "Exclusions", "RentalItems", "PostalCode"} {
		if !have[f] {
			t.Errorf("Fields is missing %s", f)
		}
	}
}
