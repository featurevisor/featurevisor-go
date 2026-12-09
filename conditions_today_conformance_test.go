package featurevisor

import (
	"encoding/json"
	"os"
	"testing"
)

// TestConditionsTodayConformance runs conformance/conditions-today.json: every
// operator compared with a literal value, with the attribute matching, not
// matching, of another type, missing and null. Comparisons with a literal keep
// these answers, so they run through the condition matcher, as sdk-v3.json's
// conditionCases do.
func TestConditionsTodayConformance(t *testing.T) {
	data, err := os.ReadFile("conformance/conditions-today.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int `json:"version"`
		Cases   []struct {
			Name      string          `json:"name"`
			Condition json.RawMessage `json:"condition"`
			Context   Context         `json:"context"`
			Expected  bool            `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	reader := newInstanceEvaluationDataProvider(instanceEvaluationDataProviderOptions{Datafile: DatafileContent{
		SchemaVersion: "4", Revision: "conditions-today", Segments: map[SegmentKey]Segment{}, Features: map[FeatureKey]Feature{},
	}, diagnosticReporter: newDiagnosticReporter(diagnosticReporterOptions{})})
	for _, item := range fixture.Cases {
		var condition Condition
		if err := json.Unmarshal(item.Condition, &condition); err != nil {
			t.Fatalf("condition %q could not be decoded: %v", item.Name, err)
		}
		if actual := reader.AllConditionsAreMatched(condition, item.Context); actual != item.Expected {
			t.Errorf("condition %q: expected %v, got %v", item.Name, item.Expected, actual)
		}
		// The public matcher, which checks for constructs this SDK does not know first, agrees.
		if actual := AllConditionsAreMatched(condition, item.Context); actual != item.Expected {
			t.Errorf("public matcher, condition %q: expected %v, got %v", item.Name, item.Expected, actual)
		}
	}
	if len(fixture.Cases) != 168 {
		t.Fatalf("expected 168 cases, ran %d", len(fixture.Cases))
	}
}
