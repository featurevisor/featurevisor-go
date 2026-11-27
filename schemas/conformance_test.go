package schemas

import (
	"encoding/json"
	"os"
	"sort"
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
			Name     string               `json:"name"`
			Schemas  any                  `json:"schemas"`
			Segments any                  `json:"segments"`
			Context  featurevisor.Context `json:"context"`
			Schema   string               `json:"schema"`
			Value    any                  `json:"value"`
			Issues   []map[string]any     `json:"issues"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.schemas-validation" || fixture.SchemaVersion != 2 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	for _, testCase := range fixture.Cases {
		t.Run(testCase.Name, func(t *testing.T) {
			segments := testCase.Segments
			if segments == nil {
				segments = map[string]any{}
			}
			datafile, _ := json.Marshal(map[string]any{
				"schemaVersion": "4", "revision": "1", "segments": segments,
				"features": map[string]any{}, "variables": map[string]any{}, "schemas": testCase.Schemas,
			})
			level := featurevisor.LogLevelFatal
			f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(datafile), Context: testCase.Context, LogLevel: &level})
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
			}
		})
	}
}
