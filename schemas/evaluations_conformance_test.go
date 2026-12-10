package schemas

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// TestSchemasEvaluationsConformance runs conformance/schemas-evaluations.json:
// what a schema validation tells observers, and the result built from what
// AfterEvaluation returns.
func TestSchemasEvaluationsConformance(t *testing.T) {
	data, err := os.ReadFile("../conformance/schemas-evaluations.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind          string               `json:"kind"`
		SchemaVersion int                  `json:"schemaVersion"`
		Datafile      json.RawMessage      `json:"datafile"`
		Context       featurevisor.Context `json:"context"`
		Cases         []struct {
			Name    string `json:"name"`
			Schema  string `json:"schema"`
			Value   any    `json:"value"`
			Modules []struct {
				AfterEvaluation *struct {
					Type string         `json:"type"`
					Set  map[string]any `json:"set"`
				} `json:"afterEvaluation"`
			} `json:"modules"`
			Issues       []map[string]any `json:"issues"`
			Observations []map[string]any `json:"observations"`
			Diagnostics  []string         `json:"diagnostics"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.schemas-evaluations" || fixture.SchemaVersion != 1 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("the fixture has no cases")
	}
	// Each case's modules as written, so a part the runner cannot build fails the case clearly.
	var raw struct {
		Cases []struct {
			Modules []map[string]map[string]json.RawMessage `json:"modules"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for index, testCase := range fixture.Cases {
		modules := raw.Cases[index].Modules
		t.Run(testCase.Name, func(t *testing.T) {
			for index, module := range modules {
				if len(module) == 0 {
					t.Fatalf("module %d names no phase", index)
				}
				for phase, parts := range module {
					if phase != "afterEvaluation" {
						t.Fatalf("unknown module phase %s", phase)
					}
					for part := range parts {
						if part != "type" && part != "set" {
							t.Fatalf("unknown %s part %s", phase, part)
						}
					}
				}
			}
			for index, module := range testCase.Modules {
				if module.AfterEvaluation == nil || module.AfterEvaluation.Type == "" || module.AfterEvaluation.Set == nil {
					t.Fatalf("module %d gives no afterEvaluation type and set", index)
				}
				for field := range module.AfterEvaluation.Set {
					if field != "reason" {
						t.Fatalf("the runner cannot set %s", field)
					}
				}
			}
			var mutex sync.Mutex
			diagnostics := []string{}
			observations := []any{}
			level := featurevisor.LogLevelWarn
			f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
				Datafile: string(fixture.Datafile), Context: fixture.Context, LogLevel: &level,
				OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
					if diagnostic.Level == featurevisor.LogLevelWarn || diagnostic.Level == featurevisor.LogLevelError || diagnostic.Level == featurevisor.LogLevelFatal {
						mutex.Lock()
						diagnostics = append(diagnostics, diagnostic.Code)
						mutex.Unlock()
					}
				},
			})
			defer f.Close()
			for index, module := range testCase.Modules {
				after := module.AfterEvaluation
				f.AddModule(&featurevisor.FeaturevisorModule{
					Name: fmt.Sprintf("case-module-%d", index),
					AfterEvaluation: func(evaluation featurevisor.Evaluation, options featurevisor.EvaluateOptions) featurevisor.Evaluation {
						if string(evaluation.Type) != after.Type {
							return evaluation
						}
						if reason, found := after.Set["reason"].(string); found {
							evaluation.Reason = featurevisor.EvaluationReason(reason)
						}
						return evaluation
					},
				})
			}
			f.AddModule(&featurevisor.FeaturevisorModule{
				Name: "recorder",
				ObserveEvaluation: func(evaluation featurevisor.Evaluation, options featurevisor.ObserveEvaluationOptions) {
					record := map[string]any{
						"type": string(evaluation.Type), "key": evaluation.Key,
						"source": string(options.Source), "reason": string(evaluation.Reason),
					}
					if evaluation.Type == featurevisor.EvaluationTypeFlag && evaluation.Enabled != nil {
						record["value"] = *evaluation.Enabled
					} else if evaluation.Details != nil {
						record["value"] = evaluation.Details
					}
					mutex.Lock()
					observations = append(observations, record)
					mutex.Unlock()
				},
			})
			s := New(f)
			defer s.Close()
			result := s.Validate(testCase.Schema, testCase.Value)

			// The mutation is compared only where the expected issue gives it.
			expected := []string{}
			namesMutation := map[string]bool{}
			for _, issue := range testCase.Issues {
				object := map[string]any{"path": issue["path"], "code": issue["code"]}
				if mutation, given := issue["mutation"]; given {
					object["mutation"] = mutation
					namesMutation[canonical(map[string]any{"path": issue["path"], "code": issue["code"]})] = true
				}
				expected = append(expected, canonical(object))
			}
			actual := []string{}
			for _, issue := range result.Issues {
				object := map[string]any{"path": issue.Path, "code": string(issue.Code)}
				if namesMutation[canonical(object)] {
					object["mutation"] = issue.Mutation
				}
				actual = append(actual, canonical(object))
			}
			if canonical(sortedTexts(actual)) != canonical(sortedTexts(expected)) {
				t.Fatalf("issues\nactual:   %v\nexpected: %v", actual, expected)
			}

			mutex.Lock()
			defer mutex.Unlock()
			if len(observations) != len(testCase.Observations) {
				t.Fatalf("observations\nactual:   %s\nexpected: %s", canonical(observations), canonical(testCase.Observations))
			}
			for index, expected := range testCase.Observations {
				if observedText(asPlain(t, observations[index])) != observedText(expected) {
					t.Fatalf("observation %d\nactual:   %s\nexpected: %s", index, canonical(asPlain(t, observations[index])), canonical(expected))
				}
			}
			if canonical(sortedTexts(append([]string{}, diagnostics...))) != canonical(sortedTexts(append([]string{}, testCase.Diagnostics...))) {
				t.Fatalf("diagnostics\nactual:   %v\nexpected: %v", diagnostics, testCase.Diagnostics)
			}
		})
	}
}

// asPlain gives a value as encoding/json reads it back.
func asPlain(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// observedText gives an observation with a schema's details issues in order, since they compare as an unordered list.
func observedText(observation map[string]any) string {
	copied := map[string]any{}
	for key, item := range observation {
		copied[key] = item
	}
	if details, isMap := copied["value"].(map[string]any); isMap && observation["type"] == "schema" {
		ordered := map[string]any{}
		for key, item := range details {
			ordered[key] = item
		}
		if issues, isList := details["issues"].([]any); isList {
			texts := make([]string, len(issues))
			for index, issue := range issues {
				texts[index] = canonical(issue)
			}
			ordered["issues"] = sortedTexts(texts)
		}
		copied["value"] = ordered
	}
	return canonical(copied)
}
