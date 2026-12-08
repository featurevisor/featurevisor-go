package featurevisor

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// TestConditionsValueFromConformance runs conformance/conditions-value-from.json:
// comparisons whose other side is read through valueFrom, and conditions this
// SDK does not know failing closed. Each case builds an instance from its
// datafile and evaluates the flag or global variable named subject twice.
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
			Diagnostics []struct {
				Code    string                 `json:"code"`
				Level   LogLevel               `json:"level"`
				Details map[string]interface{} `json:"details"`
			} `json:"diagnostics"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 || len(fixture.Cases) == 0 {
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
				for field, expected := range testCase.Expected {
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
					if !reflect.DeepEqual(actual, expected) {
						t.Fatalf("attempt %d: %s expected %#v, got %#v (%+v)", attempt, field, expected, actual, evaluation)
					}
				}
			}
			unsupported := []FeaturevisorDiagnostic{}
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == "condition_unsupported" {
					unsupported = append(unsupported, diagnostic)
					continue
				}
				// No other warning or error may appear, except an error where the case expects one.
				if diagnostic.Level == LogLevelError && testCase.Expected["reason"] == "error" {
					continue
				}
				if diagnostic.Level == LogLevelWarn || diagnostic.Level == LogLevelError || diagnostic.Level == LogLevelFatal {
					t.Fatalf("unexpected %s diagnostic %s: %v", diagnostic.Level, diagnostic.Code, diagnostic.Details)
				}
			}
			if len(unsupported) != len(testCase.Diagnostics) {
				t.Fatalf("expected %d condition_unsupported diagnostics, got %d: %v", len(testCase.Diagnostics), len(unsupported), unsupported)
			}
			// The order diagnostics arrive in is not part of the contract, so each expected one
			// is matched with a different diagnostic that has its code, level and details.
			used := make([]bool, len(unsupported))
			for index, expected := range testCase.Diagnostics {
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
					t.Fatalf("diagnostic %d (%s at %s, %v) not among %v", index, expected.Code, expected.Level, expected.Details, unsupported)
				}
			}
		})
	}
	expected := map[string]int{"unsupported": 11, "attribute": 46, "variable": 10, "feature": 10, "known": 5}
	if !reflect.DeepEqual(groups, expected) {
		t.Fatalf("expected groups %v, ran %v", expected, groups)
	}
}
