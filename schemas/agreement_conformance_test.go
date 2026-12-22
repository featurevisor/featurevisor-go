package schemas

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// TestSchemasAgreementConformance runs conformance/schemas-agreement.json, random schemas and values with
// the answers of the JavaScript package. Point FEATUREVISOR_SCHEMAS_AGREEMENT at a longer file, from
// scripts/generate-schemas-agreement-conformance.mjs, to run it instead.
func TestSchemasAgreementConformance(t *testing.T) {
	file := "../conformance/schemas-agreement.json"
	if longer := os.Getenv("FEATUREVISOR_SCHEMAS_AGREEMENT"); longer != "" {
		file = longer
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind          string `json:"kind"`
		SchemaVersion int    `json:"schemaVersion"`
		Cases         []struct {
			Schemas map[string]map[string]any `json:"schemas"`
			Reads   []string                  `json:"reads"`
			Values  []struct {
				Value     any                       `json:"value"`
				Issues    []map[string]any          `json:"issues"`
				Validated any                       `json:"validated"`
				Payload   any                       `json:"payload"`
				Progress  map[string]any            `json:"progress"`
				Starting  any                       `json:"startingValues"`
				Fields    map[string]map[string]any `json:"fields"`
			} `json:"values"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.schemas-agreement" || fixture.SchemaVersion != 1 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	level := featurevisor.LogLevelFatal
	for index, testCase := range fixture.Cases {
		datafile, _ := json.Marshal(map[string]any{
			"schemaVersion": "4", "revision": "1", "segments": map[string]any{},
			"features": map[string]any{}, "variables": map[string]any{}, "schemas": testCase.Schemas,
		})
		handle := New(featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(datafile), LogLevel: &level})).Get("form")
		if got, want := canonical(sortedTexts(append([]string{}, handle.Reads()...))), canonical(sortedTexts(append([]string{}, testCase.Reads...))); got != want {
			t.Fatalf("case %d reads\nactual:   %v\nexpected: %v", index, got, want)
		}
		for position, expected := range testCase.Values {
			fail := func(what string, actual any, wanted any) {
				t.Helper()
				text, _ := json.Marshal(testCase.Schemas)
				value, _ := json.Marshal(expected.Value)
				t.Fatalf("case %d value %d: %s\nactual:   %v\nexpected: %v\nschemas: %s\nvalue: %s", index, position, what, canonical(actual), canonical(wanted), text, value)
			}
			given := canonical(expected.Value)
			result := handle.Validate(expected.Value)
			actual, wanted := []string{}, []string{}
			for _, issue := range result.Issues {
				actual = append(actual, canonical(map[string]any{"message": issue.Message, "path": issue.Path, "code": string(issue.Code), "params": issue.Params, "mutation": issue.Mutation, "schema": issue.Schema}))
			}
			for _, issue := range expected.Issues {
				issue["schema"] = "form"
				if _, found := issue["mutation"]; !found {
					issue["mutation"] = ""
				}
				wanted = append(wanted, canonical(issue))
			}
			if canonical(sortedTexts(actual)) != canonical(sortedTexts(wanted)) {
				fail("issues", sortedTexts(actual), sortedTexts(wanted))
			}
			if canonical(expected.Value) != given {
				fail("the value given changed", expected.Value, given)
			}
			if len(result.Issues) == 0 && canonical(result.Value) != canonical(expected.Validated) {
				fail("validated", result.Value, expected.Validated)
			}
			view := handle.WithInput(expected.Value)
			if canonical(view.Payload()) != canonical(expected.Payload) {
				fail("payload", view.Payload(), expected.Payload)
			}
			progress := view.Progress()
			if got := map[string]any{"required": progress.Required, "missing": progress.Missing}; canonical(got) != canonical(expected.Progress) {
				fail("progress", got, expected.Progress)
			}
			if starting := handle.StartingValues(expected.Value); canonical(starting) != canonical(expected.Starting) {
				fail("starting values", starting, expected.Starting)
			}
			for path, wantedField := range expected.Fields {
				field := view.Field(path)
				var constraints, options any
				if field.RenderAs() == RenderAsObject {
					byField, choices := map[string]any{}, map[string]any{}
					for name, value := range field.FieldConstraints() {
						byField[name] = constraintsMap(value)
					}
					for name, list := range field.FieldOptions() {
						choices[name] = optionsList(list)
					}
					constraints, options = byField, choices
				} else {
					constraints, options = constraintsMap(field.Constraints()), optionsList(field.Options())
				}
				renderAs := any(string(field.RenderAs()))
				if field.RenderAs() == "" {
					renderAs = nil
				}
				got := map[string]any{"constraints": constraints, "options": options, "renderAs": renderAs, "excluded": field.Excluded()}
				for _, name := range []string{"constraints", "options", "renderAs", "excluded"} {
					if canonical(got[name]) != canonical(wantedField[name]) {
						fail(fmt.Sprintf("field %s %s", path, name), got[name], wantedField[name])
					}
				}
				wantedDependents := []string{}
				for _, item := range wantedField["dependents"].([]any) {
					wantedDependents = append(wantedDependents, item.(string))
				}
				if canonical(sortedTexts(append([]string{}, view.Dependents(path)...))) != canonical(sortedTexts(wantedDependents)) {
					fail(fmt.Sprintf("field %s dependents", path), sortedTexts(append([]string{}, view.Dependents(path)...)), sortedTexts(wantedDependents))
				}
			}
		}
	}
}
