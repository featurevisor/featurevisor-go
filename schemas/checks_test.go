package schemas

import (
	"context"
	"math"
	"reflect"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const registerSchemas = `{
  "register": {"hash": "r1", "type": "object", "required": ["name"], "properties": {
    "name": {"type": "string", "annotations": {"title": "Name"}},
    "email": {"type": "string"},
    "tags": {"type": "array", "annotations": {"title": "Tags"}, "items": {"type": "string"}}
  }, "mutations": [{"key": "withNick", "conditions": [{"input": "name", "operator": "equals", "value": "Ada"}],
    "operations": [{"op": "set", "path": ["properties", "nick"], "value": {"type": "string", "annotations": {"title": "Nickname"}}}]}]}
}`

func registerInstance(t *testing.T) *Schemas {
	t.Helper()
	return New(testInstanceOf(t, nil, registerSchemas))
}

func TestAFailedCheckGivesParamsToItsIssueAndMessage(t *testing.T) {
	s := registerInstance(t)
	handle := s.Get("register", HandleOptions{Refine: []Refinement{{
		Key: "free", Path: "name", Message: "{taken} is taken, try {suggestion}",
		Verify: func(context.Context, any, CheckInfo) (bool, map[string]any, error) {
			return false, map[string]any{"taken": "Ada", "suggestion": "Ada2", "refine": "no", "title": "no"}, nil
		},
	}}})
	issues := handle.Validate(map[string]any{"name": "Ada"}).Issues
	if len(issues) != 1 || issues[0].Message != "Ada is taken, try Ada2" || issues[0].Params["refine"] != "free" || issues[0].Params["title"] != "Name" || issues[0].Params["suggestion"] != "Ada2" {
		t.Fatalf("%v", issues)
	}
}

func TestChecksOnOnePlaceRunInOrderAndStopAtTheFirstFailure(t *testing.T) {
	s := registerInstance(t)
	var calls atomic.Int32
	var order []string
	check := func(name string, passes bool) func(context.Context, any, CheckInfo) (bool, error) {
		return func(context.Context, any, CheckInfo) (bool, error) {
			calls.Add(1)
			order = append(order, name)
			return passes, nil
		}
	}
	handle := s.Get("register", HandleOptions{Refine: []Refinement{
		{Key: "first", Path: "name", Check: check("first", false)},
		{Key: "second", Path: "name", Check: check("second", true)},
	}})
	issues := handle.Validate(map[string]any{"name": "Ada"}).Issues
	if len(issues) != 1 || calls.Load() != 1 || !reflect.DeepEqual(order, []string{"first"}) {
		t.Fatalf("%v %d %v", issues, calls.Load(), order)
	}
	// Lookups come first, then the refinements.
	order = nil
	handle = s.Get("register", HandleOptions{
		Refine: []Refinement{{Key: "second", Path: "name", Check: check("refine", true)}},
		OptionSources: []OptionSource{{Key: "names", Path: "name", Lookup: func(context.Context, any, CheckInfo) (any, error) {
			order = append(order, "lookup")
			return true, nil
		}}},
	})
	handle.Validate(map[string]any{"name": "Ada"})
	if !reflect.DeepEqual(order, []string{"lookup", "refine"}) {
		t.Fatalf("%v", order)
	}
}

func TestACheckOnAFieldAMutationAddsHasItsTitle(t *testing.T) {
	s := registerInstance(t)
	handle := s.Get("register", HandleOptions{Refine: []Refinement{{
		Key: "free", Path: "nick", Message: "{title} is taken",
		Check: func(context.Context, any, CheckInfo) (bool, error) { return false, nil },
	}}})
	issues := handle.Validate(map[string]any{"name": "Ada", "nick": "ada"}).Issues
	if len(issues) != 1 || issues[0].Params["title"] != "Nickname" || issues[0].Message != "Nickname is taken" {
		t.Fatalf("%v", issues)
	}
}

func TestWhatChecksReadIsReadAndDependedOn(t *testing.T) {
	s := registerInstance(t)
	handle := s.Get("register", HandleOptions{Refine: []Refinement{{
		Key: "free", Path: "email", Reads: []string{"name"},
		Check: func(context.Context, any, CheckInfo) (bool, error) { return true, nil },
	}}})
	if reads := handle.Reads(); !reflect.DeepEqual(reads, []string{"name"}) {
		t.Fatalf("reads %v", reads)
	}
	if dependents := handle.Dependents("name"); !reflect.DeepEqual(dependents, []string{"nick", "email"}) {
		t.Fatalf("dependents %v", dependents)
	}
}

func TestAVersionHoldsNoContextInClear(t *testing.T) {
	f := testInstanceOf(t, nil, keywordSchemas)
	f.SetContext(featurevisor.Context{"minimumAge": 18, "secret": "hunter2"})
	s := New(f)
	version := s.Get("order").Version()
	if version == "" || len(version) > 40 {
		t.Fatalf("%q", version)
	}
	f.SetContext(featurevisor.Context{"minimumAge": 21})
	if s.Get("order").Version() == version {
		t.Fatal("the context its keywords read changed")
	}
}

const offeredVariantSchemas = `{
  "order": {"hash": "v1", "type": "object", "properties": {"payment": {"type": "object", "oneOf": [
      {"type": "object", "properties": {"method": {"const": "card"}, "token": {"type": "string"}}, "required": ["method"]},
      {"type": "object", "properties": {"method": {"const": "paypal"}}, "required": ["method"]}
    ]}},
    "mutations": [{"key": "invoice", "conditions": [{"attribute": "accountType", "operator": "equals", "value": "business"}],
      "operations": [{"op": "append", "path": ["properties", "payment", "oneOf"], "value": {"type": "object",
        "properties": {"method": {"const": "invoice"}, "vatNumber": {"type": "string"}}, "required": ["method", "vatNumber"]}}]}]}
}`

func TestChecksDoNotRunInAVariantTheContextDoesNotOffer(t *testing.T) {
	s := New(testInstanceOf(t, nil, offeredVariantSchemas))
	var calls atomic.Int32
	handle := s.Get("order", HandleOptions{Refine: []Refinement{{
		Key: "vatValid", Path: "payment.vatNumber",
		Check: func(context.Context, any, CheckInfo) (bool, error) { calls.Add(1); return false, nil },
	}}})
	invoice := map[string]any{"payment": map[string]any{"method": "invoice", "vatNumber": "NL1"}}
	handle.Validate(invoice)
	if calls.Load() != 0 {
		t.Fatalf("a check ran in a variant nobody offers")
	}
	issues := handle.Validate(invoice, ValidateOptions{Context: featurevisor.Context{"accountType": "business"}}).Issues
	if calls.Load() != 1 || len(issues) != 1 || issues[0].Code != CodeRefine {
		t.Fatalf("%d %v", calls.Load(), issues)
	}
}

func TestACheckThatReadsItsOwnFieldAcrossRowsListsTheOtherRowsAsDependents(t *testing.T) {
	s := New(testInstanceOf(t, nil, `{"returns": {"hash": "r", "type": "object", "properties": {
	  "orderId": {"type": "string"},
	  "items": {"type": "array", "items": {"type": "object", "properties": {"sku": {"type": "string"}, "role": {"type": "string"}}}}}}}`))
	handle := s.Get("returns", HandleOptions{Refine: []Refinement{
		{Key: "uniqueSku", Path: "items[].sku", Reads: []string{"items[].sku"}, Check: func(context.Context, any, CheckInfo) (bool, error) { return true, nil }},
		{Key: "skuForRole", Path: "items[].role", Reads: []string{"items[].sku"}, Check: func(context.Context, any, CheckInfo) (bool, error) { return true, nil }},
		{Key: "self", Path: "orderId", Reads: []string{"orderId"}, Check: func(context.Context, any, CheckInfo) (bool, error) { return true, nil }},
	}})
	want := []string{"items[].sku", "items[].role"}
	if got := handle.Dependents("items.1.sku"); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if got := handle.Dependents("items[].sku"); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if got := handle.Dependents("orderId"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestParamsThatAreNotJSONFailTheCheckClosed(t *testing.T) {
	var recorded []string
	var mu sync.Mutex
	level := featurevisor.LogLevelError
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: testDatafile("1", registerSchemas), LogLevel: &level,
		OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
			mu.Lock()
			recorded = append(recorded, diagnostic.Code)
			mu.Unlock()
		}})
	given := func(params map[string]any) []Issue {
		return New(f).Get("register", HandleOptions{Refine: []Refinement{{Key: "free", Path: "name", Message: "{name} is taken",
			Verify: func(context.Context, any, CheckInfo) (bool, map[string]any, error) { return false, params, nil }}}}).
			Validate(map[string]any{"name": "Ada"}).Issues
	}
	if issues := given(map[string]any{"name": "Ada", "similar": []any{"Ada1", map[string]any{"n": 2.0, "ok": true, "none": nil}}}); len(issues) != 1 || issues[0].Code != CodeRefine || issues[0].Message != "Ada is taken" {
		t.Fatalf("%v", issues)
	}
	if issues := given(map[string]any{"name": func() {}}); len(issues) != 1 || issues[0].Code != CodeRefineError {
		t.Fatalf("%v", issues)
	}
	if issues := given(map[string]any{"name": math.NaN()}); len(issues) != 1 || issues[0].Code != CodeRefineError {
		t.Fatalf("%v", issues)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(recorded, "schema_check_error") {
		t.Fatalf("%v", recorded)
	}
}

func TestSubscribeFollowsTheVersionAContextTheRulesReadIncluded(t *testing.T) {
	f := testInstanceOf(t, nil, `{"order": {"hash": "o1", "type": "object", "properties": {"deposit": {"type": "integer",
	  "maximum": {"attribute": "depositLimit", "ifMissing": "skip"}}}}}`)
	handle := New(f).Get("order")
	var calls atomic.Int32
	stop := handle.Subscribe(func() { calls.Add(1) })
	f.SetContext(featurevisor.Context{"locale": "de"})
	if calls.Load() != 0 {
		t.Fatal("an attribute nothing reads changed the version")
	}
	f.SetContext(featurevisor.Context{"depositLimit": 500})
	if calls.Load() != 1 || handle.FieldConstraints()["deposit"].Max == nil || *handle.FieldConstraints()["deposit"].Max != 500 {
		t.Fatalf("calls %d", calls.Load())
	}
	f.SetContext(featurevisor.Context{"depositLimit": 500})
	if calls.Load() != 1 {
		t.Fatal("the same context changed nothing")
	}
	stop()
	f.SetContext(featurevisor.Context{"depositLimit": 100})
	if calls.Load() != 1 {
		t.Fatal("stopped")
	}
}

func TestKeysAreQuotedAsEverySDKQuotesThem(t *testing.T) {
	for key, want := range map[string]string{
		"a.b&c": `["a.b&c"]`, "a.<b>": `["a.<b>"]`, "a./b": `["a./b"]`, "é.ü": `["é.ü"]`, "a.😀": `["a.😀"]`,
		`a."q"`: `["a.\"q\""]`, `a.\b`: `["a.\\b"]`, "a.\nb": `["a.\nb"]`, "a.\u2028b": "[\"a.\u2028b\"]",
		"a.\x7fb": "[\"a.\x7fb\"]", "a.\x01b": `["a.\u0001b"]`,
	} {
		written := Issue{Path: []any{key}}.Field()
		if written != want {
			t.Errorf("%q is written %s, not %s", key, written, want)
		}
		if steps := parsePath(written); len(steps) != 1 || steps[0].key != key {
			t.Errorf("%s reads as %v, not %q", written, steps, key)
		}
	}
}

func TestParamsMayBeTypedListsAndMaps(t *testing.T) {
	for name, each := range map[string]struct {
		params map[string]any
		stray  string
	}{
		"text":          {map[string]any{"taken": "ada"}, ""},
		"typed list":    {map[string]any{"suggestions": []string{"ada1", "ada2"}}, ""},
		"typed map":     {map[string]any{"limits": map[string]int{"nl": 2}}, ""},
		"a nil inside":  {map[string]any{"list": []any{nil, 1.5}}, ""},
		"a time":        {map[string]any{"at": time.Now()}, "at"},
		"a function":    {map[string]any{"call": func() {}}, "call"},
		"NaN in a list": {map[string]any{"list": []float64{math.NaN()}}, "list"},
	} {
		if stray := strayParam(each.params); stray != each.stray {
			t.Errorf("%s: %q, not %q", name, stray, each.stray)
		}
	}
}

const namedSchemas = `{"form": {"hash": "n1", "type": "object",
	"properties": {
		"grid": {"type": "array", "annotations": {"title": "Grid"}, "items": {"type": "array", "items": {"type": "string"}}},
		"tags": {"type": "array", "items": {"type": "string"}},
		"rows": {"type": "array", "annotations": {"title": "Rows"}, "items": {"type": "object", "properties": {"by": {"type": "string"}},
			"issues": [{"key": "entry", "conditions": [{"input": "by", "operator": "equals", "value": "entry"}], "message": "{title}, entry"}]}},
		"labels": {"type": "object", "additionalProperties": {"type": "object", "properties": {"by": {"type": "string"}},
			"issues": [{"key": "entry", "conditions": [{"input": "by", "operator": "equals", "value": "entry"}], "message": "{key}, entry"}]}}
	},
	"mutations": [{"key": "titled", "conditions": "*", "operations": [{"op": "set", "path": ["properties", "tags", "annotations"], "value": {"title": "Tags"}}]}]
}}`

func refused(path string, message string) Refinement {
	return Refinement{Key: path, Path: path, Message: message, Check: func(context.Context, any, CheckInfo) (bool, error) { return false, nil }}
}

func messagesOf(result Result) []string {
	said := []string{}
	for _, issue := range result.Issues {
		said = append(said, issue.Message)
	}
	return said
}

func TestACheckWordsAnItemByItsListsTitleHoweverDeepListsNestAndWhateverSetIt(t *testing.T) {
	_, s := readingInstance(t, namedSchemas, nil)
	handle := s.Get("form", HandleOptions{Refine: []Refinement{refused("grid[][]", "{title} is refused"), refused("tags[]", "{title} is refused")}})
	value := map[string]any{"grid": []any{[]any{"a"}}, "tags": []any{"a"}}

	if said := messagesOf(handle.Validate(value)); !reflect.DeepEqual(said, []string{"Grid is refused", "Tags is refused"}) {
		t.Fatal(said)
	}
	view := handle.WithInput(value)
	if said := messagesOf(view.Field("grid.0.0").Validate("a")); !reflect.DeepEqual(said, []string{"Grid is refused"}) {
		t.Fatal(said)
	}
	if said := messagesOf(view.Field("tags.0").Validate("a")); !reflect.DeepEqual(said, []string{"Tags is refused"}) {
		t.Fatal(said)
	}
}

func TestRulesEntriesAndChecksNameAListsItemAndAnOpenObjectsValueAlike(t *testing.T) {
	_, s := readingInstance(t, namedSchemas, nil)
	handle := s.Get("form", HandleOptions{
		Refine:   []Refinement{refused("rows[]", "{title}, check"), refused("labels.*", "{key}, check")},
		Messages: map[string]any{"rows[]": map[string]any{"type": "{title}, rule"}, "labels.*": map[string]any{"type": "{key}, rule"}},
	})

	// An issue at a place holds back the checks of it, so each place has one.
	said := messagesOf(handle.Validate(map[string]any{
		"rows":   []any{1, map[string]any{"by": "entry"}, map[string]any{}},
		"labels": map[string]any{"nl": 1, "a.b": map[string]any{"by": "entry"}, "de": map[string]any{}},
	}))
	// Open values are walked in order of their keys, where JavaScript keeps the order they were written in.
	sort.Strings(said)
	expected := []string{"Rows, rule", "Rows, entry", "nl, rule", "a.b, entry", "Rows, check", "de, check"}
	sort.Strings(expected)
	if !reflect.DeepEqual(said, expected) {
		t.Fatal(said)
	}
}
