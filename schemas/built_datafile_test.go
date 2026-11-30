package schemas

import (
	"encoding/json"
	"os"
	"sort"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// ../conformance/schemas-datafile.json: a datafile the CLI built, with
// conditions as JSON text, against what the JavaScript package answers for it,
// messages and handle members included.

type builtExpectations struct {
	Kind          string          `json:"kind"`
	SchemaVersion int             `json:"schemaVersion"`
	Datafile      json.RawMessage `json:"datafile"`
	Cases         []struct {
		Schema  string               `json:"schema"`
		Value   any                  `json:"value"`
		Context featurevisor.Context `json:"context"`
		Issues  []map[string]any     `json:"issues"`
	} `json:"cases"`
	Members map[string]map[string]any `json:"members"`
}

func readBuiltExpectations(t *testing.T) builtExpectations {
	t.Helper()
	data, err := os.ReadFile("../conformance/schemas-datafile.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected builtExpectations
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	if expected.Kind != "featurevisor.schemas-datafile" || expected.SchemaVersion != 1 {
		t.Fatalf("unsupported fixture %s %d", expected.Kind, expected.SchemaVersion)
	}
	return expected
}

func builtInstance(t *testing.T, context featurevisor.Context) *featurevisor.Featurevisor {
	t.Helper()
	level := featurevisor.LogLevelFatal
	return featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(readBuiltExpectations(t).Datafile), Context: context, LogLevel: &level})
}

func TestBuiltDatafileValidatesAsJavaScriptDoes(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).Cases {
		s := New(builtInstance(t, testCase.Context))
		result := s.Validate(testCase.Schema, testCase.Value)
		actual := []string{}
		for _, issue := range result.Issues {
			object := map[string]any{"message": issue.Message, "path": issue.Path, "code": string(issue.Code), "params": issue.Params, "schema": issue.Schema}
			if issue.Mutation != "" {
				object["mutation"] = issue.Mutation
			}
			actual = append(actual, canonical(object))
		}
		expected := []string{}
		for _, issue := range testCase.Issues {
			expected = append(expected, canonical(issue))
		}
		sort.Strings(actual)
		sort.Strings(expected)
		if canonical(actual) != canonical(expected) {
			t.Fatalf("%s %v\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Value, actual, expected)
		}
	}
}

func constraintsMap(c Constraints) map[string]any {
	object := map[string]any{}
	if c.Required {
		object["required"] = true
	}
	if c.MinLength != nil {
		object["minLength"] = *c.MinLength
	}
	if c.MaxLength != nil {
		object["maxLength"] = *c.MaxLength
	}
	if c.Min != nil {
		object["min"] = *c.Min
	}
	if c.Max != nil {
		object["max"] = *c.Max
	}
	if c.Step != nil {
		object["step"] = *c.Step
	}
	if c.Multiple {
		object["multiple"] = true
	}
	return object
}

func optionsList(options []Option) []any {
	list := []any{}
	for _, option := range options {
		list = append(list, option.Fields)
	}
	return list
}

func TestBuiltDatafileDescribesFieldsAsJavaScriptDoes(t *testing.T) {
	members := readBuiltExpectations(t).Members
	s := New(builtInstance(t, nil))
	signUp := s.Get("signUp")
	business := signUp.WithInput(map[string]any{"accountType": "business"})
	handles := map[string]*Handle{
		"signUp": signUp, "accountType": signUp.Field("accountType"), "displayName": signUp.Field("displayName"),
		"taxId": signUp.Field("taxId"), "businessTaxId": business.Field("taxId"), "business": business,
		"newsletter": signUp.Field("newsletter"), "businessNewsletter": business.Field("newsletter"),
		"checkout": s.Get("checkout"), "register": s.Get("register"), "profile": s.Get("profile"),
	}
	for name, handle := range handles {
		wanted := members[name]
		if handle.Path() != wanted["path"] {
			t.Fatalf("%s path %q", name, handle.Path())
		}
		keys := []string{}
		for _, key := range wanted["fieldKeys"].([]any) {
			keys = append(keys, key.(string))
		}
		// Fields an order leaves out come in name order by code point, in every SDK.
		actualKeys := handle.fieldKeys()
		if canonical(actualKeys) != canonical(keys) {
			t.Fatalf("%s field keys %v, expected %v", name, actualKeys, keys)
		}
		renderAs := any(string(handle.RenderAs()))
		if handle.RenderAs() == "" {
			renderAs = nil
		}
		if canonical(renderAs) != canonical(wanted["renderAs"]) {
			t.Fatalf("%s renderAs %v, expected %v", name, renderAs, wanted["renderAs"])
		}
		if canonical(handle.Reads()) != canonical(wanted["reads"]) {
			t.Fatalf("%s reads %v, expected %v", name, handle.Reads(), wanted["reads"])
		}
		if canonical(handle.Annotations()) != canonical(wanted["annotations"]) {
			t.Fatalf("%s annotations %v, expected %v", name, handle.Annotations(), wanted["annotations"])
		}
		var constraints, options any
		if handle.RenderAs() == RenderAsObject {
			byField := map[string]any{}
			for field, value := range handle.FieldConstraints() {
				byField[field] = constraintsMap(value)
			}
			constraints = byField
			choices := map[string]any{}
			for field, list := range handle.FieldOptions() {
				choices[field] = optionsList(list)
			}
			options = choices
		} else {
			constraints = constraintsMap(handle.Constraints())
			options = optionsList(handle.Options())
		}
		if canonical(constraints) != canonical(wanted["constraints"]) {
			t.Fatalf("%s constraints %v, expected %v", name, canonical(constraints), canonical(wanted["constraints"]))
		}
		if canonical(options) != canonical(wanted["options"]) {
			t.Fatalf("%s options %v, expected %v", name, canonical(options), canonical(wanted["options"]))
		}
	}
}
