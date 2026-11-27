package featurevisor

import (
	"encoding/json"
	"os"
	"testing"
)

// TestPackageConditionsConformance runs conformance/sdk-package-conditions.json:
// MatchConditions with readers, as packages call it.
func TestPackageConditionsConformance(t *testing.T) {
	data, err := os.ReadFile("conformance/sdk-package-conditions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind          string          `json:"kind"`
		SchemaVersion int             `json:"schemaVersion"`
		Datafile      json.RawMessage `json:"datafile"`
		Context       Context         `json:"context"`
		Cases         []struct {
			Name       string                 `json:"name"`
			Conditions interface{}            `json:"conditions"`
			Context    Context                `json:"context"`
			Input      map[string]interface{} `json:"input"`
			Expected   bool                   `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.sdk-package-conditions" || fixture.SchemaVersion != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	for _, testCase := range fixture.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			level := LogLevelFatal
			f := CreateFeaturevisor(FeaturevisorOptions{Datafile: string(fixture.Datafile), Context: fixture.Context, LogLevel: &level})
			var api FeaturevisorModuleApi
			f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
			// Twice, so a cached answer is the answer.
			for attempt := 0; attempt < 2; attempt++ {
				var matched bool
				if testCase.Input != nil {
					input := testCase.Input
					// An absent key reads as nothing, which differs from null.
					readers := MatchConditionsOptions{Readers: map[string]ConditionReader{
						"input": func(path string) (interface{}, bool) {
							found, ok := input[path]
							return found, ok
						},
					}}
					matched = api.MatchConditions(testCase.Conditions, testCase.Context, readers)
				} else {
					matched = api.MatchConditions(testCase.Conditions, testCase.Context)
				}
				if matched != testCase.Expected {
					t.Fatalf("expected %v, got %v", testCase.Expected, matched)
				}
			}
		})
	}
}
