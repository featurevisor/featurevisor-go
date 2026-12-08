package featurevisor

import (
	"encoding/json"
	"os"
	"testing"
)

// TestPackageConditionsConformance runs conformance/sdk-package-conditions.json:
// conditions in a package evaluation, as packages answer them.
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
			Module     *struct {
				Context Context `json:"context"`
			} `json:"module"`
			Expected bool `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.sdk-package-conditions" || fixture.SchemaVersion != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	if len(fixture.Cases) != 46 {
		t.Fatalf("expected 46 cases, found %d", len(fixture.Cases))
	}
	for _, testCase := range fixture.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			level := LogLevelFatal
			f := CreateFeaturevisor(FeaturevisorOptions{Datafile: string(fixture.Datafile), Context: fixture.Context, LogLevel: &level})
			if testCase.Module != nil {
				added := testCase.Module.Context
				// A module whose BeforeEvaluation merges this context over every evaluation's.
				f.AddModule(&FeaturevisorModule{Name: "context", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
					merged := Context{}
					for key, value := range options.Context {
						merged[key] = value
					}
					for key, value := range added {
						merged[key] = value
					}
					options.Context = merged
					return options
				}})
			}
			var api FeaturevisorModuleApi
			f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
			readers := map[string]ConditionReader{}
			if testCase.Input != nil {
				input := testCase.Input
				// An absent key reads as nothing, which differs from null.
				readers["input"] = func(path string) (interface{}, bool) {
					found, ok := input[path]
					return found, ok
				}
			}
			// Twice, so a cached answer is the answer, each in a package evaluation as a package makes one.
			for attempt := 0; attempt < 2; attempt++ {
				var matched bool
				api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "subject", Context: testCase.Context}, func(scope PackageEvaluationScope) {
					matched = scope.MatchConditions(testCase.Conditions, readers)
				})
				if matched != testCase.Expected {
					t.Fatalf("expected %v, got %v", testCase.Expected, matched)
				}
			}
		})
	}
}
