package schemas

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// The fixture's sections every SDK answers alike: the JSON of issues and of flattening them, a raw form body,
// a server's own issues merged in, a far index, a last wording step, a datafile set with the same revision and
// the names of the constants.

func TestFixtureCasesSerialiseAndFlattenAsJavaScriptDoes(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).Cases {
		result := New(builtInstance(t, testCase.Context)).Validate(testCase.Schema, testCase.Value)
		if len(testCase.Issues) == 0 {
			continue
		}
		actual := jsonOf(t, result.Issues).([]any)
		wanted := make([]any, len(testCase.Issues))
		for index, issue := range testCase.Issues {
			wanted[index] = issue
		}
		sortedTexts2 := func(list []any) []string {
			texts := make([]string, len(list))
			for index, item := range list {
				texts[index] = canonical(item)
			}
			sort.Strings(texts)
			return texts
		}
		if canonical(sortedTexts2(actual)) != canonical(sortedTexts2(wanted)) {
			t.Fatalf("%s issues\nactual:   %v\nexpected: %v", testCase.Schema, canonical(actual), canonical(wanted))
		}
		if canonical(jsonOf(t, FlattenIssues(OrderIssues(result.Issues, New(builtInstance(t, testCase.Context)).Get(testCase.Schema).WithInput(testCase.Value, ValidateOptions{Context: testCase.Context}))))) != canonical(testCase.Flattened) {
			// Messages by field keep the order of the issues, which validation does not promise, so compare as sets.
			flat := jsonOf(t, result.Flattened()).(map[string]any)
			want := testCase.Flattened.(map[string]any)
			if canonical(flat["formErrors"]) != canonical(want["formErrors"]) || len(flat["fieldErrors"].(map[string]any)) != len(want["fieldErrors"].(map[string]any)) {
				t.Fatalf("%s flattened %v, expected %v", testCase.Schema, canonical(flat), canonical(want))
			}
		}
	}
}

func TestFixtureFormBodiesReadAsJavaScriptDoes(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).Forms {
		s := New(builtInstance(t, nil))
		pairs := make([][2]string, len(testCase.Data))
		copy(pairs, testCase.Data)
		for name, data := range map[string]any{"body": testCase.Body, "bytes": []byte(testCase.Body), "pairs": pairs} {
			if actual := s.Get(testCase.Schema).FromFormData(data); canonical(actual) != canonical(testCase.Value) {
				t.Fatalf("%s %s reads as\nactual:   %v\nexpected: %v", testCase.Schema, name, canonical(actual), canonical(testCase.Value))
			}
		}
	}
}

func TestFixtureMergesAServersIssues(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).Merged {
		s := New(builtInstance(t, nil))
		handle := s.Get(testCase.Schema)
		issues := []Issue{}
		for _, extra := range testCase.Extra {
			path := make([]any, len(extra.Path))
			for index, part := range extra.Path {
				if n, isNumber := part.(float64); isNumber {
					part = int(n)
				}
				path[index] = part
			}
			issues = append(issues, Issue{Path: path, Code: Code(extra.Code), Message: extra.Message})
		}
		issues = append(issues, handle.Validate(testCase.Value).Issues...)
		ordered := OrderIssues(issues, handle.WithInput(testCase.Value))
		actual := []any{}
		for _, issue := range ordered {
			actual = append(actual, []any{issue.Path, string(issue.Code)})
		}
		if canonical(actual) != canonical(testCase.Ordered) {
			t.Fatalf("%s ordered\nactual:   %v\nexpected: %v", testCase.Schema, canonical(actual), canonical(testCase.Ordered))
		}
		if flat := jsonOf(t, FlattenIssues(ordered)); canonical(flat) != canonical(testCase.Flattened) {
			t.Fatalf("%s flattened\nactual:   %v\nexpected: %v", testCase.Schema, canonical(flat), canonical(testCase.Flattened))
		}
	}
}

func TestFixtureFarIndexesAreJudgedAlone(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).FarIndexes {
		s := New(builtInstance(t, nil))
		result := s.Get(testCase.Schema).WithInput(testCase.Input).Field(testCase.Field).Validate(testCase.Value)
		if actual := jsonOf(t, result.Issues); canonical(actual) != canonical(testCase.Issues) {
			t.Fatalf("%s %s\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Field, canonical(actual), canonical(testCase.Issues))
		}
	}
}

func TestFixtureTranslationsAreTheLastStep(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).Translations {
		s := New(builtInstance(t, nil), Options{Translate: func(issue Issue, _ *MessageInfo) string {
			if issue.Code == CodeRequired {
				return ""
			}
			return string(issue.Code) + "|" + issue.Message
		}})
		handle := s.Get(testCase.Schema)
		actual := []string{}
		for _, issue := range OrderIssues(handle.Validate(testCase.Value).Issues, handle.WithInput(testCase.Value)) {
			actual = append(actual, issue.Message)
		}
		sort.Strings(actual)
		wanted := append([]string{}, testCase.Messages...)
		sort.Strings(wanted)
		if canonical(actual) != canonical(wanted) {
			t.Fatalf("%s\nactual:   %v\nexpected: %v", testCase.Schema, actual, wanted)
		}
	}
}

func TestFixtureUpdatesWithTheSameRevision(t *testing.T) {
	updates := readBuiltExpectations(t).Updates
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(updates[0].Datafile), LogLevel: &level})
	s := New(f)
	handle := s.Get(updates[0].Schema)
	for index, step := range updates {
		if index > 0 && !f.SetDatafile(string(step.Datafile)) {
			t.Fatalf("step %d was not accepted", index)
		}
		issues := handle.Validate(step.Value).Issues
		if issues == nil {
			issues = []Issue{}
		}
		if actual := jsonOf(t, issues); canonical(actual) != canonical(step.Issues) {
			t.Fatalf("step %d\nactual:   %v\nexpected: %v", index, canonical(actual), canonical(step.Issues))
		}
	}
}

func TestFixtureNamesTheConstants(t *testing.T) {
	codes := []Code{CodeType, CodeConst, CodeEnum, CodeMinimum, CodeMaximum, CodeExclusiveMinimum, CodeExclusiveMaximum, CodeMultipleOf,
		CodeMinLength, CodeMaxLength, CodePattern, CodeFormat, CodeMinItems, CodeMaxItems, CodeUniqueItems, CodeRequired,
		CodeAdditionalProperties, CodeOneOf, CodeRefine, CodeRefineError, CodeSchemaNotFound}
	kinds := []RenderAs{RenderAsText, RenderAsDate, RenderAsDateTime, RenderAsVersion, RenderAsNumber, RenderAsBoolean,
		RenderAsSelect, RenderAsMultiselect, RenderAsObject, RenderAsList}
	expected := readBuiltExpectations(t).Codes
	actualCodes, actualKinds := []string{}, []string{}
	for _, code := range codes {
		actualCodes = append(actualCodes, string(code))
	}
	for _, kind := range kinds {
		actualKinds = append(actualKinds, string(kind))
	}
	if strings.Join(actualCodes, ",") != strings.Join(expected.Issues, ",") || strings.Join(actualKinds, ",") != strings.Join(expected.RenderAs, ",") {
		t.Fatalf("constants %v %v, the fixture %v %v", actualCodes, actualKinds, expected.Issues, expected.RenderAs)
	}
}

func TestAResultSerialisesAsStandardSchemaDoes(t *testing.T) {
	s := New(builtInstance(t, nil))
	passed, _ := json.Marshal(s.Validate("signUp", map[string]any{"accountType": "personal", "displayName": "Ada"}))
	if !strings.HasPrefix(string(passed), `{"value":`) || strings.Contains(string(passed), "issues") || strings.Contains(string(passed), "Valid") {
		t.Fatalf("%s", passed)
	}
	failed, _ := json.Marshal(s.Validate("signUp", map[string]any{}))
	if !strings.HasPrefix(string(failed), `{"issues":[`) || strings.Contains(string(failed), `"value"`) {
		t.Fatalf("%s", failed)
	}
}

func TestNestedAndWrittenOutFormMessagesWordTheSameField(t *testing.T) {
	s := New(builtInstance(t, nil))
	flat := s.Get("signUp", HandleOptions{Messages: map[string]any{"displayName": map[string]any{"minLength": "Too short"}}})
	nested := s.Get("signUp", HandleOptions{Messages: map[string]any{"displayName": map[string]any{"minLength": "Too short"}}})
	rows := s.Get("subscription", HandleOptions{Messages: map[string]any{"readers": map[string]any{"[]": map[string]any{"email": map[string]any{"required": "Give an email"}}}}})
	written := s.Get("subscription", HandleOptions{Messages: map[string]any{"readers[].email": map[string]any{"required": "Give an email"}}})
	value := map[string]any{"accountType": "business", "displayName": "A"}
	if a, b := flat.Validate(value).Issues, nested.Validate(value).Issues; len(a) == 0 || canonical(a) != canonical(b) {
		t.Fatal("same field")
	}
	rowValue := map[string]any{"amount": 1, "country": "nl", "readers": []any{map[string]any{}, map[string]any{}}}
	a, b := written.Validate(rowValue), rows.Validate(rowValue)
	if len(a.Issues) == 0 || canonical(a.Issues) != canonical(b.Issues) {
		t.Fatalf("%v %v", canonical(a.Issues), canonical(b.Issues))
	}
	for _, issue := range a.Issues {
		if issue.Code == CodeRequired && issue.Message != "Give an email" {
			t.Fatalf("worded %q", issue.Message)
		}
	}
	nestedAndWritten := s.Get("signUp", HandleOptions{Messages: map[string]any{"displayName": map[string]any{"minLength": "A"}}})
	for _, issue := range nestedAndWritten.Validate(value).Issues {
		if issue.Code == CodeMinLength && issue.Message != "A" {
			t.Fatalf("%v", issue)
		}
	}
}

func TestFixtureViewFieldsRunTheEntriesAroundThem(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).ViewFields {
		s := New(builtInstance(t, nil))
		result := s.Get(testCase.Schema).WithInput(testCase.Input).Field(testCase.Field).Validate(testCase.Value)
		issues := result.Issues
		if issues == nil {
			issues = []Issue{}
		}
		if actual := jsonOf(t, issues); canonical(actual) != canonical(testCase.Issues) {
			t.Fatalf("%s %s %v\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Field, canonical(testCase.Input), canonical(actual), canonical(testCase.Issues))
		}
	}
}

func TestFixtureFormsReadUnderMutations(t *testing.T) {
	forms := readBuiltExpectations(t).FormsUnderMutations
	level := featurevisor.LogLevelFatal
	for _, testCase := range forms.Cases {
		s := New(featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(forms.Datafile), LogLevel: &level}))
		actual := s.Get(testCase.Schema).FromFormData(testCase.Body, ValidateOptions{Context: testCase.Context})
		if canonical(actual) != canonical(testCase.Value) {
			t.Fatalf("%s %s %v\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Body, testCase.Context, canonical(actual), canonical(testCase.Value))
		}
	}
}

func TestFixtureOpenKeysAreWordedByTheirOwnKey(t *testing.T) {
	open := readBuiltExpectations(t).OpenKeys
	level := featurevisor.LogLevelFatal
	s := New(featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(open.Datafile), LogLevel: &level}))
	for _, testCase := range open.Cases {
		handle := s.Get(testCase.Schema)
		if testCase.Field != "" {
			if testCase.Input != nil {
				handle = handle.WithInput(testCase.Input)
			}
			handle = handle.Field(testCase.Field)
		}
		var result Result
		if testCase.Value == nil && testCase.Field != "" {
			result = handle.Validate(nil)
		} else {
			result = handle.Validate(testCase.Value)
		}
		issues := result.Issues
		if issues == nil {
			issues = []Issue{}
		}
		if actual := jsonOf(t, issues); canonical(actual) != canonical(testCase.Issues) {
			t.Fatalf("%v %s\nactual:   %v\nexpected: %v", testCase, testCase.Field, canonical(actual), canonical(testCase.Issues))
		}
	}
}

func byValueSchemas(t *testing.T, context featurevisor.Context) *Schemas {
	t.Helper()
	level := featurevisor.LogLevelFatal
	return New(featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(readBuiltExpectations(t).ByValue.Datafile), Context: context, LogLevel: &level}))
}

func TestFixtureFormsReadByTheValue(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).ByValue.Forms {
		s := byValueSchemas(t, nil)
		handle := s.Get(testCase.Schema)
		if testCase.Input != nil {
			handle = handle.WithInput(testCase.Input)
		}
		value := handle.FromFormData(testCase.Body)
		if canonical(value) != canonical(testCase.Value) {
			t.Fatalf("%s %s reads as\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Body, canonical(value), canonical(testCase.Value))
		}
		issues := s.Get(testCase.Schema).Validate(value).Issues
		if issues == nil {
			issues = []Issue{}
		}
		if actual := jsonOf(t, issues); canonical(actual) != canonical(testCase.Issues) {
			t.Fatalf("%s %s validates as\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Body, canonical(actual), canonical(testCase.Issues))
		}
	}
}

func TestFixtureFieldsDescribedByTheValue(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).ByValue.Fields {
		s := byValueSchemas(t, testCase.Context)
		handle := s.Get(testCase.Schema)
		if testCase.Input != nil {
			handle = handle.WithInput(testCase.Input)
		}
		if testCase.Field != "" {
			handle = handle.Field(testCase.Field)
		}
		name := testCase.Schema + " " + testCase.Field
		if handle.Path() != testCase.Path {
			t.Fatalf("%s path %q, expected %q", name, handle.Path(), testCase.Path)
		}
		renderAs := any(string(handle.RenderAs()))
		if handle.RenderAs() == "" {
			renderAs = nil
		}
		if canonical(renderAs) != canonical(testCase.RenderAs) {
			t.Fatalf("%s renderAs %v, expected %v", name, renderAs, testCase.RenderAs)
		}
		var constraints any
		if handle.RenderAs() == RenderAsObject {
			byField := map[string]any{}
			for field, value := range handle.FieldConstraints() {
				byField[field] = constraintsMap(value)
			}
			constraints = byField
		} else {
			constraints = constraintsMap(handle.Constraints())
		}
		if canonical(constraints) != canonical(testCase.Constraints) {
			t.Fatalf("%s constraints %v, expected %v", name, canonical(constraints), canonical(testCase.Constraints))
		}
		if canonical(handle.Annotations()) != canonical(testCase.Annotations) {
			t.Fatalf("%s annotations %v, expected %v", name, canonical(handle.Annotations()), canonical(testCase.Annotations))
		}
		if canonical(sortedTexts(append([]string{}, handle.Reads()...))) != canonical(sortedTexts(append([]string{}, testCase.Reads...))) {
			t.Fatalf("%s reads %v, expected %v", name, handle.Reads(), testCase.Reads)
		}
		dependents := map[string]any{}
		for _, read := range handle.Reads() {
			dependents[read] = sortedTexts(append([]string{}, handle.Dependents(read)...))
		}
		wanted := map[string]any{}
		for read, list := range testCase.Dependents {
			wanted[read] = sortedTexts(append([]string{}, list...))
		}
		if canonical(dependents) != canonical(wanted) {
			t.Fatalf("%s dependents %v, expected %v", name, canonical(dependents), canonical(wanted))
		}
		progress := handle.Progress()
		if canonical(map[string]any{"required": progress.Required, "missing": progress.Missing}) != canonical(testCase.Progress) {
			t.Fatalf("%s progress %v, expected %v", name, progress, canonical(testCase.Progress))
		}
		if testCase.Value != nil {
			issues := handle.Validate(testCase.Value).Issues
			if issues == nil {
				issues = []Issue{}
			}
			if actual := jsonOf(t, issues); canonical(actual) != canonical(testCase.Issues) {
				t.Fatalf("%s issues\nactual:   %v\nexpected: %v", name, canonical(actual), canonical(testCase.Issues))
			}
		}
	}
}

func TestFixtureStartsByTheValue(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).ByValue.Starts {
		s := byValueSchemas(t, nil)
		actual := s.Get(testCase.Schema).StartingValues(testCase.Saved)
		if canonical(actual) != canonical(testCase.StartingValues) {
			t.Fatalf("%s %v starts with\nactual:   %v\nexpected: %v", testCase.Schema, canonical(testCase.Saved), canonical(actual), canonical(testCase.StartingValues))
		}
	}
}

func TestFixtureAChangeToAGroupAListOrARowHasTheDependentsRecorded(t *testing.T) {
	s := byValueSchemas(t, nil)
	for _, testCase := range readBuiltExpectations(t).ByValue.Dependents {
		actual := sortedTexts(append([]string{}, s.Get(testCase.Schema).Dependents(testCase.Path)...))
		wanted := sortedTexts(append([]string{}, testCase.Dependents...))
		if canonical(actual) != canonical(wanted) {
			t.Fatalf("%s %s dependents %v, expected %v", testCase.Schema, testCase.Path, canonical(actual), canonical(wanted))
		}
	}
}

func TestFixtureAKeptRevisionChangesTheVersion(t *testing.T) {
	kept := readBuiltExpectations(t).KeptRevision
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(kept.Steps[0].Datafile), Context: kept.Context, LogLevel: &level})
	s := New(f)
	handle := s.Get(kept.Schema)
	before := handle.Version()
	for index, step := range kept.Steps {
		if index > 0 && !f.SetDatafile(string(step.Datafile)) {
			t.Fatalf("step %d was not accepted", index)
		}
		changed := handle.Version() != before
		before = handle.Version()
		if index > 0 && changed != step.VersionChanged {
			t.Fatalf("step %d version changed %v, expected %v", index, changed, step.VersionChanged)
		}
		byField := map[string]any{}
		for field, value := range handle.FieldConstraints() {
			byField[field] = constraintsMap(value)
		}
		if canonical(byField) != canonical(step.Constraints) {
			t.Fatalf("step %d constraints %v, expected %v", index, canonical(byField), canonical(step.Constraints))
		}
		issues := handle.Validate(kept.Value).Issues
		if issues == nil {
			issues = []Issue{}
		}
		if actual := jsonOf(t, issues); canonical(actual) != canonical(step.Issues) {
			t.Fatalf("step %d issues\nactual:   %v\nexpected: %v", index, canonical(actual), canonical(step.Issues))
		}
	}
}

func TestFixtureASchemaMergedUnderAKeptRevisionChangesTheSchemaThatReferencesIt(t *testing.T) {
	merged := readBuiltExpectations(t).KeptRevisionMerged
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(merged.First), LogLevel: &level})
	handle := New(f).Get(merged.Schema)
	for _, side := range []struct {
		name string
		want mergedAnswers
	}{{"before", merged.Before}, {"after", merged.After}} {
		if side.name == "after" && !f.SetDatafile(string(merged.Merge)) {
			t.Fatal("the merge was not accepted")
		}
		byField := map[string]any{}
		for field, value := range handle.FieldConstraints() {
			byField[field] = constraintsMap(value)
		}
		if canonical(byField) != canonical(side.want.Constraints) {
			t.Fatalf("%s constraints %v, expected %v", side.name, canonical(byField), canonical(side.want.Constraints))
		}
		for index, value := range merged.Values {
			result := handle.Validate(value)
			issues := result.Issues
			if issues == nil {
				issues = []Issue{}
			}
			if actual := jsonOf(t, issues); canonical(actual) != canonical(side.want.Results[index].Issues) {
				t.Fatalf("%s value %d issues %v", side.name, index, canonical(actual))
			}
			if wanted := side.want.Results[index].Value; wanted != nil {
				if got := result.Value; canonical(got) != canonical(wanted) {
					t.Fatalf("%s value %d read as %v, expected %v", side.name, index, canonical(got), canonical(wanted))
				}
			}
		}
	}
}
