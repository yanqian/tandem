package core

import (
	"errors"
	"strings"
	"unicode"
)

const planGuidance = ` Before answering, check every input and expected result against the public contract. For HTTP, distinguish form encoding from malformed input: escape literal spaces and reserved characters in valid query parameters, and send deliberately malformed queries only when that is the behavior under test. Compute the exact expected payload, including ordering, from the contract data. For independent examples prefer one direct assertion helper call per line inside t.Run, with t.Helper() in helpers, a literal query string, and explicit expected values. Keep every required case.`

const componentReview = reviewRequirements + ` Give a concise reason. Report the decisions separately. The runner computes the result. Keep a missing mandatory regression distinct from a request for additional optional coverage. Check every actual obligation. Use INCONCLUSIVE for unresolved probe errors or gaps in evidence. Supply a supplement only when there is a gap and no rejection. If required_check_failed is true, an unresolved failure still blocks acceptance.` + findingInstructions

const amendmentReview = ` Independently audit amendment against the public contract. Check the original failure and both explanations. In probe_revision.evidence cite the exact TestTandemProbe/ID of the corrected criterion and explain the correct input and expected values, how the original assertion was invalid, and whether the new assertion completely preserves the intended case and coverage. Require a full execution of the revised private suite and verify the corrected assertion with actual evidence. Use probe_revision.decision PASS only if this correction is conclusively justified without tailoring expectations to the candidate. Otherwise use INCONCLUSIVE. Keep checking the entire candidate for defects.`

type revisionReview struct {
	Decision string `json:"decision"`
	Evidence string `json:"evidence"`
}

// A model supplies only the parts. Historical reviews also carry an explicit
// verdict which must match the same aggregation when replayed.
func (j judgment) aggregate() string {
	parts := []string{j.Code, j.Tests}
	for _, a := range j.Criteria {
		parts = append(parts, a.Decision)
	}
	if j.Revision != nil {
		parts = append(parts, j.Revision.Decision)
	}
	if j.ImportReview != nil {
		parts = append(parts, j.ImportReview.Decision)
	}
	for _, review := range []*revisionReview{j.FixtureReview, j.DiagnosticReview} {
		if review != nil {
			parts = append(parts, review.Decision)
		}
	}
	result := "PASS"
	for _, d := range parts {
		switch d {
		case "REJECT":
			return "REJECT"
		case "PASS":
		default:
			result = "INCONCLUSIVE"
		}
	}
	return result
}

func decodeReview(raw []byte, c Contract, s snapshot) (judgment, error) {
	var x judgment
	if err := exact(raw, &x); err != nil {
		return judgment{}, err
	}
	for _, review := range []*revisionReview{x.FixtureReview, x.DiagnosticReview} {
		if review != nil && (!s.usesSelfReview() || review.Decision != "PASS" && review.Decision != "INCONCLUSIVE" || strings.TrimSpace(review.Evidence) == "") {
			return judgment{}, errors.New("invalid self-host review")
		}
	}
	if v := x.ImportReview; v != nil {
		const file = "tandem_probe_test.go"
		if s.PreflightVersion != 1 || s.ReviewVersion != 1 || (v.Decision != "PASS" && v.Decision != "INCONCLUSIVE") || !strings.Contains(v.Evidence, file) || strings.IndexFunc(strings.ReplaceAll(v.Evidence, file, ""), unicode.IsLetter) < 0 {
			return judgment{}, errors.New("invalid import review")
		}
	}
	switch s.ReviewVersion {
	case 0:
		if x.Revision != nil {
			return judgment{}, errors.New("unexpected probe revision")
		}
	case 1:
		if x.Verdict != "" || s.RepairVersion != 1 {
			return judgment{}, errors.New("unexpected overall verdict or review protocol")
		}
		x.Verdict = x.aggregate()
	default:
		return judgment{}, errors.New("unknown review protocol")
	}
	if err := x.validate(c); err != nil {
		return judgment{}, err
	}
	if s.RepairVersion == 1 {
		if x.Finding == nil {
			return judgment{}, errors.New("missing finding field")
		}
		if (x.Verdict != "REJECT" || x.Finding.Kind == "none") && *x.Finding != (finding{Kind: "none"}) {
			return judgment{}, errors.New("unexpected repair target")
		}
	} else if x.Finding != nil {
		return judgment{}, errors.New("unexpected finding")
	}
	return x, nil
}

func validateRevision(j judgment, criterion string) error {
	if criterion == "" && j.Revision == nil {
		return nil
	}
	if criterion == "" || j.Revision == nil || !cites(j.Revision.Evidence, criterion) || strings.TrimSpace(j.Revision.Evidence) == "" {
		return errors.New("missing or unexpected probe revision evidence")
	}
	return nil
}
