package schemas

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

type object = map[string]any

func limitsDatafile(revision string, schemas object) string {
	text, _ := json.Marshal(object{"schemaVersion": "4", "revision": revision, "segments": object{}, "variables": object{},
		"features": object{"beta": object{"key": "beta", "bucketBy": "userId", "traffic": []any{object{"key": "all", "segments": "*", "percentage": 0, "allocation": []any{}}}}},
		"schemas":  schemas})
	return string(text)
}

func limitsInstance(schemas object, modules ...*featurevisor.FeaturevisorModule) *featurevisor.Featurevisor {
	level := featurevisor.LogLevelFatal
	return featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: limitsDatafile("1", schemas), LogLevel: &level,
		Context: featurevisor.Context{"userId": "user-1"}, Modules: modules})
}

func nested(value any, under string, levels int) any {
	for level := 0; level < levels; level++ {
		value = object{under: value}
	}
	return value
}

func sortedIssues(t *testing.T, issues []Issue) string {
	found := []string{}
	for _, issue := range issues {
		found = append(found, canonical(jsonOf(t, issue)))
	}
	sort.Strings(found)
	return strings.Join(found, "\n")
}

func sortedExpected(issues []any) string {
	found := []string{}
	for _, issue := range issues {
		found = append(found, canonical(issue))
	}
	sort.Strings(found)
	return strings.Join(found, "\n")
}

func TestFixtureLimitsAnswerAsJavaScriptDoes(t *testing.T) {
	data, err := os.ReadFile("../conformance/schemas-datafile.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Limits struct {
			Datafile json.RawMessage
			Values   []struct {
				Schema string
				Value  any
				Under  string
				Levels int
				Issues []any
			}
			Names []struct {
				Schema, Repeat, Last, Under string
				Times, Depth                int
			}
			Fields []struct {
				Schema, Repeat, Last string
				Times                int
				Input, Value         any
				Issues               []any
				Dependents           []string
			}
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	limits := fixture.Limits
	if len(limits.Values) == 0 || len(limits.Names) == 0 || len(limits.Fields) == 0 {
		t.Fatal("the fixture has no limits")
	}
	level := featurevisor.LogLevelFatal
	s := New(featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(limits.Datafile), LogLevel: &level}))
	for _, each := range limits.Values {
		result := s.Validate(each.Schema, nested(each.Value, each.Under, each.Levels))
		if got, want := sortedIssues(t, result.Issues), sortedExpected(each.Issues); got != want {
			t.Fatalf("%s %d levels\ngot  %s\nwant %s", each.Schema, each.Levels, got, want)
		}
	}
	for _, each := range limits.Names {
		value := s.Get(each.Schema).FromFormData([][2]string{{strings.Repeat(each.Repeat, each.Times) + each.Last, "x"}})
		depth := 0
		for at := asMap(value); at != nil && at[each.Under] != nil; at = asMap(at[each.Under]) {
			depth++
		}
		if depth != each.Depth {
			t.Fatalf("%d steps read %d deep, want %d", each.Times, depth, each.Depth)
		}
	}
	for _, each := range limits.Fields {
		path := strings.Repeat(each.Repeat, each.Times) + each.Last
		view := s.Get(each.Schema).WithInput(each.Input)
		if got, want := sortedIssues(t, view.Field(path).Validate(each.Value).Issues), sortedExpected(each.Issues); got != want {
			t.Fatalf("%d steps\ngot  %s\nwant %s", each.Times, got, want)
		}
		if each.Dependents != nil && canonical(jsonOf(t, view.Dependents(path))) != canonical(jsonOf(t, each.Dependents)) {
			t.Fatalf("%d steps: dependents %v", each.Times, view.Dependents(path))
		}
	}
}

var tree = object{"hash": "t", "type": "object", "properties": object{
	"name":     object{"type": "string"},
	"children": object{"type": "array", "items": object{"schema": "tree"}},
}}

func TestBranchesThatLeadToTheSameSchemaTryEachValueOnce(t *testing.T) {
	// Without that, forty levels would take 2 to the 40th tries.
	s := New(limitsInstance(object{"rule": object{"hash": "r", "oneOf": []any{
		object{"type": "object", "properties": object{"not": object{"schema": "rule"}, "a": object{"type": "string"}}},
		object{"type": "object", "properties": object{"not": object{"schema": "rule"}, "b": object{"type": "string", "trim": true}}, "required": []any{"b"}},
	}}}))
	nest := func(inner any) any {
		for level := 0; level < 40; level++ {
			inner = object{"not": inner, "a": "x"}
		}
		return inner
	}
	if issues := s.Validate("rule", nest(object{"a": "x"})).Issues; len(issues) != 0 {
		t.Fatal(issues)
	}
	if got := canonical(s.Validate("rule", nest(object{"b": " y "})).Value); got != canonical(nest(object{"b": "y"})) {
		t.Fatal(got)
	}
	issues := s.Validate("rule", nest(object{"c": 1.0})).Issues
	if len(issues) != 1 || issues[0].Code != CodeOneOf || len(issues[0].Path) != 0 {
		t.Fatal(issues)
	}
}

func TestABranchTriedAgainBesideAnotherValueReadsWhatIsBesideItThere(t *testing.T) {
	limit := object{"lookup": object{"table": object{"small": 1, "large": 2}}, "key": object{"input": "size"}}
	// The limit of a list, and the limit of its items, which see what is around the list.
	for keyword, tags := range map[string]object{
		"maxItems":  {"type": "array", "items": object{"type": "string"}, "maxItems": limit},
		"maxLength": {"type": "array", "items": object{"type": "string", "maxLength": limit}},
	} {
		other := object{"type": "array", "items": object{"type": "string"}, "minItems": 9}
		s := New(limitsInstance(object{"rows": object{"hash": "r", "type": "array", "items": object{"type": "object", "properties": object{
			"size": object{"type": "string"}, "tags": object{"oneOf": []any{tags, other}},
		}}}}))
		shared := []any{"ab", "cd"}
		issues := s.Validate("rows", []any{object{"size": "large", "tags": shared}, object{"size": "small", "tags": shared}}).Issues
		if len(issues) != 1 || canonical(issues[0].Path) != canonical([]any{1, "tags"}) {
			t.Fatal(keyword, issues)
		}
	}
}

func TestACheckInCodeBesideManyFailingRowsLooksAtEachIssueOnce(t *testing.T) {
	s := New(limitsInstance(object{"team": object{"hash": "t", "type": "object", "properties": object{
		"rows": object{"type": "array", "items": object{"type": "object", "properties": object{"email": object{"type": "string", "minLength": 3}}}},
	}}}))
	asked := make(chan struct{}, 20000)
	team := s.Get("team", HandleOptions{Refine: []Refinement{{Key: "free", Path: "rows[].email", Check: func(context.Context, any, CheckInfo) (bool, error) {
		asked <- struct{}{}
		return true, nil
	}}}})
	rows := make([]any, 20000)
	for index := range rows {
		rows[index] = object{"email": []string{"x", "user"}[index%2]}
	}
	started := time.Now()
	issues := team.Validate(object{"rows": rows}).Issues
	// Comparing each row with every issue takes far longer.
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatal(elapsed)
	}
	if len(issues) != 10000 || len(asked) != 10000 {
		t.Fatal(len(issues), len(asked))
	}
}

func TestANodeKeepsABoundedNumberOfCombinationsOfItsMutations(t *testing.T) {
	properties, mutations := object{}, []any{}
	for at := 0; at < 10; at++ {
		name := fmt.Sprintf("f%d", at)
		properties[name] = object{"type": "boolean"}
		properties[name+"Why"] = object{"type": "string"}
		mutations = append(mutations, object{"key": name, "conditions": object{"input": name, "operator": "equals", "value": true},
			"operations": []any{object{"op": "append", "path": []any{"required"}, "value": name + "Why"}}})
	}
	s := New(limitsInstance(object{"form": object{"hash": "f", "type": "object", "properties": properties, "required": []any{}, "mutations": mutations}}))
	for round := 0; round < 2; round++ {
		for bits := 0; bits < 1024; bits++ {
			value, want := object{}, []string{}
			for at := 0; at < 10; at++ {
				if bits&(1<<at) != 0 {
					value[fmt.Sprintf("f%d", at)] = true
					want = append(want, fmt.Sprintf("f%dWhy", at))
				}
			}
			got := []string{}
			for _, issue := range s.Validate("form", value).Issues {
				got = append(got, partText(issue.Path[0]))
			}
			sort.Strings(got)
			if canonical(got) != canonical(want) {
				t.Fatal(bits, got, want)
			}
		}
	}
	root := s.store.entry("form")
	first, _ := s.store.rules(root, "0,")
	if again, _ := s.store.rules(root, "0,"); identity(again) != identity(first) {
		t.Fatal("made again")
	}
	for bits := 0; bits < maxCombinations; bits++ {
		id := ""
		for at := 0; at < 9; at++ {
			if bits&(1<<at) != 0 {
				id += fmt.Sprintf("%d,", at)
			}
		}
		s.store.rules(root, id+"9,")
	}
	again, _ := s.store.rules(root, "0,")
	if identity(again) == identity(first) || canonical(again) != canonical(first) {
		t.Fatal("kept past the bound")
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	if kept, _ := s.store.mutated.get(identity(root)); len(kept.byID) > maxCombinations {
		t.Fatal(len(kept.byID))
	}
	if size := len(s.store.compiled.current) + len(s.store.compiled.previous); size > 2*maxMemo {
		t.Fatal(size)
	}
}

func TestAMemoStartsItsNextGenerationWhenFull(t *testing.T) {
	m := memo[int, int]{}
	for at := 0; at < 5*maxMemo; at++ {
		m.put(at, at)
	}
	if size := len(m.current) + len(m.previous); size > 2*maxMemo {
		t.Fatal(size)
	}
}

func TestAFieldPathAsLongAsARequestLikesIsJudgedAloneInAView(t *testing.T) {
	s := New(limitsInstance(object{"tree": tree}))
	path := strings.Repeat("children.0.", 20000) + "name"
	view := s.Get("tree").WithInput(object{"name": "root"})
	if view.Field(path).Validate(1.0).Issues[0].Code != CodeType || !view.Field(path).IsValid("leaf") {
		t.Fatal("judged otherwise")
	}
	if view.Field(path).WithInput("leaf").RenderAs() != RenderAsText || len(view.Dependents(path)) != 0 {
		t.Fatal("placed")
	}
}

func formWithEntry(conditions any, extra ...object) object {
	properties := object{"code": object{"type": "string", "excluded": true}}
	for at := 0; at < 100; at++ {
		properties[fmt.Sprintf("f%d", at)] = object{"type": "string"}
	}
	return object{"form": object{"hash": "f", "type": "object", "properties": properties,
		"issues": []any{object{"key": "same", "path": "f1", "conditions": conditions, "message": "Not the same"}}}}
}

func valuesOfForm() object {
	values := object{"code": "secret"}
	for at := 0; at < 100; at++ {
		values[fmt.Sprintf("f%d", at)] = "x"
	}
	return values
}

func TestTheViewsOwnValuesAreReadOnceForAllItsFields(t *testing.T) {
	s := New(limitsInstance(formWithEntry(object{"input": "f0", "operator": "equals", "valueFrom": object{"input": "f1"}})))
	view := s.Get("form").WithInput(valuesOfForm())
	var first *judged
	failing := []string{}
	for at := 0; at < 100; at++ {
		name := fmt.Sprintf("f%d", at)
		if !view.Field(name).IsValid("x") {
			failing = append(failing, name)
		}
		if at == 0 {
			first = view.view.shared.judged
		}
	}
	if first == nil || view.view.shared.judged != first || first.entries == nil {
		t.Fatal("read again")
	}
	if canonical(failing) != canonical([]string{"f1"}) {
		t.Fatal(failing)
	}
	// A field with a value of its own is judged among the others as they are, and the view stays.
	if !view.Field("f1").IsValid("y") || !view.Field("f0").IsValid("y") || view.Field("f1").IsValid("x") {
		t.Fatal("the view changed")
	}
}

func TestAModulesContextIsAskedForEveryTime(t *testing.T) {
	country := "nl"
	s := New(limitsInstance(formWithEntry(object{"attribute": "country", "operator": "equals", "value": "be"}),
		&featurevisor.FeaturevisorModule{Name: "country", BeforeEvaluation: func(options featurevisor.EvaluateOptions) featurevisor.EvaluateOptions {
			context := featurevisor.Context{"country": country, "roles": []string{"admin"}}
			for key, value := range options.Context {
				if key != "country" && key != "roles" {
					context[key] = value
				}
			}
			options.Context = context
			return options
		}}))
	view := s.Get("form").WithInput(valuesOfForm())
	for _, at := range []struct {
		country string
		valid   bool
	}{{"nl", true}, {"be", false}, {"nl", true}} {
		country = at.country
		if view.Field("f1").IsValid("x") != at.valid {
			t.Fatal(at.country)
		}
	}
}

func TestAFieldsOwnObjectIsTheCallersToChange(t *testing.T) {
	s := New(limitsInstance(object{"form": object{"hash": "f", "type": "object", "properties": object{
		"address": object{"type": "object", "properties": object{"city": object{"type": "string", "trim": true}}},
	}}}))
	address := object{"city": " Utrecht "}
	view := s.Get("form").WithInput(object{"address": address})
	value := asMap(view.Field("address").Validate(address).Value)
	if value["city"] != "Utrecht" {
		t.Fatal(value)
	}
	value["city"] = "changed"
	if asMap(view.Field("address").Validate(address).Value)["city"] != "Utrecht" || view.Field("address.city").Validate(" Utrecht ").Value != "Utrecht" {
		t.Fatal("shared")
	}
}

func TestAListenerRegisteredBeforeThePackageReadsTheNewRules(t *testing.T) {
	form := func(hash string, extra object) object {
		made := object{"hash": hash, "type": "object", "properties": object{"vat": object{"type": "string"}, "admin": object{"type": "boolean"}}, "required": []any{}}
		for key, value := range extra {
			made[key] = value
		}
		return made
	}
	mutated := form("one", object{"mutations": []any{
		object{"key": "nl", "conditions": object{"attribute": "country", "operator": "equals", "value": "nl"},
			"operations": []any{object{"op": "append", "path": []any{"required"}, "value": "vat"}}},
		object{"key": "beta", "conditions": object{"feature": "beta"},
			"operations": []any{object{"op": "set", "path": []any{"properties", "admin", "excluded"}, "value": true}}},
	}})
	setup := func(event featurevisor.EventName, start object) (*featurevisor.Featurevisor, *[]string, func() string, *Handle) {
		f := limitsInstance(object{"form": start})
		heard := []string{}
		say := func() string { return "" }
		f.On(event, func(featurevisor.EventDetails) { heard = append(heard, say()) })
		s := New(f)
		handle := s.Get("form")
		view := handle.WithInput(object{})
		say = func() string {
			codes := []Code{}
			for _, issue := range s.Validate("form", object{"admin": 1.0}).Issues {
				codes = append(codes, issue.Code)
			}
			sort.Slice(codes, func(a, b int) bool { return codes[a] < codes[b] })
			return fmt.Sprint(handle.Field("vat").Constraints().Required, handle.Field("admin").Excluded(),
				view.Field("vat").Constraints().Required, view.Field("admin").Excluded(),
				handle.FieldConstraints()["vat"].Required, view.FieldConstraints()["vat"].Required, codes)
		}
		say()
		return f, &heard, say, handle
	}
	check := func(heard *[]string, want string) {
		t.Helper()
		if canonical(*heard) != canonical([]string{want}) {
			t.Fatal(*heard, want)
		}
	}

	f, heard, say, handle := setup(featurevisor.EventNameContextSet, mutated)
	if got := say(); got != "false false false false false false [type]" {
		t.Fatal(got)
	}
	version := handle.Version()
	f.SetContext(featurevisor.Context{"country": "nl"})
	check(heard, "true false true false true true [required type]")
	if handle.Version() == version {
		t.Fatal("version kept")
	}

	f, heard, _, _ = setup(featurevisor.EventNameStickyFeaturesSet, mutated)
	f.SetStickyFeatures(featurevisor.StickyFeatures{"beta": {Enabled: true}})
	check(heard, "false true false true false false []")

	for _, revision := range []string{"2", "1"} {
		f, heard, _, _ = setup(featurevisor.EventNameDatafileSet, mutated)
		f.SetDatafile(limitsDatafile(revision, object{"form": form("two", object{"required": []any{"vat"}})}))
		check(heard, "true false true false true true [required type]")
		// And a datafile that keeps the schema's hash, as one set by hand can.
		f, heard, _, _ = setup(featurevisor.EventNameDatafileSet, form("same", nil))
		f.SetDatafile(limitsDatafile(revision, object{"form": form("same", object{"required": []any{"vat"}})}))
		check(heard, "true false true false true true [required type]")
	}
}

// A field's own handle keeps where its field sits, which a datafile can change without its hash.
func TestAFieldsHandleIsLocatedAgainAfterAChange(t *testing.T) {
	form := func(kind string) object {
		return object{"form": object{"hash": "same", "type": "object", "properties": object{"vat": object{"type": kind}}}}
	}
	f := limitsInstance(form("string"))
	heard := []bool{}
	var field *Handle
	f.On(featurevisor.EventNameDatafileSet, func(featurevisor.EventDetails) { heard = append(heard, field.IsValid(1.0)) })
	field = New(f).Get("form").Field("vat")
	if field.IsValid(1.0) {
		t.Fatal("first")
	}
	f.SetDatafile(limitsDatafile("1", form("number")))
	if canonical(heard) != canonical([]bool{true}) || !field.IsValid(1.0) {
		t.Fatal(heard)
	}
}

func TestASchemaMergedUnderAKeptRevisionIsReadThroughTheSchemaThatReferencesIt(t *testing.T) {
	level := featurevisor.LogLevelFatal
	file := func(schemas string) string {
		return `{"schemaVersion":"4","revision":"1","segments":{},"features":{},"variables":{},"schemas":` + schemas + `}`
	}
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{LogLevel: &level, Datafile: file(`{
		"pay":{"hash":"p","type":"object","oneOf":[
			{"type":"object","properties":{"method":{"schema":"card"},"number":{"type":"string"}},"required":["number"]},
			{"type":"object","properties":{"method":{"const":"bank"},"iban":{"type":"string"}},"required":["iban"]}]},
		"card":{"hash":"c","type":"string","const":"card"},
		"note":{"hash":"n","type":"object","mutations":[{"key":"be","conditions":{"attribute":"country","operator":"equals","value":"be"},
			"operations":[{"op":"set","path":["properties","text","maxLength"],"value":1}]}],"properties":{"text":{"type":"string"}}},
		"page":{"hash":"g","type":"object","properties":{"note":{"schema":"note"}}}}`)})
	s := New(f)
	pay, page := s.Get("pay"), s.Get("page")
	value := map[string]any{"method": "credit", "number": "1"}
	if pay.Validate(value).Valid() {
		t.Fatal("credit is no method yet")
	}
	page.Version()
	if !f.SetDatafile(file(`{"card":{"hash":"c2","type":"string","const":"credit"},
		"note":{"hash":"n2","type":"object","mutations":[{"key":"nl","conditions":{"attribute":"region","operator":"equals","value":"nl"},
		"operations":[{"op":"set","path":["properties","text","maxLength"],"value":1}]}],"properties":{"text":{"type":"string"}}}}`)) {
		t.Fatal("the merge was not accepted")
	}
	if result := pay.Validate(value); !result.Valid() {
		t.Fatalf("a branch's constant is read where its field leads: %v", result.Issues)
	}
	if pay.Validate(map[string]any{"method": "credit"}).Valid() {
		t.Fatal("the branch the constant now chooses asks for its own fields")
	}
	before := page.Version()
	f.SetContext(featurevisor.Context{"region": "nl"})
	if page.Version() == before {
		t.Fatal("the version follows what the merged schema reads now")
	}
}

func TestAWholeNumberPastWhatADoubleHoldsComesBackAsItWasGiven(t *testing.T) {
	type row struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	s := New(limitsInstance(object{
		"row":  object{"hash": "row", "type": "object", "properties": object{"id": object{"type": "integer"}, "name": object{"type": "string", "trim": true}}},
		"rows": object{"hash": "rows", "type": "array", "items": object{"schema": "row"}},
	}))
	given := `[{"id":9007199254740993,"name":" a "},{"id":9007199254740992,"name":" a "},{"id":-9223372036854775807,"name":" a "},{"id":12,"name":" a "}]`
	decoder := json.NewDecoder(strings.NewReader(given))
	decoder.UseNumber()
	var numbers any
	if err := decoder.Decode(&numbers); err != nil {
		t.Fatal(err)
	}
	var rows []row
	if err := json.Unmarshal([]byte(given), &rows); err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(given, " a ", "a")
	for name, value := range map[string]any{"json.Number": numbers, "a struct": rows, "json.RawMessage": json.RawMessage(given)} {
		result := s.Validate("rows", value)
		if len(result.Issues) > 0 {
			t.Fatalf("%s: %v", name, result.Issues)
		}
		if found, _ := json.Marshal(result.Value); string(found) != want {
			t.Errorf("%s validated: %s", name, found)
		}
		if found, _ := json.Marshal(s.Get("rows").WithInput(value).Payload()); string(found) != want {
			t.Errorf("%s in a view: %s", name, found)
		}
		if id := result.Value.([]any)[3].(map[string]any)["id"]; id != float64(12) {
			t.Errorf("%s: a small number is %T", name, id)
		}
	}
}
