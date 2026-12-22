package schemas

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const readingSchemas = `{
  "profile": {"hash": "p1", "type": "object", "required": ["name"], "properties": {
    "name": {"type": "string", "trim": true, "minLength": 2, "annotations": {"title": "Name"}},
    "nickname": {"type": "string", "blank": "absent", "minLength": 2},
    "age": {"type": "number", "blank": "absent"},
    "token": {"type": "string", "excluded": true},
    "tags": {"type": "array", "items": {"type": "string", "trim": true}}
  }}
}`

type profile struct {
	Name     string   `json:"name"`
	Nickname string   `json:"nickname,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

func readingInstance(t *testing.T, schemas string, context featurevisor.Context) (*featurevisor.Featurevisor, *Schemas) {
	t.Helper()
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: testDatafile("1", schemas), Context: context, LogLevel: &level})
	t.Cleanup(f.Close)
	return f, New(f)
}

func TestAValueTheRulesReadAsItIsComesBackAsGiven(t *testing.T) {
	_, s := readingInstance(t, readingSchemas, nil)
	given := profile{Name: "Ada", Tags: []string{"a"}}
	result := s.Validate("profile", given)
	if !result.Valid() {
		t.Fatalf("issues %v", result.Issues)
	}
	if got, isStruct := result.Value.(profile); !isStruct || !reflect.DeepEqual(got, given) {
		t.Fatalf("a request struct comes back as it was given, got %#v", result.Value)
	}
	value, err := s.Parse("profile", given)
	if _, isStruct := value.(profile); err != nil || !isStruct {
		t.Fatalf("parse %#v %v", value, err)
	}
	plain := map[string]any{"name": "Ada"}
	if result := s.Validate("profile", plain); !identical(result.Value, plain) {
		t.Fatalf("a map they read as it is comes back itself")
	}
}

func TestAValueTheRulesChangeComesBackAsMapsAndTheValueGivenNeverChanges(t *testing.T) {
	_, s := readingInstance(t, readingSchemas, nil)
	given := map[string]any{"name": " Ada ", "nickname": "  ", "token": "x", "tags": []any{" a ", "b"}}
	before, _ := json.Marshal(given)
	result := s.Validate("profile", given)
	if !result.Valid() {
		t.Fatalf("issues %v", result.Issues)
	}
	want := map[string]any{"name": "Ada", "tags": []any{"a", "b"}}
	if canonical(result.Value) != canonical(want) {
		t.Fatalf("value %v", canonical(result.Value))
	}
	if after, _ := json.Marshal(given); string(after) != string(before) {
		t.Fatalf("the value given changed to %s", after)
	}
	// A struct they change comes back as the maps the package works with.
	changed, err := s.Parse("profile", profile{Name: " Ada ", Nickname: " "})
	if err != nil || canonical(changed) != canonical(map[string]any{"name": "Ada"}) {
		t.Fatalf("parse %v %v", canonical(changed), err)
	}
	view := s.Get("profile").WithInput(given)
	if canonical(view.Payload()) != canonical(want) || !view.Field("token").Excluded() || view.Field("name").Excluded() {
		t.Fatalf("payload %v", canonical(view.Payload()))
	}
	if canonical(view.Field("name").Payload()) != `"Ada"` || view.Field("nickname").Payload() != nil {
		t.Fatalf("a field's payload is its part, or nothing")
	}
}

func TestANumberThatIsNotOneIsBlank(t *testing.T) {
	_, s := readingInstance(t, readingSchemas, nil)
	result := s.Validate("profile", map[string]any{"name": "Ada", "age": math.NaN()})
	if !result.Valid() || canonical(result.Value) != canonical(map[string]any{"name": "Ada"}) {
		t.Fatalf("NaN is blank %v %v", result.Issues, result.Value)
	}
	if issues := s.Validate("profile", map[string]any{"name": " ", "age": math.NaN()}).Issues; len(issues) != 1 || issues[0].Code != CodeMinLength {
		t.Fatalf("a name of white space left empty is a value, and short %v", issues)
	}
}

func TestWhiteSpaceIsWhatJavaScriptTrims(t *testing.T) {
	_, s := readingInstance(t, `{"line": {"hash": "l", "type": "string", "trim": true}}`, nil)
	// U+FEFF is white space to JavaScript and not to Go, and U+0085 the other way round.
	if got := s.Validate("line", "\ufeff\u00a0\u2003 x \u3000\ufeff").Value; got != "x" {
		t.Fatalf("trimmed %q", got)
	}
	if got := s.Validate("line", "\u0085x\u0085").Value; got != "\u0085x\u0085" {
		t.Fatalf("U+0085 is not white space %q", got)
	}
}

const variantSchemas = `{
  "payment": {"hash": "pay", "type": "object", "required": ["amount"], "properties": {"amount": {"type": "integer", "minimum": 1}},
    "oneOf": [
      {"type": "object", "properties": {"method": {"const": "card"}, "cardToken": {"type": "string"}}, "required": ["cardToken"]},
      {"type": "object", "properties": {"method": {"const": "bank"}, "iban": {"type": "string", "minLength": 4}}, "required": ["iban"]}
    ]}
}`

func TestVariantsAreOneObjectForAValueAndTheOtherBranchesFieldsAreLeftOut(t *testing.T) {
	_, s := readingInstance(t, variantSchemas, nil)
	if issues := s.Validate("payment", map[string]any{"amount": 5}).Issues; len(issues) != 1 || issues[0].Code != CodeRequired || !reflect.DeepEqual(issues[0].Path, []any{"method"}) {
		t.Fatalf("the missing choice is required %v", issues)
	}
	if issues := s.Validate("payment", map[string]any{"amount": 5, "method": "cash"}).Issues; len(issues) != 1 || issues[0].Code != CodeEnum {
		t.Fatalf("an unknown choice is an enum issue %v", issues)
	}
	bank := map[string]any{"amount": 5, "method": "bank", "iban": "NL12", "cardToken": "left over"}
	result := s.Validate("payment", bank)
	if !result.Valid() || canonical(result.Value) != canonical(map[string]any{"amount": 5, "method": "bank", "iban": "NL12"}) {
		t.Fatalf("bank %v %v", result.Issues, canonical(result.Value))
	}
	view := s.Get("payment").WithInput(map[string]any{"method": "bank"})
	if !view.Field("cardToken").Excluded() || view.Field("iban").Excluded() {
		t.Fatalf("a field of another variant does not apply")
	}
	// Before a variant is chosen, only the shared fields and what tells variants apart are there.
	if keys := s.Get("payment").fieldKeys(); !reflect.DeepEqual(keys, []string{"amount", "method"}) {
		t.Fatalf("keys %v", keys)
	}
	if dependents := sortedTexts(s.Get("payment").Dependents("method")); !reflect.DeepEqual(dependents, []string{"cardToken", "iban"}) {
		t.Fatalf("dependents of what tells variants apart %v", dependents)
	}
}

const overrideSchemas = `{
  "contact": {"hash": "c1", "type": "object", "properties": {"kind": {"type": "string", "enum": ["email", "phone"]}}},
  "trip": {"hash": "t1", "type": "object", "properties": {"guest": {"schema": "contact"}, "other": {"schema": "contact"}},
    "mutations": [{"key": "mail", "conditions": "*", "operations": [{"op": "set", "path": ["properties", "guest", "properties", "kind", "enum"], "value": ["email"]}]}]}
}`

func TestAMutationPastAReferenceChangesThatUseAlone(t *testing.T) {
	_, s := readingInstance(t, overrideSchemas, nil)
	issues := s.Validate("trip", map[string]any{"guest": map[string]any{"kind": "phone"}, "other": map[string]any{"kind": "phone"}}).Issues
	if len(issues) != 1 || !reflect.DeepEqual(issues[0].Path, []any{"guest", "kind"}) || issues[0].Mutation != "mail" {
		t.Fatalf("issues %v", issues)
	}
	if got := s.Get("trip").Field("guest.kind").Options(); len(got) != 1 {
		t.Fatalf("a form describes the use with the change %v", got)
	}
	if got := s.Get("trip").Field("other.kind").Options(); len(got) != 2 {
		t.Fatalf("another use stays as it is %v", got)
	}
}

const keywordSchemas = `{
  "order": {"hash": "o1", "type": "object", "properties": {
    "total": {"type": "integer", "maximum": {"variable": "orderLimit", "ifMissing": {"value": 100}}},
    "city": {"type": "string", "enum": {"lookup": {"table": {"nl": ["Delft", "Utrecht"]}}, "key": {"input": "country"}, "ifMissing": "skip"}},
    "country": {"type": "string"},
    "age": {"type": "integer", "minimum": {"attribute": "minimumAge"}}}}
}`

func TestKeywordsReadAVariableATableAndAnAttribute(t *testing.T) {
	level := featurevisor.LogLevelFatal
	var mutex sync.Mutex
	codes := []string{}
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{},"variables":{"orderLimit":{"type":"integer","defaultValue":50}},"schemas":` + keywordSchemas + `}`,
		Context:  featurevisor.Context{"minimumAge": 18}, LogLevel: &level,
		OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
			mutex.Lock()
			codes = append(codes, diagnostic.Code)
			mutex.Unlock()
		},
	})
	t.Cleanup(f.Close)
	s := New(f)
	if issues := s.Validate("order", map[string]any{"total": 60, "age": 17}).Issues; len(issues) != 2 {
		t.Fatalf("a limit from a variable and one from an attribute %v", issues)
	}
	if issues := s.Validate("order", map[string]any{"total": 50, "age": 18}).Issues; len(issues) != 0 {
		t.Fatalf("at the limits %v", issues)
	}
	if issues := s.Validate("order", map[string]any{"country": "nl", "city": "Amsterdam"}).Issues; len(issues) != 1 || issues[0].Code != CodeEnum {
		t.Fatalf("a table %v", issues)
	}
	if issues := s.Validate("order", map[string]any{"country": "be", "city": "Gent"}).Issues; len(issues) != 0 {
		t.Fatalf("a key the table lacks skips the keyword %v", issues)
	}
	// A description reads them too, and follows the context.
	field := s.Get("order").WithInput(map[string]any{"country": "nl"}).Field("city")
	if got := optionsList(field.Options()); len(got) != 2 {
		t.Fatalf("options %v", got)
	}
	f.SetContext(featurevisor.Context{"minimumAge": 21})
	if got := s.Get("order").Field("age").Constraints(); got.Min == nil || *got.Min != 21 {
		t.Fatalf("a bound that follows the context %v", got)
	}
}

func TestAHandleSaysWhenToValidateAgain(t *testing.T) {
	f, s := readingInstance(t, keywordSchemas, featurevisor.Context{"minimumAge": 18})
	view := s.Get("order").WithInput(map[string]any{"age": 17})
	before := view.Version()
	if view.Hash() != "o1" || s.Get("nothing").Hash() != "" {
		t.Fatalf("hash %q", view.Hash())
	}
	f.SetContext(featurevisor.Context{"minimumAge": 21})
	if view.Version() == before {
		t.Fatalf("the context its keywords read changed, and its version did not")
	}
	plain := s.Get("order")
	if text := plain.Version(); text == "" || strings.Contains(text, "21") {
		t.Fatalf("a version holds no context in clear: %q", text)
	}
	// A context that changes nothing the rules read keeps the version.
	kept := plain.Version()
	f.SetContext(featurevisor.Context{"locale": "nl"})
	if plain.Version() != kept {
		t.Fatal("an attribute nothing reads changed the version")
	}
}

const formSchemas = `{
  "signup": {"hash": "s1", "type": "object", "required": ["email", "kind"], "properties": {
    "email": {"type": "string", "annotations": {"title": "Email", "default": "a@b.co"}},
    "kind": {"type": "string", "enum": ["personal", "business"], "annotations": {"default": "personal"}},
    "company": {"type": "string", "excluded": true},
    "newsletter": {"type": "boolean"},
    "guests": {"type": "array", "items": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}}},
    "amount": {"type": "integer"}},
    "dependentRequired": {"email": ["company"]},
    "mutations": [{"key": "business", "conditions": [{"input": "kind", "operator": "equals", "value": "business"}],
      "operations": [{"op": "set", "path": ["properties", "company", "excluded"], "value": false}, {"op": "appendUnique", "path": ["required"], "value": "company"}]}]}
}`

func TestAFormStartsWithSavedValuesAndDefaults(t *testing.T) {
	_, s := readingInstance(t, formSchemas, nil)
	handle := s.Get("signup")
	if got := handle.StartingValues(nil); canonical(got) != canonical(map[string]any{"email": "a@b.co", "kind": "personal"}) {
		t.Fatalf("defaults %v", canonical(got))
	}
	saved := map[string]any{"id": 7, "kind": nil, "email": "x@y.z", "company": "Acme", "guests": []any{map[string]any{"id": 1, "name": "A"}, map[string]any{}}}
	before := canonical(saved)
	got := handle.StartingValues(saved)
	want := map[string]any{"email": "x@y.z", "company": "Acme", "guests": []any{map[string]any{"name": "A"}, map[string]any{}}}
	if canonical(got) != canonical(want) {
		t.Fatalf("saved %v", canonical(got))
	}
	if canonical(saved) != before {
		t.Fatalf("the saved record changed")
	}
	if got := s.Get("nothing").StartingValues(map[string]any{"a": 1}); !reflect.DeepEqual(got, map[string]any{}) {
		t.Fatalf("a schema the datafile lacks gives an empty object, got %v", got)
	}
}

func TestAViewSaysWhatIsRequiredMissingAndWhatChangesWhat(t *testing.T) {
	_, s := readingInstance(t, formSchemas, nil)
	view := s.Get("signup").WithInput(map[string]any{"kind": "business", "email": "a@b.co", "guests": []any{map[string]any{}}})
	progress := view.Progress()
	if canonical(sortedTexts(append([]string{}, progress.Required...))) != canonical([]string{"company", "email", "guests.0.name", "kind"}) ||
		canonical(sortedTexts(append([]string{}, progress.Missing...))) != canonical([]string{"company", "guests.0.name"}) {
		t.Fatalf("progress %v", progress)
	}
	if got := sortedTexts(s.Get("signup").Dependents("kind")); !reflect.DeepEqual(got, []string{"company"}) {
		t.Fatalf("dependents of kind %v", got)
	}
	if got := sortedTexts(s.Get("signup").Dependents("email")); !reflect.DeepEqual(got, []string{"company"}) {
		t.Fatalf("dependents of email %v", got)
	}
	if got := s.Get("signup").Dependents("guests.2.name"); len(got) != 0 {
		t.Fatalf("dependents %v", got)
	}
	// No view, no input: what the value itself requires, all missing.
	plain := s.Get("signup").Progress()
	if !reflect.DeepEqual(plain.Required, []string{"email", "kind"}) || !reflect.DeepEqual(plain.Missing, plain.Required) {
		t.Fatalf("progress %v", plain)
	}
}

func TestAFormPostedByABrowserReadsByTheTypesOfItsFields(t *testing.T) {
	_, s := readingInstance(t, formSchemas, nil)
	data := url.Values{
		"email":         {"a@b.co"},
		"kind":          {"business"},
		"amount":        {" 12 "},
		"guests.1.name": {"B"},
		"guests.0.name": {""},
		"unknown":       {"x"},
	}
	got := s.Get("signup").FromFormData(data)
	want := map[string]any{"email": "a@b.co", "kind": "business", "amount": 12.0, "newsletter": false, "guests": []any{map[string]any{}, map[string]any{"name": "B"}}}
	if canonical(got) != canonical(want) {
		t.Fatalf("form %v", canonical(got))
	}
	// An ID too long for a number stays text, which the rules refuse, rather than becoming another number.
	if got := s.Get("signup").FromFormData(url.Values{"amount": {"12345678901234567890"}}); canonical(child(got, "amount")) != `"12345678901234567890"` {
		t.Fatalf("amount %v", canonical(got))
	}
	// Rows are numbered from 0 in index order, so a far index fills no millions of rows.
	if got := s.Get("signup").FromFormData(url.Values{"guests.5000000.name": {"x"}, "email": {"a"}}); canonical(child(got, "guests")) != `[{"name":"x"}]` {
		t.Fatalf("rows %v", canonical(got))
	}
}

func TestIssuesAreOrderedAsTheFormIs(t *testing.T) {
	_, s := readingInstance(t, formSchemas, nil)
	handle := s.Get("signup")
	issues := []Issue{
		{Path: []any{"zzz"}, Code: CodeType}, {Path: []any{"guests", 1, "name"}, Code: CodeRequired}, {Path: []any{"kind"}, Code: CodeEnum},
		{Path: []any{"guests", 0, "name"}, Code: CodeRequired}, {Path: []any{}, Code: CodeOneOf}, {Path: []any{"email"}, Code: CodeRequired},
		{Path: []any{"guests"}, Code: CodeMinItems}, {Path: []any{"aaa"}, Code: CodeType},
	}
	ordered := OrderIssues(issues, handle)
	got := []string{}
	for _, issue := range ordered {
		got = append(got, issue.Field()+":"+string(issue.Code))
	}
	if len(got) != len(issues) {
		t.Fatalf("lost issues %v", got)
	}
	positions := map[string]int{}
	for index, text := range got {
		positions[text] = index
	}
	if positions[":oneOf"] != 0 || positions["email:required"] > positions["guests:minItems"] || positions["guests:minItems"] > positions["guests.0.name:required"] ||
		positions["guests.0.name:required"] > positions["guests.1.name:required"] || positions["guests.1.name:required"] > positions["kind:enum"] ||
		positions["kind:enum"] > positions["zzz:type"] || positions["zzz:type"] > positions["aaa:type"] {
		t.Fatalf("order %v", got)
	}
	// Issues at one place keep the order they came in.
	same := OrderIssues([]Issue{{Path: []any{"email"}, Code: CodeRequired}, {Path: []any{"email"}, Code: CodeMinLength}}, handle)
	if same[0].Code != CodeRequired || same[1].Code != CodeMinLength {
		t.Fatalf("same place %v", same)
	}
}

func TestViewsAreSafeFromManyGoroutines(t *testing.T) {
	_, s := readingInstance(t, formSchemas, nil)
	view := s.Get("signup").WithInput(map[string]any{"kind": "business", "email": " a "})
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for round := 0; round < 50; round++ {
				view.Field("company").Excluded()
				view.Progress()
				view.Payload()
				view.Field("email").Validate("x")
				view.Dependents("kind")
				view.StartingValues(nil)
				s.Get("signup").FromFormData(url.Values{"kind": {"business"}})
			}
		}()
	}
	group.Wait()
}

func TestWhatANodeCachesIsBoundedAcrossDatafiles(t *testing.T) {
	f, s := readingInstance(t, overrideSchemas, nil)
	value := map[string]any{"guest": map[string]any{"kind": "phone"}}
	s.Validate("trip", value)
	s.Get("trip").WithInput(value).Field("guest.kind").Options()
	size := func() int {
		s.store.mu.Lock()
		defer s.store.mu.Unlock()
		return len(s.store.mutated.current) + len(s.store.uses.current) + len(s.store.known.current) + len(s.store.compiled.current)
	}
	if size() == 0 {
		t.Fatal("nothing was kept")
	}
	f.SetDatafile(`{"schemaVersion":"4","revision":"2","segments":{},"features":{},"variables":{}}`)
	f.SetDatafile(`{"schemaVersion":"4","revision":"3","segments":{},"features":{},"variables":{}}`)
	if size() != 0 {
		t.Fatalf("what two datafiles leave unused stays: %d", size())
	}
}

func TestAValueNestedBeyondAnyLimitIsNotWalkedToItsEnd(t *testing.T) {
	_, s := readingInstance(t, `{"rows": {"hash": "r", "type": "array", "uniqueItems": true}}`, nil)
	var deep any = "x"
	for index := 0; index < 5*maxValueDepth; index++ {
		deep = []any{deep}
	}
	// The items are lists, which this schema refuses, and finding that must not run out of stack.
	if issues := s.Validate("rows", []any{deep, deep}).Issues; len(issues) == 0 {
		t.Fatal("two deep lists are the same item twice")
	}
}

func TestChecksInCodeSeeWhatTheRulesRead(t *testing.T) {
	_, s := readingInstance(t, `{"form": {"hash": "f", "type": "object", "required": ["name"], "properties": {
	  "name": {"type": "string", "trim": true, "minLength": 2},
	  "nick": {"type": "string", "blank": "absent"},
	  "secret": {"type": "string", "excluded": true},
	  "age": {"type": "integer", "blank": "absent"}}}}`, nil)
	var mutex sync.Mutex
	seen := []string{}
	note := func(name string) func(ctx context.Context, value any, info CheckInfo) (bool, error) {
		return func(_ context.Context, value any, info CheckInfo) (bool, error) {
			mutex.Lock()
			seen = append(seen, name+" "+canonical(value)+" "+canonical(info.Input))
			mutex.Unlock()
			return name != "whole" || canonical(value) == `{"name":"Ada"}`, nil
		}
	}
	handle := s.Get("form", HandleOptions{Refine: []Refinement{
		{Key: "name", Path: "name", Check: note("name")}, {Key: "nick", Path: "nick", Check: note("nick")},
		{Key: "secret", Path: "secret", Check: note("secret")}, {Key: "whole", Check: note("whole")},
	}})
	result := handle.Validate(map[string]any{"name": " Ada ", "nick": "  ", "secret": "x", "age": ""})
	sort.Strings(seen)
	want := []string{`name "Ada" {"name":"Ada"}`, `whole {"name":"Ada"} {"name":"Ada"}`}
	if !result.Valid() || !reflect.DeepEqual(seen, want) || canonical(result.Value) != `{"name":"Ada"}` {
		t.Fatalf("seen %v issues %v value %v", seen, result.Issues, canonical(result.Value))
	}
	seen = nil
	view := handle.WithInput(map[string]any{"name": " Ada ", "nick": "", "secret": "x"})
	if issues := view.Field("name").Validate(" B ").Issues; len(issues) != 1 || issues[0].Code != CodeMinLength || len(seen) != 0 {
		t.Fatalf("a field read as the rules read it %v %v", issues, seen)
	}
	if !view.Field("nick").Validate("").Valid() || !view.Field("secret").Validate("x").Valid() || len(seen) != 0 {
		t.Fatalf("a blank field and an excluded one run no check %v", seen)
	}
}

func TestAFormStartsOneLevelDeepInASchemaThatComesBackToItself(t *testing.T) {
	_, s := readingInstance(t, `{"tree": {"hash": "t", "type": "object", "required": ["name"], "properties": {
	  "name": {"type": "string", "annotations": {"default": "node"}},
	  "child": {"schema": "tree"},
	  "children": {"type": "array", "items": {"schema": "tree"}},
	  "meta": {"type": "object", "properties": {"note": {"type": "string", "annotations": {"default": "n"}}}, "annotations": {"default": {"note": "set", "more": {"schema": "x"}}}}}}}`, nil)
	tree := s.Get("tree")
	// Where nothing is saved it starts no deeper than once, and a default's own content is left as written.
	if got := canonical(tree.StartingValues(nil)); got != `{"meta":{"note":"set"},"name":"node"}` {
		t.Fatalf("starts with %v", got)
	}
	saved := map[string]any{"name": "a", "child": map[string]any{"child": map[string]any{"name": "c"}}, "children": []any{map[string]any{}, map[string]any{"name": "z", "children": []any{map[string]any{}}}, nil}}
	want := `{"child":{"child":{"meta":{"note":"set"},"name":"c"},"meta":{"note":"set"},"name":"node"},"children":[{"meta":{"note":"set"},"name":"node"},` +
		`{"children":[{"meta":{"note":"set"},"name":"node"}],"meta":{"note":"set"},"name":"z"},null],"meta":{"note":"set"},"name":"a"}`
	if got := canonical(tree.StartingValues(saved)); got != want {
		t.Fatalf("saved %v", got)
	}
	// What is saved is followed as far as validating follows it, and no further.
	var deep any = map[string]any{"name": "leaf"}
	for index := 0; index < 3*maxReferenceDepth; index++ {
		deep = map[string]any{"name": "n", "child": deep}
	}
	if started, isObject := tree.StartingValues(deep).(map[string]any); !isObject || started["name"] != "n" {
		t.Fatalf("a deep record %v", started)
	}
}

func TestAPathThroughANullableSchemaThatReferencesItselfEnds(t *testing.T) {
	_, s := readingInstance(t, `{"a": {"hash": "a", "oneOf": [{"schema": "a"}, {"const": null}]},
	  "form": {"hash": "f", "type": "object", "properties": {"x": {"schema": "a"}}}}`, nil)
	// Lint rejects it, and a datafile it never saw can hold it. JavaScript's walk never ends.
	if issues := s.Get("form").Field("x.y").Validate(1).Issues; len(issues) != 1 || issues[0].Code != CodeSchemaNotFound {
		t.Fatalf("issues %v", issues)
	}
	if s.Get("form").Validate(map[string]any{"x": 1}).Valid() {
		t.Fatal("a value no branch takes")
	}
}

func TestASchemaThatIsAVariantOfItselfEnds(t *testing.T) {
	_, s := readingInstance(t, `{"a": {"hash": "a", "type": "object", "properties": {"kind": {"const": "x"}},
	  "oneOf": [{"schema": "a"}, {"type": "object", "properties": {"kind": {"const": "y"}}}]}}`, nil)
	for _, value := range []any{map[string]any{"kind": "x"}, map[string]any{"kind": "y"}, map[string]any{}} {
		s.Validate("a", value)
		view := s.Get("a").WithInput(value)
		view.Progress()
		view.Fields()
		view.Reads()
		view.Dependents("kind")
		view.StartingValues(value)
		view.FromFormData(url.Values{"kind": {"x"}})
		view.Field("kind").Options()
		view.Excluded()
		view.Payload()
	}
}

func TestSchemasThatReferenceThemselvesNeverRunOutOfStack(t *testing.T) {
	// Lint rejects every one, and a datafile it never saw can hold them. A walk that never ends cannot be recovered in Go.
	for name, schemas := range map[string]string{
		"itself":      `{"a": {"hash": "a", "schema": "a"}}`,
		"each other":  `{"a": {"hash": "a", "oneOf": [{"schema": "b"}, {"type": "string"}]}, "b": {"hash": "b", "oneOf": [{"schema": "a"}, {"type": "number"}]}}`,
		"a property":  `{"a": {"hash": "a", "type": "object", "properties": {"x": {"schema": "a"}, "k": {"const": "x"}}}}`,
		"a nullable":  `{"a": {"hash": "a", "oneOf": [{"schema": "a"}, {"const": null}]}}`,
		"a mutation":  `{"a": {"hash": "a", "type": "object", "properties": {"x": {"type": "string"}}, "mutations": [{"key": "m", "conditions": "*", "operations": [{"op": "set", "path": ["properties", "x"], "value": {"schema": "a"}}]}]}}`,
		"an override": `{"b": {"hash": "b", "type": "object", "properties": {"y": {"type": "string"}}}, "a": {"hash": "a", "type": "object", "properties": {"x": {"schema": "b"}}, "mutations": [{"key": "m", "conditions": "*", "operations": [{"op": "set", "path": ["properties", "x", "properties", "y"], "value": {"schema": "a"}}]}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, s := readingInstance(t, schemas, nil)
			for _, value := range []any{nil, map[string]any{}, map[string]any{"x": map[string]any{"x": "y"}, "k": "x"}, []any{1, "a"}, "text"} {
				for _, handle := range []*Handle{s.Get("a"), s.Get("a").WithInput(value), s.Get("a").Field("x"), s.Get("a").WithInput(value).Field("x.y")} {
					handle.Validate(value)
					handle.Progress()
					handle.Fields()
					handle.Reads()
					handle.Dependents("x")
					handle.StartingValues(value)
					handle.FromFormData(url.Values{"x.y": {"1"}, "k": {"x"}})
					handle.Excluded()
					handle.Payload()
					handle.Constraints()
					handle.Options()
					handle.RenderAs()
					handle.Annotations()
				}
			}
		})
	}
}

func TestEveryMemberOfAHandleIsSafeBesideTheOthersWhileTheDatafileChanges(t *testing.T) {
	f, s := readingInstance(t, formSchemas, nil)
	view := s.Get("signup").WithInput(map[string]any{"kind": "business", "email": " a "})
	var group sync.WaitGroup
	stop := make(chan struct{})
	group.Add(1)
	go func() {
		defer group.Done()
		for round := 0; ; round++ {
			select {
			case <-stop:
				return
			default:
			}
			f.SetDatafile(testDatafile(fmt.Sprint(round+2), formSchemas))
			f.SetContext(featurevisor.Context{"round": round})
		}
	}()
	var workers sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		workers.Add(1)
		go func(worker int) {
			defer workers.Done()
			for round := 0; round < 40; round++ {
				switch (worker + round) % 8 {
				case 0:
					view.FromFormData(url.Values{"kind": {"business"}})
				case 1:
					view.Reads()
				case 2:
					view.Fields()
				case 3:
					view.Dependents("kind")
				case 4:
					view.Payload()
					view.Progress()
				case 5:
					view.Field("email").Constraints()
				case 6:
					view.Field("email").Validate("x")
				case 7:
					view.Annotations()
					view.Excluded()
				}
			}
		}(worker)
	}
	workers.Wait()
	close(stop)
	group.Wait()
}

func TestAValueNestedBeyondWhatCanBeWalkedFailsClosed(t *testing.T) {
	_, s := readingInstance(t, `{"any": {"hash": "a", "type": "object"}}`, nil)
	var deep any = "x"
	for index := 0; index < 1000000; index++ {
		deep = []any{deep}
	}
	result := s.Validate("any", map[string]any{"a": deep})
	if result.Valid() || result.Issues[0].Code != CodeRefineError {
		t.Fatalf("a deep value %v", result.Issues)
	}
	// A value deeper than the quick walk goes, and no deeper than it allows, is still read.
	var nested any = "x"
	for index := 0; index < 5000; index++ {
		nested = []any{nested}
	}
	if result := s.Validate("any", map[string]any{"a": nested}); len(result.Issues) != 1 || result.Issues[0].Code != CodeType {
		t.Fatalf("a nested value %v", result.Issues)
	}
}

func TestAHandleKeepsABoundedNumberOfFieldHandles(t *testing.T) {
	_, s := readingInstance(t, `{"form": {"hash": "f", "type": "array", "items": {"type": "string"}}}`, nil)
	handle := s.Get("form")
	for index := 0; index < 5*maxFieldHandles; index++ {
		handle.Field(fmt.Sprint(index))
	}
	handle.mu.Lock()
	kept := len(handle.handles)
	handle.mu.Unlock()
	if kept > maxFieldHandles {
		t.Fatalf("%d field handles kept", kept)
	}
}

func TestTextThatIsNotUTF8MatchesNoPatternAndCountsEachByteOnce(t *testing.T) {
	_, s := readingInstance(t, `{"text": {"hash": "t", "type": "string", "pattern": ".*", "maxLength": 3}}`, nil)
	issues := s.Validate("text", "ab\xff\xfe").Issues
	codes := []Code{}
	for _, issue := range issues {
		codes = append(codes, issue.Code)
	}
	sort.Slice(codes, func(i, j int) bool { return codes[i] < codes[j] })
	if !reflect.DeepEqual(codes, []Code{CodeMaxLength, CodePattern}) {
		t.Fatalf("issues %v", issues)
	}
	if !s.Validate("text", "ab\x00").Valid() {
		t.Fatal("a NUL is a character")
	}
}

func TestChoicesWrittenAsConstantsAndNullableListsReadByTheirKind(t *testing.T) {
	const schemas = `{
  "form": {"hash": "f1", "type": "object", "properties": {
    "level": {"oneOf": [{"const": 1}, {"const": 2}]},
    "size": {"oneOf": [{"enum": [1, 2]}, {"const": null}]},
    "extras": {"oneOf": [{"type": "array", "items": {"type": "string", "enum": ["a", "b"]}}, {"const": null}]},
    "loop": {"schema": "loop"}
  }},
  "loop": {"hash": "l1", "oneOf": [{"schema": "loop"}, {"const": null}]}
}`
	_, s := readingInstance(t, schemas, nil)
	got := s.Get("form").FromFormData(url.Values{"level": {"2"}, "size": {"1"}, "extras": {"a", "b"}, "loop": {"1"}})
	if want := `{"extras":["a","b"],"level":2,"loop":"1","size":1}`; canonical(got) != want {
		t.Fatalf("got %s, want %s", canonical(got), want)
	}
}

func TestAKeyOfAnOpenObjectHasThatKeysDependentsAndAListedKeyItsOwn(t *testing.T) {
	text := func(min int) string {
		return fmt.Sprintf(`{"type": "object", "properties": {"text": {"type": "string"}, "note": {"type": "string"}}, "required": [],
		  "mutations": [{"key": "noted", "conditions": [{"input": "text", "operator": "exists"}],
		    "operations": [{"op": "set", "path": ["properties", "note", "minLength"], "value": %d}]}]}`, min)
	}
	_, s := readingInstance(t, `{"page": {"hash": "p1", "type": "object", "properties": {
	  "titles": {"type": "object", "properties": {"en": {"type": "string"}}, "additionalProperties": `+text(2)+`},
	  "rows": {"type": "array", "items": {"type": "object", "additionalProperties": `+text(3)+`}}}, "required": ["titles"]}}`, nil)
	handle := s.Get("page")
	for path, want := range map[string][]string{
		"titles.*.text":        {"titles.*.note"},
		"titles.nl.text":       {"titles.nl.note"},
		`titles["nl.be"].text`: {`titles["nl.be"].note`},
		"rows.1.nl.text":       {"rows.1.nl.note"},
		// en is a field of its own, which none of the others' rules are about.
		"titles.en.text": {},
	} {
		if got := handle.Dependents(path); !reflect.DeepEqual(got, want) {
			t.Errorf("dependents of %s %v, expected %v", path, got, want)
		}
	}
	if got := handle.Field("titles").Dependents("nl.text"); !reflect.DeepEqual(got, []string{"nl.note"}) {
		t.Errorf("dependents from the group %v", got)
	}
}

func TestAFieldOfAnOptionalOpenObjectDecidesWhetherAKeyItRequiresIsAskedFor(t *testing.T) {
	_, s := readingInstance(t, `{"page": {"hash": "p2", "type": "object", "properties": {
	  "titles": {"type": "object", "properties": {"en": {"type": "string"}}, "additionalProperties": {"type": "string"}, "required": ["nl"]}}}}`, nil)
	handle := s.Get("page")
	if result := handle.Validate(map[string]any{}); !result.Valid() {
		t.Fatalf("no titles %v", result.Issues)
	}
	if result := handle.Validate(map[string]any{"titles": map[string]any{"en": "Home"}}); len(result.Issues) != 1 {
		t.Fatalf("titles without nl %v", result.Issues)
	}
	if got := handle.Dependents("titles.en"); !reflect.DeepEqual(got, []string{"titles.nl"}) {
		t.Errorf("dependents of titles.en %v", got)
	}
	if got := sortedTexts(handle.Dependents("titles.de")); !reflect.DeepEqual(got, []string{"titles.en", "titles.nl"}) {
		t.Errorf("dependents of titles.de %v", got)
	}
}

func TestProgressCountsInsideTheValuesOfAnOpenObjectInNameOrderAfterItsListedFields(t *testing.T) {
	label := `{"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]}`
	_, s := readingInstance(t, `{"page": {"hash": "p1", "type": "object", "properties": {"labels": {"type": "object", "properties": {"nl": `+label+`}}}},
	  "titles": {"hash": "t1", "type": "object", "properties": {"en": `+label+`}, "additionalProperties": `+label+`, "required": ["en", "fr"]}}`, nil)
	progress := s.Get("titles").WithInput(map[string]any{
		"nl": map[string]any{"text": "Thuis"}, "de": map[string]any{}, "en": map[string]any{}, "nl.be": map[string]any{},
	}).Progress()
	want := Progress{
		Required: []string{"fr", "en.text", "de.text", "nl.text", `["nl.be"].text`},
		Missing:  []string{"fr", "en.text", "de.text", `["nl.be"].text`},
	}
	if !reflect.DeepEqual(progress, want) {
		t.Fatalf("progress %v, expected %v", progress, want)
	}
}

func TestProgressCountsInsideASchemaThatHoldsItselfAtEveryDepthTheValueReaches(t *testing.T) {
	_, s := readingInstance(t, `{
	  "comment": {"hash": "c1", "type": "object", "properties": {"text": {"type": "string"}, "replies": {"type": "array", "items": {"schema": "comment"}}}, "required": ["text"]},
	  "chain": {"hash": "c2", "type": "object", "properties": {"name": {"type": "string"}, "next": {"schema": "chain"}}, "required": ["name", "next"]}}`, nil)
	progress := s.Get("comment").WithInput(map[string]any{
		"text":    "Hello",
		"replies": []any{map[string]any{"replies": []any{map[string]any{"text": "Hi", "replies": []any{map[string]any{}}}}}},
	}).Progress()
	if want := []string{"replies.0.text", "replies.0.replies.0.replies.0.text"}; !reflect.DeepEqual(progress.Missing, want) {
		t.Errorf("missing %v, expected %v", progress.Missing, want)
	}
	// One that always requires itself has no end, so what nothing was entered for is not followed.
	chain := s.Get("chain").WithInput(map[string]any{"next": map[string]any{"name": "b"}}).Progress()
	if want := []string{"name"}; !reflect.DeepEqual(chain.Missing, want) {
		t.Errorf("missing %v, expected %v", chain.Missing, want)
	}
}

func TestAFieldValidatedAloneInsideAnEmptyOrAbsentOptionalObjectIsNotRequired(t *testing.T) {
	_, s := readingInstance(t, `{"form": {"hash": "e1", "type": "object", "properties": {
		"address": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}}}`, nil)
	handle := s.Get("form")

	for _, input := range []map[string]any{{}, {"address": map[string]any{}}} {
		if result := handle.WithInput(input).Field("address.city").Validate(nil); !result.Valid() {
			t.Fatal(input, result.Issues)
		}
	}
}

func TestProgressDoesNotMissARequiredOpenKeyThatHoldsAnEmptyObject(t *testing.T) {
	_, s := readingInstance(t, `{"titles": {"hash": "o1", "type": "object",
		"additionalProperties": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]},
		"required": ["nl"]}}`, nil)

	progress := s.Get("titles").WithInput(map[string]any{"nl": map[string]any{}}).Progress()

	if !reflect.DeepEqual(progress.Required, []string{"nl", "nl.text"}) || !reflect.DeepEqual(progress.Missing, []string{"nl.text"}) {
		t.Fatal(progress.Required, progress.Missing)
	}
}

func TestVariantsCanBeToldApartBySchemasThatHoldTheirConstants(t *testing.T) {
	f, s := readingInstance(t, `{
			"order": {"hash": "o1", "type": "object", "properties": {"pay": {"oneOf": [
				{"type": "object", "properties": {"method": {"schema": "card", "messages": {"enum": "Pay by card or bank."}}, "token": {"type": "string"}}, "required": ["method", "token"]},
				{"type": "object", "properties": {"method": {"schema": "bank"}, "iban": {"type": "string"}}, "required": ["method", "iban"]}
			]}}},
			"card": {"hash": "k1", "type": "string", "const": "card"},
			"bank": {"hash": "k2", "type": "string", "const": "bank", "messages": {"required": "Choose."}}
		}`, nil)
	handle := s.Get("order")
	said := func(pay map[string]any) []string { return messagesOf(handle.Validate(map[string]any{"pay": pay})) }
	expect := func(pay map[string]any, expected ...string) {
		t.Helper()
		if actual := said(pay); !reflect.DeepEqual(actual, append([]string{}, expected...)) {
			t.Fatal(pay, actual)
		}
	}

	expect(map[string]any{"method": "card", "token": "t"})
	expect(map[string]any{"method": "bank", "iban": "i"})
	expect(map[string]any{"method": "bank"}, `Value at "pay.iban" is required.`)
	expect(map[string]any{"method": "cash"}, "Pay by card or bank.")
	if options := handle.Field("pay.method").Options(); len(options) != 2 || options[0].Value != "card" || options[1].Value != "bank" {
		t.Fatal(options)
	}

	// A datafile with the referenced schema alone keeps the oneOf, and what that schema says is still followed.
	f.SetDatafile(testDatafile("2", `{"card": {"hash": "k3", "type": "string", "const": "card", "minLength": 5}}`))
	if length := handle.Field("pay.method").Constraints().MinLength; length == nil || *length != 5 {
		t.Fatal(length)
	}
}

func TestAGroupNobodyFilledInAsksForNoOtherAndOneThatIsAskedForDoes(t *testing.T) {
	group := func(field string) string {
		return `{"type": "object", "properties": {"` + field + `": {"type": "string"}}, "required": ["` + field + `"]}`
	}
	_, s := readingInstance(t, `{"form": {"hash": "d1", "type": "object", "properties": {
		"code": {"type": "string", "blank": "absent"}, "billing": `+group("name")+`, "shipping": `+group("street")+`, "contact": `+group("phone")+`},
		"dependentRequired": {"code": ["shipping"], "billing": ["shipping"], "shipping": ["contact"]}}}`, nil)
	untouched := func(more map[string]any) map[string]any {
		return merged(map[string]any{"billing": map[string]any{}, "shipping": map[string]any{}, "contact": map[string]any{}}, more)
	}

	for _, value := range []map[string]any{untouched(nil), untouched(map[string]any{"code": " "})} {
		result := s.Validate("form", value)
		if !result.Valid() || !reflect.DeepEqual(result.Value, map[string]any{}) {
			t.Fatal(result.Value, result.Issues)
		}
	}
	said := []string{}
	for _, issue := range s.Validate("form", untouched(map[string]any{"billing": map[string]any{"name": "Ada"}})).Issues {
		said = append(said, string(issue.Code)+" "+formatPath(issue.Path))
	}
	// A Go map keeps no order, so the fields are walked sorted.
	if !reflect.DeepEqual(said, []string{"required contact.phone", "required shipping.street"}) {
		t.Fatal(said)
	}
}

func TestAKeyAddedToAnOpenObjectIsStillThereWhenTheFormOpensAgain(t *testing.T) {
	page := `{"type": "object", "properties": {"title": {"type": "string", "blank": "absent"}}}`
	_, s := readingInstance(t, `{"form": {"hash": "p1", "type": "object", "properties": {
		"cover": `+page+`, "pages": {"type": "object", "additionalProperties": `+page+`}}}}`, nil)
	handle := s.Get("form")
	pages := map[string]any{"en": map[string]any{"title": "Hello"}, "nl": map[string]any{"title": ""}}
	saved := map[string]any{"cover": map[string]any{"title": ""}, "pages": pages}

	if values := handle.StartingValues(saved); !reflect.DeepEqual(values, map[string]any{"pages": pages}) {
		t.Fatal(values)
	}
	empty := map[string]any{"pages": map[string]any{"nl": map[string]any{}}}
	if values := handle.StartingValues(empty); !reflect.DeepEqual(values, empty) {
		t.Fatal(values)
	}
}
