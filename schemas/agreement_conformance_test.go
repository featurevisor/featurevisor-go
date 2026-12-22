package schemas

import (
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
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
		Kind          string         `json:"kind"`
		SchemaVersion int            `json:"schemaVersion"`
		Segments      map[string]any `json:"segments"`
		Variables     map[string]any `json:"variables"`
		Cases         []struct {
			Schemas map[string]map[string]any `json:"schemas"`
			Context featurevisor.Context      `json:"context"`
			Reads   []string                  `json:"reads"`
			Values  []agreementValue          `json:"values"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.schemas-agreement" || fixture.SchemaVersion != 2 || len(fixture.Cases) == 0 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	level := featurevisor.LogLevelFatal
	for index, testCase := range fixture.Cases {
		datafile, _ := json.Marshal(map[string]any{
			"schemaVersion": "4", "revision": "1", "segments": fixture.Segments,
			"features": map[string]any{}, "variables": fixture.Variables, "schemas": testCase.Schemas,
		})
		f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(datafile), Context: testCase.Context, LogLevel: &level})
		handle := New(f).Get("form")
		if got, want := unordered(handle.Reads()), unordered(testCase.Reads); got != want {
			t.Fatalf("case %d reads\nactual:   %v\nexpected: %v", index, got, want)
		}
		for position, expected := range testCase.Values {
			check := func(what string, actual any, wanted any) {
				t.Helper()
				if canonical(actual) != canonical(wanted) {
					text, _ := json.Marshal(testCase.Schemas)
					context, _ := json.Marshal(testCase.Context)
					value, _ := json.Marshal(expected.Value)
					t.Fatalf("case %d value %d: %s\nactual:   %v\nexpected: %v\nschemas: %s\ncontext: %s\nvalue: %s",
						index, position, what, canonical(actual), canonical(wanted), text, context, value)
				}
			}
			compareAgreement(t, handle, expected, check)
		}
		f.Close()
	}
}

// agreementValue is a value of a case with what JavaScript answers for it.
type agreementValue struct {
	Value     any                       `json:"value"`
	Issues    []any                     `json:"issues"`
	Flat      map[string]any            `json:"flat"`
	Ordered   []any                     `json:"ordered"`
	Validated any                       `json:"validated"`
	Payload   any                       `json:"payload"`
	Progress  any                       `json:"progress"`
	Starting  any                       `json:"startingValues"`
	Post      [][2]string               `json:"post"`
	Posted    any                       `json:"posted"`
	Fields    map[string]map[string]any `json:"fields"`
}

func compareAgreement(t *testing.T, handle *Handle, expected agreementValue, check func(string, any, any)) {
	t.Helper()
	given := canonical(expected.Value)
	result := handle.Validate(expected.Value)
	view := handle.WithInput(expected.Value)
	check("issues", recordedIssues(t, result.Issues), sortedValues(expected.Issues))
	check("the value given", expected.Value, json.RawMessage(given))
	if len(result.Issues) == 0 {
		check("validated", result.Value, expected.Validated)
	} else {
		flat := jsonOf(t, result.Flattened()).(map[string]any)
		check("flat", sortedMessages(flat), sortedMessages(expected.Flat))
		actual := []any{}
		for _, issue := range OrderIssues(result.Issues, view) {
			actual = append(actual, jsonOf(t, append([]any{}, issue.Path...)))
		}
		check("ordered", orderedPlaces(view, actual), orderedPlaces(view, expected.Ordered))
	}
	check("payload", view.Payload(), expected.Payload)
	progress := view.Progress()
	check("progress", map[string]any{"required": progress.Required, "missing": progress.Missing}, expected.Progress)
	check("starting values", handle.StartingValues(expected.Value), expected.Starting)
	posted := url.Values{}
	for _, pair := range expected.Post {
		posted.Add(pair[0], pair[1])
	}
	check("posted", handle.FromFormData(posted), expected.Posted)

	for path, wanted := range expected.Fields {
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
		actual := map[string]any{
			"annotations": field.Annotations(), "constraints": constraints, "options": options,
			"renderAs": string(field.RenderAs()), "excluded": field.Excluded(), "dependents": unorderedList(handle.Dependents(path)),
		}
		actual["issues"] = recordedIssues(t, field.Validate(valueAtDots(expected.Value, path)).Issues)
		// The fixture leaves out what is empty, false or without an answer.
		told := map[string]any{}
		for name, value := range actual {
			if text := canonical(value); text != "{}" && text != "[]" && text != "false" && text != `""` && text != "null" {
				told[name] = value
			}
		}
		want := map[string]any{}
		for name, value := range wanted {
			switch list, isList := value.([]any); {
			case isList && (name == "issues" || name == "dependents"):
				want[name] = sortedValues(list)
			default:
				want[name] = value
			}
		}
		check("field "+path, told, want)
	}
}

// orderedPlaces gives each path once, in the order given. A Go map keeps no order, so paths that differ
// only in keys the handle does not list, which OrderIssues ranks alike, are compared as a group.
func orderedPlaces(handle *Handle, paths []any) []any {
	places := []any{}
	group, rank := []any{}, ""
	flush := func() {
		for _, path := range sortedValues(group) {
			if len(places) == 0 || canonical(places[len(places)-1]) != canonical(path) {
				places = append(places, path)
			}
		}
		group = group[:0]
	}
	for _, path := range paths {
		at, masked := handle, []any{}
		for _, part := range path.([]any) {
			name := partText(part)
			_, isNumber := number(part)
			switch {
			case at != nil && isNumber:
				at = at.Field(name)
			case at != nil && slices.Contains(at.fieldKeys(), name):
				at = at.child(name)
			case !isNumber:
				at, part = nil, "unlisted"
			}
			masked = append(masked, part)
		}
		if next := canonical(masked); next != rank {
			flush()
			rank = next
		}
		group = append(group, path)
	}
	flush()
	return places
}

// valueAtDots gives the value a field's handle is given for its path: nil, which says the field is not
// there, or a JSON null as one, so it is judged as a null.
func valueAtDots(value any, path string) any {
	for _, part := range strings.Split(path, ".") {
		var found bool
		switch held := value.(type) {
		case map[string]any:
			value, found = held[part]
		case []any:
			index, err := strconv.Atoi(part)
			if found = err == nil && index < len(held); found {
				value = held[index]
			}
		}
		if !found {
			return nil
		}
	}
	if value == nil {
		return json.RawMessage("null")
	}
	return value
}

// recordedIssues gives issues as the fixture records them, without their schema, in a fixed order.
func recordedIssues(t *testing.T, issues []Issue) []any {
	t.Helper()
	list := []any{}
	for _, issue := range issues {
		object := jsonOf(t, issue).(map[string]any)
		delete(object, "schema")
		list = append(list, object)
	}
	return sortedValues(list)
}

// sortedValues gives a list in the order of its items' canonical text.
func sortedValues(list []any) []any {
	sorted := append([]any{}, list...)
	sort.Slice(sorted, func(i int, j int) bool { return canonical(sorted[i]) < canonical(sorted[j]) })
	return sorted
}

func sortedMessages(flat map[string]any) map[string]any {
	form, _ := flat["formErrors"].([]any)
	fields := map[string]any{}
	held, _ := flat["fieldErrors"].(map[string]any)
	for name, messages := range held {
		list, _ := messages.([]any)
		fields[name] = sortedValues(list)
	}
	return map[string]any{"formErrors": sortedValues(form), "fieldErrors": fields}
}

func unorderedList(texts []string) []any {
	list := []any{}
	for _, text := range texts {
		list = append(list, text)
	}
	return sortedValues(list)
}

func unordered(texts []string) string { return canonical(unorderedList(texts)) }
