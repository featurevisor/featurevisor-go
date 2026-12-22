package featurevisor

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
)

// packageConditionsReport is what a condition_unsupported diagnostic names.
type packageConditionsReport struct {
	EntityType string `json:"entityType"`
	EntityKey  string `json:"entityKey"`
}

// TestPackageConditionsConformance runs conformance/sdk-package-conditions.json:
// conditions in a package evaluation, as packages answer them. A case without
// calls matches twice and compares what both rounds report, then again as JSON
// text with a fresh instance when its conditions are a map or a list. A case
// with calls makes them in turn on one instance and one conditions value, changed
// in place before each call where it gives a patch, as a package holding its own
// does. Readers are a Go map, which has no order, so a call's readers reach the
// SDK in no particular order whatever order the case lists them in.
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
			Conditions json.RawMessage        `json:"conditions"`
			Context    Context                `json:"context"`
			Input      map[string]interface{} `json:"input"`
			Module     *struct {
				Context Context `json:"context"`
			} `json:"module"`
			Expected bool                      `json:"expected"`
			Reports  []packageConditionsReport `json:"reports"`
			Calls    []struct {
				Key     *string   `json:"key"`
				Readers *[]string `json:"readers"`
				Patch   []struct {
					Path  []interface{}   `json:"path"`
					Value json.RawMessage `json:"value"`
				} `json:"patch"`
				Expected bool                      `json:"expected"`
				Reports  []packageConditionsReport `json:"reports"`
			} `json:"calls"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.sdk-package-conditions" || fixture.SchemaVersion != 3 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	for _, testCase := range fixture.Cases {
		// Each form gets a value of its own, decoded from the case, and a fresh instance.
		decode := func(t *testing.T) interface{} {
			var conditions interface{}
			if err := json.Unmarshal(testCase.Conditions, &conditions); err != nil {
				t.Fatal(err)
			}
			return conditions
		}
		forms := []string{"as written"}
		var written interface{}
		if err := json.Unmarshal(testCase.Conditions, &written); err != nil {
			t.Fatal(err)
		}
		if _, text := written.(string); !text && testCase.Calls == nil {
			// Conditions given as a map or a list answer the same as the JSON text Core writes for them.
			forms = append(forms, "as text")
		}
		for _, form := range forms {
			t.Run(testCase.Name+", "+form, func(t *testing.T) {
				level := LogLevelWarn
				// Any warning or error other than an unknown construct failed the case for another reason.
				others := []string{}
				reports := []packageConditionsReport{}
				f := CreateFeaturevisor(FeaturevisorOptions{
					Datafile: string(fixture.Datafile),
					Context:  fixture.Context,
					LogLevel: &level,
					OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
						if diagnostic.Code != "condition_unsupported" {
							others = append(others, string(diagnostic.Level)+" "+diagnostic.Code+" "+diagnostic.Message)
							return
						}
						entityType, _ := diagnostic.Details["entityType"].(string)
						entityKey, _ := diagnostic.Details["entityKey"].(string)
						reports = append(reports, packageConditionsReport{entityType, entityKey})
					},
				})
				defer f.Close()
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
				input := testCase.Input
				// An absent key reads as nothing, which differs from null.
				read := func(path string) (interface{}, bool) {
					found, ok := input[path]
					return found, ok
				}
				byDefault := []string{}
				if input != nil {
					byDefault = []string{"input"}
				}
				readersFor := func(names []string) map[string]ConditionReader {
					readers := map[string]ConditionReader{}
					for _, name := range names {
						readers[name] = read
					}
					return readers
				}
				match := func(conditions interface{}, key string, readers map[string]ConditionReader) bool {
					var matched bool
					api.Read(PackageEvaluationRequest{Type: "schema", Key: key, Context: testCase.Context}, func(scope PackageEvaluationScope) {
						matched = scope.MatchConditions(conditions, readers)
					})
					return matched
				}

				if testCase.Calls == nil {
					conditions := decode(t)
					if form == "as text" {
						conditions = string(testCase.Conditions)
					}
					readers := readersFor(byDefault)
					// Twice, so a cached answer is the answer, each in a package evaluation as a package makes one.
					for attempt := 0; attempt < 2; attempt++ {
						if matched := match(conditions, "subject", readers); matched != testCase.Expected {
							t.Fatalf("attempt %d: expected %v, got %v", attempt, testCase.Expected, matched)
						}
					}
					if !reflect.DeepEqual(reports, append([]packageConditionsReport{}, testCase.Reports...)) {
						t.Fatalf("expected reports %v, got %v", testCase.Reports, reports)
					}
				} else {
					// One conditions value the package keeps and changes, as a package holding its own may.
					conditions := decode(t)
					for index, call := range testCase.Calls {
						step := fmt.Sprintf("call %d", index)
						for _, patch := range call.Patch {
							var value interface{}
							if err := json.Unmarshal(patch.Value, &value); err != nil {
								t.Fatal(err)
							}
							patchConditions(t, conditions, patch.Path, value)
						}
						names := byDefault
						if call.Readers != nil {
							names = *call.Readers
						}
						key := "subject"
						if call.Key != nil {
							key = *call.Key
						}
						reports = reports[:0]
						if matched := match(conditions, key, readersFor(names)); matched != call.Expected {
							t.Fatalf("%s: expected %v, got %v", step, call.Expected, matched)
						}
						if !reflect.DeepEqual(reports, append([]packageConditionsReport{}, call.Reports...)) {
							t.Fatalf("%s: expected reports %v, got %v", step, call.Reports, reports)
						}
					}
				}
				if len(others) > 0 {
					t.Fatalf("other warnings and errors: %v", others)
				}
			})
		}
	}
}

// patchConditions sets the value at the path in decoded conditions, in place.
func patchConditions(t *testing.T, conditions interface{}, path []interface{}, value interface{}) {
	t.Helper()
	target := conditions
	for index, step := range path {
		last := index == len(path)-1
		switch node := target.(type) {
		case map[string]interface{}:
			key, ok := step.(string)
			if !ok {
				t.Fatalf("path step %v into an object", step)
			}
			if last {
				node[key] = value
				return
			}
			target = node[key]
		case []interface{}:
			position, ok := step.(float64)
			if !ok {
				t.Fatalf("path step %v into a list", step)
			}
			if last {
				node[int(position)] = value
				return
			}
			target = node[int(position)]
		default:
			t.Fatalf("path step %v into %T", step, target)
		}
	}
}

// TestPackageReadsConformance runs the reads of conformance/sdk-package-conditions.json: what a
// package's evaluation reads as a condition's valueFrom does, each twice on its own instance.
func TestPackageReadsConformance(t *testing.T) {
	data, err := os.ReadFile("conformance/sdk-package-conditions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Datafile json.RawMessage `json:"datafile"`
		Context  Context         `json:"context"`
		Reads    []struct {
			Name     string                     `json:"name"`
			Source   map[string]interface{}     `json:"source"`
			Context  Context                    `json:"context"`
			Module   *struct{ Context Context } `json:"module"`
			Expected interface{}                `json:"expected"`
			Missing  bool                       `json:"missing"`
			// Diagnostics are the codes of every warning and error the read may report.
			Diagnostics []string `json:"diagnostics"`
		} `json:"reads"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Reads) == 0 {
		t.Fatal("the fixture has no reads")
	}
	for _, testCase := range fixture.Reads {
		t.Run(testCase.Name, func(t *testing.T) {
			level := LogLevelWarn
			reported := []string{}
			f := CreateFeaturevisor(FeaturevisorOptions{
				Datafile: string(fixture.Datafile),
				Context:  fixture.Context,
				LogLevel: &level,
				OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
					reported = append(reported, diagnostic.Code)
				},
			})
			defer f.Close()
			if testCase.Module != nil {
				added := testCase.Module.Context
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
			for attempt := 0; attempt < 2; attempt++ {
				var value interface{}
				var present bool
				api.Read(PackageEvaluationRequest{Type: "schema", Key: "subject", Context: testCase.Context}, func(scope PackageEvaluationScope) {
					value, present = scope.Read(testCase.Source)
				})
				if present == testCase.Missing {
					t.Fatalf("attempt %d: expected missing %v, got a value %v (%v)", attempt, testCase.Missing, value, present)
				}
				// Compared as JSON, since a datafile's integers and a fixture's numbers differ in type.
				if got, _ := json.Marshal(value); present && !reflect.DeepEqual(got, mustMarshal(t, testCase.Expected)) {
					t.Fatalf("attempt %d: expected %v, got %v", attempt, testCase.Expected, value)
				}
			}
			for _, code := range reported {
				allowed := false
				for _, expected := range testCase.Diagnostics {
					allowed = allowed || expected == code
				}
				if !allowed {
					t.Fatalf("unexpected diagnostic %s in %v", code, reported)
				}
			}
		})
	}
}

func mustMarshal(t *testing.T, value interface{}) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
