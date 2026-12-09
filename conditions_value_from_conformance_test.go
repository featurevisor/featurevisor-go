package featurevisor

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
)

// valueFromDiagnostics are the condition_unsupported diagnostics a step of a
// case expects, compared by code, level and the details each lists.
type valueFromDiagnostics []struct {
	Code    string                 `json:"code"`
	Level   LogLevel               `json:"level"`
	Details map[string]interface{} `json:"details"`
}

// TestConditionsValueFromConformance runs conformance/conditions-value-from.json:
// comparisons whose other side is read through valueFrom, and conditions this
// SDK does not know failing closed, and comparisons written wrongly not matching
// without failing the evaluation. Each case builds an instance from its
// datafile and evaluates the flag or global variable named subject twice. A
// case in the update group then applies each of its updates with SetDatafile,
// merging or replacing, and evaluates twice again, comparing what that update
// reported since it began, its loading included.
func TestConditionsValueFromConformance(t *testing.T) {
	data, err := os.ReadFile("conformance/conditions-value-from.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version int `json:"version"`
		Cases   []struct {
			Name        string                 `json:"name"`
			Group       string                 `json:"group"`
			Type        string                 `json:"type"`
			Datafile    json.RawMessage        `json:"datafile"`
			Context     Context                `json:"context"`
			Expected    map[string]interface{} `json:"expected"`
			Diagnostics valueFromDiagnostics   `json:"diagnostics"`
			Tolerated   []string               `json:"tolerated"`
			Updates     []struct {
				Datafile    json.RawMessage        `json:"datafile"`
				Replace     bool                   `json:"replace"`
				Expected    map[string]interface{} `json:"expected"`
				Diagnostics valueFromDiagnostics   `json:"diagnostics"`
			} `json:"updates"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 3 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture version %d with %d cases", fixture.Version, len(fixture.Cases))
	}
	groups := map[string]int{}
	for _, testCase := range fixture.Cases {
		groups[testCase.Group]++
		t.Run(testCase.Name, func(t *testing.T) {
			level := LogLevelWarn
			diagnostics := []FeaturevisorDiagnostic{}
			f := CreateFeaturevisor(FeaturevisorOptions{
				Datafile: string(testCase.Datafile),
				LogLevel: &level,
				OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
					diagnostics = append(diagnostics, diagnostic)
				},
			})
			defer f.Close()
			tolerated := map[string]bool{}
			for _, code := range testCase.Tolerated {
				tolerated[code] = true
			}
			check := func(step string, expected map[string]interface{}, wanted valueFromDiagnostics) {
				t.Helper()
				for attempt := 0; attempt < 2; attempt++ {
					var evaluation Evaluation
					switch testCase.Type {
					case "flag":
						evaluation = f.EvaluateFlag("subject", testCase.Context)
					case "variable":
						evaluation = f.EvaluateGlobalVariable("subject", testCase.Context)
					default:
						t.Fatalf("unknown case type %q", testCase.Type)
					}
					for field, value := range expected {
						var actual interface{}
						switch field {
						case "enabled":
							if evaluation.Enabled != nil {
								actual = *evaluation.Enabled
							}
						case "ruleKey":
							if evaluation.RuleKey != nil {
								actual = *evaluation.RuleKey
							}
						case "reason":
							actual = string(evaluation.Reason)
						case "variableValue":
							actual = evaluation.VariableValue
						case "variableOverrideKey":
							if evaluation.VariableOverrideKey != nil {
								actual = *evaluation.VariableOverrideKey
							}
						default:
							t.Fatalf("unknown expected field %q", field)
						}
						if !reflect.DeepEqual(actual, value) {
							t.Fatalf("%s, attempt %d: %s expected %#v, got %#v (%+v)", step, attempt, field, value, actual, evaluation)
						}
					}
				}
				unsupported := []FeaturevisorDiagnostic{}
				for _, diagnostic := range diagnostics {
					if diagnostic.Code == "condition_unsupported" {
						unsupported = append(unsupported, diagnostic)
						continue
					}
					// No other warning or error may appear, except an error where the step expects one,
					// and a warning the case tolerates, since whether to warn is each SDK's choice.
					if diagnostic.Level == LogLevelError && expected["reason"] == "error" {
						continue
					}
					if diagnostic.Level == LogLevelWarn && tolerated[diagnostic.Code] {
						continue
					}
					if diagnostic.Level == LogLevelWarn || diagnostic.Level == LogLevelError || diagnostic.Level == LogLevelFatal {
						t.Fatalf("%s: unexpected %s diagnostic %s: %v", step, diagnostic.Level, diagnostic.Code, diagnostic.Details)
					}
				}
				if len(unsupported) != len(wanted) {
					t.Fatalf("%s: expected %d condition_unsupported diagnostics, got %d: %v", step, len(wanted), len(unsupported), unsupported)
				}
				// The order diagnostics arrive in is not part of the contract, so each expected one
				// is matched with a different diagnostic that has its code, level and details.
				used := make([]bool, len(unsupported))
				for index, expected := range wanted {
					found := false
					for position, actual := range unsupported {
						if used[position] || actual.Code != expected.Code || actual.Level != expected.Level {
							continue
						}
						same := true
						for key, value := range expected.Details {
							if !reflect.DeepEqual(actual.Details[key], value) {
								same = false
								break
							}
						}
						if construct, ok := actual.Details["construct"].(string); !same || !ok || construct == "" {
							continue
						}
						used[position], found = true, true
						break
					}
					if !found {
						t.Fatalf("%s: diagnostic %d (%s at %s, %v) not among %v", step, index, expected.Code, expected.Level, expected.Details, unsupported)
					}
				}
			}
			check("initial", testCase.Expected, testCase.Diagnostics)
			for index, update := range testCase.Updates {
				step := fmt.Sprintf("update %d", index)
				diagnostics = diagnostics[:0]
				if !f.SetDatafile(string(update.Datafile), update.Replace) {
					t.Fatalf("%s: the datafile was not accepted", step)
				}
				check(step, update.Expected, update.Diagnostics)
			}
		})
	}
	expected := map[string]int{"unsupported": 11, "attribute": 46, "variable": 10, "feature": 10, "known": 5, "update": 6, "malformed": 24}
	if !reflect.DeepEqual(groups, expected) {
		t.Fatalf("expected groups %v, ran %v", expected, groups)
	}
}
