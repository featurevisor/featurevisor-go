package schemas

import (
	"encoding/json"
	"os"
	"sort"
	"sync"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// canonical writes a value as JSON text with keys sorted and numbers by value, so values compare by what they mean.
func canonical(value any) string {
	switch v := value.(type) {
	case []Issue:
		parts := make([]any, len(v))
		for index, issue := range v {
			parts[index] = issue
		}
		return canonical(parts)
	case Issue:
		object := map[string]any{"code": string(v.Code), "path": v.Path, "params": v.Params}
		if v.Mutation != "" {
			object["mutation"] = v.Mutation
		}
		return stringify(plain(object))
	}
	return stringify(plain(value))
}

func sortedTexts(texts []string) []string {
	sort.Strings(texts)
	return texts
}

func TestSchemasValidationConformance(t *testing.T) {
	data, err := os.ReadFile("../conformance/schemas-validation.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind          string `json:"kind"`
		SchemaVersion int    `json:"schemaVersion"`
		Cases         []struct {
			Name      string               `json:"name"`
			Schemas   any                  `json:"schemas"`
			Segments  any                  `json:"segments"`
			Variables any                  `json:"variables"`
			Context   featurevisor.Context `json:"context"`
			Schema    string               `json:"schema"`
			Value     any                  `json:"value"`
			Issues    []map[string]any     `json:"issues"`
			// Payload is the payload of a view of the value, and Validated what a value that passes
			// answers with where judging it tells more than reading it does.
			Payload   *json.RawMessage `json:"payload"`
			Validated *json.RawMessage `json:"validated"`
			// The error diagnostics the case reports, each once, when it gives them.
			Diagnostics []string `json:"diagnostics"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.schemas-validation" || fixture.SchemaVersion != 3 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	for _, testCase := range fixture.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			segments := testCase.Segments
			if segments == nil {
				segments = map[string]any{}
			}
			variables := testCase.Variables
			if variables == nil {
				variables = map[string]any{}
			}
			datafile, _ := json.Marshal(map[string]any{
				"schemaVersion": "4", "revision": "1", "segments": segments,
				"features": map[string]any{}, "variables": variables, "schemas": testCase.Schemas,
			})
			// Errors reach OnDiagnostic only at their own level or below.
			level := featurevisor.LogLevelError
			var mutex sync.Mutex
			diagnostics := []string{}
			f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
				Datafile: string(datafile), Context: testCase.Context, LogLevel: &level,
				OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
					mutex.Lock()
					diagnostics = append(diagnostics, diagnostic.Code)
					mutex.Unlock()
				},
			})
			s := New(f)
			expected := []string{}
			for _, issue := range testCase.Issues {
				portable := map[string]any{"code": issue["code"], "path": issue["path"], "params": issue["params"]}
				if mutation, found := issue["mutation"]; found {
					portable["mutation"] = mutation
				}
				expected = append(expected, canonical(portable))
			}
			sortedTexts(expected)
			// What a value that passes answers with.
			answer := testCase.Value
			for _, wanted := range []*json.RawMessage{testCase.Payload, testCase.Validated} {
				if wanted != nil {
					if err := json.Unmarshal(*wanted, &answer); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Twice, so a compiled schema answers as a fresh one does.
			for run := 0; run < 2; run++ {
				result := s.Validate(testCase.Schema, testCase.Value)
				actual := []string{}
				for _, issue := range result.Issues {
					actual = append(actual, canonical(issue))
				}
				sortedTexts(actual)
				if canonical(actual) != canonical(expected) {
					t.Fatalf("issues\nactual:   %v\nexpected: %v", actual, expected)
				}
				if len(expected) == 0 {
					if canonical(result.Value) != canonical(answer) {
						t.Fatalf("validated value\nactual:   %v\nexpected: %v", canonical(result.Value), canonical(answer))
					}
					if parsed, err := s.Parse(testCase.Schema, testCase.Value); err != nil || canonical(parsed) != canonical(answer) {
						t.Fatalf("parsed value\nactual:   %v %v\nexpected: %v", canonical(parsed), err, canonical(answer))
					}
				}
				if testCase.Payload != nil {
					var payload any
					if err := json.Unmarshal(*testCase.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					if actual := s.Get(testCase.Schema).WithInput(testCase.Value).Payload(); canonical(actual) != canonical(payload) {
						t.Fatalf("payload\nactual:   %v\nexpected: %v", canonical(actual), canonical(payload))
					}
				}
			}
			if testCase.Diagnostics != nil {
				mutex.Lock()
				actual := sortedTexts(append([]string{}, diagnostics...))
				mutex.Unlock()
				if canonical(actual) != canonical(sortedTexts(append([]string{}, testCase.Diagnostics...))) {
					t.Fatalf("diagnostics\nactual:   %v\nexpected: %v", actual, testCase.Diagnostics)
				}
			}
		})
	}
}
