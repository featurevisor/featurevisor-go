package featurevisor

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
)

func decodedConditions(t *testing.T, raw string) interface{} {
	t.Helper()
	var value interface{}
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestFindUnsupportedConditionKnowsEveryShapeThisSDKReads(t *testing.T) {
	readers := map[string]ConditionReader{"input": func(string) (interface{}, bool) { return nil, false }}
	for _, raw := range []string{
		`"*"`, `"dutch"`, `null`, `[]`, `{"and":[]}`, `{"or":["a",{"not":["b"]}]}`,
		`{"attribute":"country","operator":"equals","value":"nl"}`,
		`{"attribute":"email","operator":"matches","value":"^a","regexFlags":"i"}`,
		`{"attribute":"country","operator":"isNull"}`,
		`{"attribute":"shipping","operator":"notEquals","valueFrom":{"attribute":"billing"}}`,
		`{"attribute":"cartTotal","operator":"lessThan","valueFrom":{"variable":"limits","path":["free"]}}`,
		`{"attribute":"cartTotal","operator":"lessThan","valueFrom":{"feature":"shipping","variable":"limits","path":["free"]}}`,
		`{"variable":"limits","feature":"shipping","path":["free"],"operator":"equals","value":1}`,
		`{"variable":"limits","operator":"greaterThan","valueFrom":{"attribute":"cartTotal"}}`,
		`{"feature":"shipping","enabled":false,"variation":"control"}`,
		// An operator that is not text is answered as it always was, not as unknown.
		`{"attribute":"country","operator":5,"value":"nl"}`,
		// A path that is not compiled fails the evaluation that reaches it, not the check.
		`{"attribute":"cartTotal","operator":"lessThan","valueFrom":{"variable":"limits","path":"free"}}`,
	} {
		if found := findUnsupportedCondition(decodedConditions(t, raw), nil); found != "" {
			t.Errorf("%s: unexpected %q", raw, found)
		}
	}
	for _, raw := range []string{
		`{"input":"password","operator":"equals","valueFrom":{"input":"confirm"}}`,
		`{"attribute":"cartTotal","operator":"lessThan","valueFrom":{"input":"total"}}`,
		`{"variable":"limits","operator":"lessThan","valueFrom":{"input":"total"}}`,
	} {
		if found := findUnsupportedCondition(decodedConditions(t, raw), readers); found != "" {
			t.Errorf("%s with readers: unexpected %q", raw, found)
		}
	}
	for raw, construct := range map[string]string{
		`{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}`:           "operator equalsIgnoringCase",
		`{"not":[{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}]}`: "operator equalsIgnoringCase",
		`{"segment":"dutch"}`: "comparison segment",
		`{"attribute":"country","operator":"equals","value":"nl","caseless":true}`:         "key caseless",
		`{"and":["dutch"],"label":"x"}`:                                                    "key label",
		`{"and":["dutch"],"or":["german"]}`:                                                "key or",
		`{"feature":"shipping","enabled":true,"operator":"equals"}`:                        "key operator",
		`{"attribute":"a","operator":"equals","valueFrom":{"item":"x"}}`:                   "valueFrom item",
		`{"attribute":"a","operator":"equals","valueFrom":{"attribute":"b","path":["c"]}}`: "valueFrom attribute,path",
		`{"attribute":"a","operator":"equals","valueFrom":{"variable":"b","default":1}}`:   "valueFrom default,variable",
		`{"attribute":"a","operator":"equals","valueFrom":{"feature":"b"}}`:                "valueFrom feature",
		`{"attribute":"a","operator":"equals","valueFrom":{"feature":"b","variable":1}}`:   "valueFrom feature,variable",
		`{"attribute":"a","operator":"equals","valueFrom":{"attribute":5}}`:                "valueFrom attribute",
		`{"attribute":"a","operator":"equals","valueFrom":null}`:                           "valueFrom ",
		`{"attribute":"a","operator":"equals","valueFrom":"b"}`:                            "valueFrom ",
		// A reader's key is unknown without the reader.
		`{"input":"password","operator":"equals","value":"x"}`:                          "comparison input,operator,value",
		`{"attribute":"cartTotal","operator":"lessThan","valueFrom":{"input":"total"}}`: "valueFrom input",
		`["dutch",{"attribute":"a","operator":"equals","value":1,"z":1,"b":2}]`:         "key b",
	} {
		if found := findUnsupportedCondition(decodedConditions(t, raw), nil); found != construct {
			t.Errorf("%s: expected %q, found %q", raw, construct, found)
		}
	}
	// A reader's leaf takes no other reader's key, and a reader's source nothing beside it.
	two := map[string]ConditionReader{"input": readers["input"], "item": readers["input"]}
	if found := findUnsupportedCondition(decodedConditions(t, `{"input":"a","item":"b","operator":"equals","value":1}`), two); found != "key item" {
		t.Errorf("two readers' keys: %q", found)
	}
	if found := findUnsupportedCondition(decodedConditions(t, `{"input":"a","operator":"equals","valueFrom":{"input":"b","path":["c"]}}`), readers); found != "valueFrom input,path" {
		t.Errorf("a reader's source with a path: %q", found)
	}
}

func TestFindUnsupportedConditionNamesTheSameConstructEveryTime(t *testing.T) {
	conditions := decodedConditions(t, `{"attribute":"a","operator":"equals","value":1,"zeta":1,"beta":2,"gamma":3,"delta":4}`)
	for attempt := 0; attempt < 50; attempt++ {
		if found := findUnsupportedCondition(conditions, nil); found != "key beta" {
			t.Fatalf("attempt %d named %q", attempt, found)
		}
	}
}

// comparisonShapes are objects of conditions the check meets: an attribute's
// or a reader's comparison with each mix of the keys it takes, each with an
// extra unknown key, an unknown, a non text or an absent operator, every kind
// of valueFrom, group and other kinds' keys beside it, and objects built in code.
func comparisonShapes(t *testing.T) []map[string]interface{} {
	t.Helper()
	shapes := []map[string]interface{}{}
	add := func(record map[string]interface{}) { shapes = append(shapes, record) }
	sources := []interface{}{
		nil, map[string]interface{}{"attribute": "b"}, map[string]interface{}{"variable": "b", "path": []interface{}{"c"}},
		map[string]interface{}{"feature": "f", "variable": "b"}, map[string]interface{}{"input": "b"},
		map[string]interface{}{"attribute": "b", "path": []interface{}{"c"}}, map[string]interface{}{"feature": "f"},
		map[string]interface{}{"attribute": 5}, map[string]interface{}{}, "b",
	}
	for _, operator := range []interface{}{"equals", "exists", "matches", "equalsIgnoringCase", 5, nil, Operator("equals"), Operator("unknown")} {
		for _, value := range []interface{}{"nl", nil} {
			for _, from := range append([]interface{}{"absent"}, sources...) {
				for _, flags := range []interface{}{"absent", "i"} {
					for _, extra := range []string{"", "caseless", "and", "or", "not", "attribute", "variable", "feature", "input", "item", "path", "enabled"} {
						for _, own := range []string{"attribute", "input"} {
							record := map[string]interface{}{own: "a"}
							if operator != nil {
								record["operator"] = operator
							}
							if value != nil {
								record["value"] = value
							}
							if from != "absent" {
								record["valueFrom"] = from
							}
							if flags != "absent" {
								record["regexFlags"] = flags
							}
							if extra != "" && extra != own {
								record[extra] = "x"
							}
							add(record)
						}
					}
				}
			}
		}
	}
	for _, raw := range []string{
		`{"variable":"limits","feature":"shipping","path":["free"],"operator":"equals","value":1}`,
		`{"variable":"limits","operator":"greaterThan","valueFrom":{"attribute":"cartTotal"}}`,
		`{"variable":"limits","operator":"greaterThan","valueFrom":{"input":"total"},"z":1}`,
		`{"feature":"shipping","enabled":false,"variation":"control"}`,
		`{"input":"password","operator":"equals","valueFrom":{"input":"confirm"}}`,
		`{"input":"a","item":"b","operator":"equals","value":1}`,
		`{"and":[{"attribute":"a","operator":"equals","value":1}]}`, `{"or":[{"variable":"v","operator":"exists"}]}`,
		`{"not":{"attribute":"a","operator":"equals","value":1}}`, `{"and":[],"label":"x"}`, `{"segment":"dutch"}`, `{}`,
	} {
		add(decodedConditions(t, raw).(map[string]interface{}))
	}
	// Built in code, with Go types a decoder never makes.
	add(map[string]interface{}{"attribute": AttributeKey("a"), "operator": OperatorEquals, "value": 1})
	add(map[string]interface{}{"attribute": "a", "operator": "in", "value": []string{"nl"}, "valueFrom": map[string]interface{}{"attribute": "b"}})
	return shapes
}

func TestTheCommonComparisonCheckAnswersAsTheFullOne(t *testing.T) {
	read := func(string) (interface{}, bool) { return nil, false }
	// No readers, the one reader the fast path takes, two readers, a reader named
	// as a key conditions take, and a reader that is nil.
	for _, with := range []map[string]ConditionReader{
		nil, {"input": read}, {"input": read, "item": read}, {"operator": read}, {"value": read}, {"input": nil},
	} {
		c := newConditionsCheck(with)
		for _, record := range comparisonShapes(t) {
			found, attributesOnly := c.comparison(record)
			fullFound, fullAttributesOnly := c.object(record)
			if found != fullFound || (found == "" && attributesOnly != fullAttributesOnly) {
				t.Errorf("%v with readers %v: %q and %v, the full check %q and %v", record, readerNames(with), found, attributesOnly, fullFound, fullAttributesOnly)
			}
		}
	}
}

// attributesAlone is how a segment worked out whether its conditions read
// attributes alone in a walk of its own, before the unknown check answered it.
func attributesAlone(value interface{}) bool {
	switch v := value.(type) {
	case PlainCondition:
		return true
	case []interface{}:
		for _, child := range v {
			if !attributesAlone(child) {
				return false
			}
		}
		return true
	case map[string]interface{}:
		if _, attribute := v["attribute"]; attribute {
			from, found := v["valueFrom"]
			return !found || readsAttribute(from)
		}
		if _, variable := v["variable"]; variable {
			return false
		}
		if _, feature := v["feature"]; feature {
			return false
		}
		for _, op := range []string{"and", "or", "not"} {
			if children, exists := v[op]; exists {
				return attributesAlone(children)
			}
		}
		return true
	}
	return false
}

func TestTheCheckSaysWhetherConditionsReadAttributesAloneAsAWalkWould(t *testing.T) {
	conditions := []interface{}{nil, "*", "dutch", true, 1.0, []interface{}{}, invalidSelector{}, nullSelector{},
		PlainCondition{Attribute: "a", Operator: OperatorEquals}, AndCondition{And: []Condition{PlainCondition{Attribute: "a", Operator: OperatorEquals}}},
		[]Condition{}, map[string]string{"attribute": "a"},
	}
	for _, record := range comparisonShapes(t) {
		conditions = append(conditions, record, []interface{}{record}, map[string]interface{}{"not": []interface{}{record, "dutch"}},
			[]interface{}{map[string]interface{}{"or": []interface{}{map[string]interface{}{"attribute": "a", "operator": "exists"}, record}}})
	}
	checked := 0
	for _, value := range conditions {
		found, attributesOnly := checkConditions(value, nil)
		if found != findUnsupportedCondition(value, nil) {
			t.Errorf("%v: the two checks differ", value)
		}
		if found == "" {
			checked++
			if want := attributesAlone(value); attributesOnly != want {
				t.Errorf("%v: expected %v, got %v", value, want, attributesOnly)
			}
		}
	}
	if checked < 100 {
		t.Fatalf("only %d shapes were known", checked)
	}
}

func TestCheckingTheCommonComparisonAllocatesNothing(t *testing.T) {
	conditions := decodedConditions(t, `[{"attribute":"country","operator":"equals","value":"nl"},{"or":[{"attribute":"device","operator":"in","value":["mobile"]},{"attribute":"a","operator":"notEquals","valueFrom":{"attribute":"b"},"regexFlags":"i"}]},{"not":[{"input":"age","operator":"lessThan","value":18}]}]`)
	readers := map[string]ConditionReader{"input": func(string) (interface{}, bool) { return nil, false }}
	if allocations := testing.AllocsPerRun(100, func() { checkConditions(conditions, readers) }); allocations != 0 {
		t.Fatalf("checking allocated %v times", allocations)
	}
}

func TestThePublicMatcherFailsClosedToo(t *testing.T) {
	conditions := decodedConditions(t, `{"not":[{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}]}`)
	for _, country := range []string{"nl", "de"} {
		if AllConditionsAreMatched(conditions, Context{"country": country}) {
			t.Fatalf("matched for %s", country)
		}
	}
	built := NotCondition{Not: []Condition{PlainCondition{Attribute: "country", Operator: "equalsIgnoringCase", Value: conditionValue("NL")}}}
	if AllConditionsAreMatched(built, Context{"country": "de"}) {
		t.Fatal("conditions built in code matched")
	}
	known := NotCondition{Not: []Condition{PlainCondition{Attribute: "country", Operator: OperatorEquals, Value: conditionValue("nl")}}}
	if !AllConditionsAreMatched(known, Context{"country": "de"}) {
		t.Fatal("known conditions built in code did not match")
	}
	// Two attributes compared, and a read the public matcher cannot make, which never matches.
	if !AllConditionsAreMatched(decodedConditions(t, `{"attribute":"a","operator":"notEquals","valueFrom":{"attribute":"b"}}`), Context{"a": 1, "b": 2}) {
		t.Fatal("two attributes")
	}
	if AllConditionsAreMatched(decodedConditions(t, `{"attribute":"a","operator":"notEquals","valueFrom":{"variable":"b"}}`), Context{"a": 1}) {
		t.Fatal("a variable read without an instance")
	}
}

type recordedDiagnostics struct {
	mu    sync.Mutex
	items []FeaturevisorDiagnostic
}

func (r *recordedDiagnostics) handler(diagnostic FeaturevisorDiagnostic) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, diagnostic)
}

func (r *recordedDiagnostics) code(code string) []FeaturevisorDiagnostic {
	r.mu.Lock()
	defer r.mu.Unlock()
	found := []FeaturevisorDiagnostic{}
	for _, diagnostic := range r.items {
		if diagnostic.Code == code {
			found = append(found, diagnostic)
		}
	}
	return found
}

func recordingInstance(datafile string) (*Featurevisor, *recordedDiagnostics) {
	recorded := &recordedDiagnostics{}
	level := LogLevelDebug
	f := CreateFeaturevisor(FeaturevisorOptions{Datafile: datafile, LogLevel: &level, OnDiagnostic: recorded.handler})
	return f, recorded
}

func TestUnsupportedConditionsReportOncePerDefinitionAndLoad(t *testing.T) {
	feature := func(conditions string) string {
		return `{"bucketBy":"userId","traffic":[{"key":"unknown","conditions":` + conditions + `,"percentage":100000,"enabled":true},{"key":"everyone","conditions":"*","percentage":100000,"enabled":false}]}`
	}
	unknown := `{"not":[{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}]}`
	f, recorded := recordingInstance(`{"schemaVersion":"4","revision":"1","featurevisorVersion":"4.99.0","segments":{},"features":{"subject":` + feature(unknown) + `,"other":` + feature(`"*"`) + `}}`)
	defer f.Close()
	for attempt := 0; attempt < 3; attempt++ {
		if f.IsEnabled("subject", Context{"country": "de"}) {
			t.Fatal("conditions this SDK does not know matched")
		}
		if !f.IsEnabled("other") {
			t.Fatal("other features stopped working")
		}
	}
	got := recorded.code("condition_unsupported")
	if len(got) != 1 || got[0].Level != LogLevelWarn || !reflect.DeepEqual(got[0].Details, map[string]interface{}{
		"entityType": "feature", "entityKey": "subject", "construct": "operator equalsIgnoringCase", "featurevisorVersion": "4.99.0",
	}) {
		t.Fatalf("diagnostics %#v", got)
	}
	// A partial update leaves the definition as it was read, so nothing is reported again.
	f.SetDatafile(`{"schemaVersion":"4","revision":"2","segments":{},"features":{"other":`+feature(`"*"`)+`}}`, false)
	f.IsEnabled("subject", Context{"country": "de"})
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reported again for a retained definition: %d", len(got))
	}
	// A new load of the definition reports again, without a release when the datafile names none.
	f.SetDatafile(`{"schemaVersion":"4","revision":"3","segments":{},"features":{"subject":`+feature(unknown)+`}}`, false)
	f.IsEnabled("subject", Context{"country": "de"})
	got = recorded.code("condition_unsupported")
	if len(got) != 2 {
		t.Fatalf("not reported for a new load: %d", len(got))
	}
	if _, found := got[1].Details["featurevisorVersion"]; found {
		t.Fatalf("details name a release the datafile does not: %v", got[1].Details)
	}
}

func TestSchemaTwoDatafilesAreCheckedWhileTheyLoad(t *testing.T) {
	f, recorded := recordingInstance(`{"schemaVersion":"2","revision":"1","featurevisorVersion":"4.99.0","segments":{},
	 "features":{"subject":{"key":"subject","bucketBy":"userId","traffic":[{"key":"subject","segments":"*","percentage":100000,"allocation":[]}],
	   "force":[{"conditions":[{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}],"enabled":false}]}}}`)
	defer f.Close()
	got := recorded.code("condition_unsupported")
	if len(got) != 1 || !reflect.DeepEqual(got[0].Details, map[string]interface{}{
		"entityType": "feature", "entityKey": "subject", "construct": "operator equalsIgnoringCase", "featurevisorVersion": "4.99.0",
	}) {
		t.Fatalf("diagnostics while loading %#v", got)
	}
	// The force entry does not match, and the rule after it still does.
	if !f.IsEnabled("subject", Context{"country": "nl"}) {
		t.Fatal("the force entry with an unknown construct matched")
	}
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reported again while evaluating: %d", len(got))
	}
}

func TestADatafileWithAComparisonWrittenWronglyStillLoads(t *testing.T) {
	f, recorded := recordingInstance(`{"schemaVersion":"4","revision":"1","segments":{},
	 "variables":{"limits":{"type":"object","defaultValue":{"free":4000}}},
	 "features":{
	  "operator":{"bucketBy":"userId","traffic":[{"key":"rule","conditions":{"not":[{"attribute":"country","operator":5,"value":"nl"}]},"percentage":100000}]},
	  "path":{"bucketBy":"userId","traffic":[{"key":"rule","conditions":{"attribute":"cartTotal","operator":"lessThan","valueFrom":{"variable":"limits","path":"free"}},"percentage":100000}]},
	  "everyone":{"bucketBy":"userId","traffic":[{"key":"rule","conditions":"*","percentage":100000}]}}}`)
	defer f.Close()
	context := Context{"userId": "user-1", "country": "nl", "cartTotal": 100}
	if !f.IsEnabled("everyone", context) {
		t.Fatal("the datafile did not load")
	}
	// An operator that is not text matches nothing, as JavaScript answers it.
	if !f.IsEnabled("operator", context) {
		t.Fatal("not around an operator that is not text")
	}
	// A path that is not compiled fails the evaluation that reaches it.
	if evaluation := f.EvaluateFlag("path", context); evaluation.Reason != EvaluationReasonError {
		t.Fatalf("an uncompiled path gave %s", evaluation.Reason)
	}
	if got := recorded.code("condition_unsupported"); len(got) != 0 {
		t.Fatalf("a malformed known comparison was reported as unknown: %v", got)
	}
}

func packageConditionsInstance(t *testing.T) (*Featurevisor, FeaturevisorModuleApi, *recordedDiagnostics) {
	t.Helper()
	f, recorded := recordingInstance(`{"schemaVersion":"4","revision":"1","featurevisorVersion":"4.99.0",
	 "segments":{"future":{"conditions":{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}}},
	 "features":{},"variables":{"limit":{"type":"integer","defaultValue":10}}}`)
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	return f, api, recorded
}

func TestPackageConditionsReportEachEntryOnce(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	input := func(string) (interface{}, bool) { return "x", true }
	readers := map[string]ConditionReader{"input": input}
	unknown := `{"not":[{"input":"name","operator":"equalsIgnoringCase","value":"X"}]}`
	for attempt := 0; attempt < 3; attempt++ {
		for _, entry := range []string{"first", "second"} {
			api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: entry}, func(scope PackageEvaluationScope) {
				if scope.MatchConditions(unknown, readers) {
					t.Fatal("unknown conditions matched under not")
				}
			})
		}
		if api.MatchConditions(unknown, nil, MatchConditionsOptions{Readers: readers}) {
			t.Fatal("unknown conditions matched outside an evaluation")
		}
	}
	got := recorded.code("condition_unsupported")
	if len(got) != 3 {
		t.Fatalf("expected one report per entry, got %d", len(got))
	}
	for index, key := range []string{"first", "second"} {
		if !reflect.DeepEqual(got[index].Details, map[string]interface{}{"entityType": "schema", "entityKey": key, "construct": "operator equalsIgnoringCase", "featurevisorVersion": "4.99.0"}) {
			t.Fatalf("entry %s: %v", key, got[index].Details)
		}
	}
	// Without a key, the details leave entityKey out.
	if !reflect.DeepEqual(got[2].Details, map[string]interface{}{"entityType": "package", "construct": "operator equalsIgnoringCase", "featurevisorVersion": "4.99.0"}) {
		t.Fatalf("without a key: %v", got[2].Details)
	}
}

func TestPackageConditionsAreCheckedPerSetOfReaders(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	input := func(string) (interface{}, bool) { return "x", true }
	leaf := `{"input":"name","operator":"equals","value":"x"}`
	// Without its reader, an input leaf is a construct this SDK does not know.
	if api.MatchConditions(leaf, nil) {
		t.Fatal("matched without a reader")
	}
	if !api.MatchConditions(leaf, nil, MatchConditionsOptions{Readers: map[string]ConditionReader{"input": input}}) {
		t.Fatal("did not match with its reader")
	}
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reports %d", len(got))
	}
	// Reader names key the check apart from the order they are listed in.
	both := `{"and":[{"input":"name","operator":"equals","value":"x"},{"item":"name","operator":"equals","value":"x"}]}`
	for attempt := 0; attempt < 10; attempt++ {
		readers := map[string]ConditionReader{}
		if attempt%2 == 0 {
			readers["input"], readers["item"] = input, input
		} else {
			readers["item"], readers["input"] = input, input
		}
		if !api.MatchConditions(both, nil, MatchConditionsOptions{Readers: readers}) {
			t.Fatal("two readers")
		}
	}
	provider := f.dataProvider()
	provider.packageChecksMu.RLock()
	defer provider.packageChecksMu.RUnlock()
	if len(provider.packageChecks) != 3 {
		t.Fatalf("checks kept %v", provider.packageChecks)
	}
}

func TestThePackageCheckCacheStartsOverAtItsBound(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	provider := f.dataProvider()
	kept := func() int {
		provider.packageChecksMu.RLock()
		defer provider.packageChecksMu.RUnlock()
		return len(provider.packageChecks)
	}
	unknown := `{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}`
	api.MatchConditions(unknown, nil)
	// Text a package makes up at run time fills the cache past its bound.
	for index := 0; index < packageChecksLimit+100; index++ {
		api.MatchConditions(fmt.Sprintf(`{"attribute":"country","operator":"equals","value":"%d"}`, index), nil)
		if count := kept(); count > packageChecksLimit {
			t.Fatalf("kept %d checks", count)
		}
	}
	// It started over at the bound, keeping the 101 texts checked since.
	if count := kept(); count != 1+packageChecksLimit+100-packageChecksLimit {
		t.Fatalf("expected the cache to start over, it kept %d checks", count)
	}
	// Checked again once the cache starts over, the construct still does not match,
	// and the reports, kept apart, report it no more.
	for attempt := 0; attempt < 3; attempt++ {
		if api.MatchConditions(unknown, nil) {
			t.Fatal("unknown conditions matched")
		}
	}
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reported %d times", len(got))
	}
	// Objects built on every call, kept with their checks, are let go at the bound too.
	for index := 0; index < packageChecksLimit+100; index++ {
		api.MatchConditions(map[string]interface{}{"attribute": "country", "operator": "equals", "value": index}, nil)
		if count := kept(); count > packageChecksLimit {
			t.Fatalf("kept %d checks of objects", count)
		}
	}
}

func TestPackageReportsStartOverAtTheirBound(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	provider := f.dataProvider()
	unknown := `{"attribute":"country","operator":"equalsIgnoringCase","value":"NL"}`
	report := func(entry string, times int) {
		for attempt := 0; attempt < times; attempt++ {
			if api.MatchConditions(unknown, nil, MatchConditionsOptions{Type: "schema", Key: entry}) {
				t.Fatal("unknown conditions matched")
			}
			provider.packageChecksMu.RLock()
			count := len(provider.packageReports)
			provider.packageChecksMu.RUnlock()
			if count > packageReportsLimit {
				t.Fatalf("kept %d reports", count)
			}
		}
	}
	reported := func() int { return len(recorded.code("condition_unsupported")) }
	report("first", 3)
	if reported() != 1 {
		t.Fatalf("a repeated construct reported %d times", reported())
	}
	// Other entries fill the reports to their bound, each reporting once.
	for index := 1; index < packageReportsLimit; index++ {
		report(fmt.Sprintf("entry-%d", index), 2)
	}
	if reported() != packageReportsLimit {
		t.Fatalf("reported %d times filling the reports", reported())
	}
	report("first", 3)
	if reported() != packageReportsLimit {
		t.Fatal("a construct reported again within its cycle")
	}
	// One not seen before reports past the bound, and the reports start over.
	report("new", 3)
	if reported() != packageReportsLimit+1 {
		t.Fatalf("a new construct past the bound reported %d times", reported()-packageReportsLimit)
	}
	// So a repeated construct reports again, once in the new cycle.
	report("first", 5)
	if reported() != packageReportsLimit+2 {
		t.Fatalf("a repeated construct reported %d times in a new cycle", reported()-packageReportsLimit-1)
	}
}

func TestPackageConditionsGivenAsObjectsAreCheckedOncePerObject(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	provider := f.dataProvider()
	kept := func() int {
		provider.packageChecksMu.RLock()
		defer provider.packageChecksMu.RUnlock()
		return len(provider.packageChecks)
	}
	items := []interface{}{
		map[string]interface{}{"attribute": "country", "operator": "equals", "value": "nl"},
		map[string]interface{}{"not": []interface{}{map[string]interface{}{"attribute": "plan", "operator": "equalsIgnoringCase", "value": "PRO"}}},
	}
	known := items[:1]
	for attempt := 0; attempt < 3; attempt++ {
		if !api.MatchConditions(known, Context{"country": "nl"}) {
			t.Fatal("known conditions as a list")
		}
	}
	if kept() != 1 {
		t.Fatalf("kept %d checks for one list", kept())
	}
	// A longer list over the same items is other conditions, checked apart.
	if api.MatchConditions(items, Context{"country": "nl", "plan": "free"}) {
		t.Fatal("a longer list over the same items took the shorter one's check")
	}
	// Built in code, new on each call, with a typed leaf: reported once.
	for attempt := 0; attempt < 3; attempt++ {
		built := map[string]interface{}{"not": []interface{}{PlainCondition{Attribute: "country", Operator: "equalsIgnoringCase", Value: conditionValue("NL")}}}
		if api.MatchConditions(built, Context{"country": "de"}) {
			t.Fatal("conditions built in code matched")
		}
		typed := NotCondition{Not: []Condition{PlainCondition{Attribute: "country", Operator: "equalsIgnoringCase", Value: conditionValue("NL")}}}
		if api.MatchConditions(typed, Context{"country": "de"}) {
			t.Fatal("typed conditions matched")
		}
	}
	// Conditions given as objects report a construct once per entry.
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reported %d times", len(got))
	}
}

func TestASegmentThatFailsClosedFailsAPackagesWholeBlock(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	for _, conditions := range []interface{}{`{"not":["future"]}`, map[string]interface{}{"not": []interface{}{"future"}}, `{"or":[{"not":["future"]},{"attribute":"country","operator":"equals","value":"nl"}]}`} {
		matched := true
		api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "entry", Context: Context{"country": "de"}}, func(scope PackageEvaluationScope) {
			matched = scope.MatchConditions(conditions, nil)
		})
		if matched {
			t.Fatalf("%v matched", conditions)
		}
	}
	got := recorded.code("condition_unsupported")
	if len(got) != 1 || got[0].Details["entityType"] != "segment" || got[0].Details["entityKey"] != "future" {
		t.Fatalf("diagnostics %v", got)
	}
}

func TestPackageConditionChecksAreSafeAcrossGoroutines(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	input := func(string) (interface{}, bool) { return float64(5), true }
	readers := map[string]ConditionReader{"input": input}
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func(worker int) {
			defer group.Done()
			for index := 0; index < 200; index++ {
				known := `{"input":"total","operator":"lessThan","valueFrom":{"variable":"limit"}}`
				if index%2 == 0 {
					known = fmt.Sprintf(`{"input":"total","operator":"lessThan","value":%d}`, 6+index%7)
				}
				if !api.MatchConditions(known, nil, MatchConditionsOptions{Type: "schema", Key: fmt.Sprint(worker), Readers: readers}) {
					t.Error("an input below a global variable")
					return
				}
				api.MatchConditions(`{"input":"total","operator":"lessThanOrSo","value":1}`, nil, MatchConditionsOptions{Type: "schema", Key: fmt.Sprint(worker), Readers: readers})
			}
		}(worker)
	}
	group.Wait()
	if got := recorded.code("condition_unsupported"); len(got) != 8 {
		t.Fatalf("expected one report per entry, got %d", len(got))
	}
}

func TestPackageConditionsBuiltFromGoTypesAreCheckedAsTheyAre(t *testing.T) {
	plain := PlainCondition{Attribute: "country", Operator: OperatorEquals, Value: conditionValue("nl")}
	group := AndCondition{And: []Condition{plain, NotCondition{Not: []Condition{plain}}}}
	for name, conditions := range map[string]Condition{"plain": plain, "group": group} {
		if allocations := testing.AllocsPerRun(100, func() { findUnsupportedCondition(conditions, nil) }); allocations != 0 {
			t.Fatalf("%s: checking allocated %v times", name, allocations)
		}
	}
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	if !api.MatchConditions(plain, Context{"country": "nl"}) || api.MatchConditions(plain, Context{"country": "de"}) {
		t.Fatal("a PlainCondition")
	}
	unknown := NotCondition{Not: []Condition{PlainCondition{Attribute: "country", Operator: "equalsIgnoringCase", Value: conditionValue("NL")}}}
	for attempt := 0; attempt < 3; attempt++ {
		if api.MatchConditions(unknown, Context{"country": "de"}) {
			t.Fatal("not around an operator this SDK does not know")
		}
	}
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reported %d times", len(got))
	}
}

func TestPackageReportsAreKeptPerEntryNotPerText(t *testing.T) {
	f, api, recorded := packageConditionsInstance(t)
	defer f.Close()
	for index := 0; index < 50; index++ {
		api.MatchConditions(fmt.Sprintf(`{"attribute":"country","operator":"equalsIgnoringCase","value":"%d"}`, index), nil, MatchConditionsOptions{Type: "schema", Key: "entry"})
	}
	if got := recorded.code("condition_unsupported"); len(got) != 1 {
		t.Fatalf("reported %d times", len(got))
	}
	provider := f.dataProvider()
	provider.packageChecksMu.RLock()
	defer provider.packageChecksMu.RUnlock()
	if len(provider.packageReports) != 1 || len(provider.packageChecks) != 50 {
		t.Fatalf("kept %d reports and %d checks", len(provider.packageReports), len(provider.packageChecks))
	}
}

func TestThePackageParseCacheIsBounded(t *testing.T) {
	f, api, _ := packageConditionsInstance(t)
	defer f.Close()
	for index := 0; index < expressionCacheLimit+500; index++ {
		if !api.MatchConditions(fmt.Sprintf(`{"attribute":"country","operator":"notEquals","value":"%d"}`, index), Context{"country": "nl"}) {
			t.Fatal("known conditions as text")
		}
	}
	if count := f.dataProvider().getCachedExpressionCount(); count > expressionCacheLimit {
		t.Fatalf("kept %d parsed texts", count)
	}
}
