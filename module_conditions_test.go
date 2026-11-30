package featurevisor

import (
	"reflect"
	"testing"
)

// MatchConditions on the module API, as the JavaScript SDK's moduleConditions.spec.ts pins it.
const moduleConditionsDatafile = `{"schemaVersion":"4","revision":"1",
 "segments":{
   "dutch":{"hash":"d1","conditions":[{"attribute":"country","operator":"equals","value":"nl"}]},
   "payingDutch":{"hash":"p1","conditions":{"and":["dutch",{"feature":"paid"}]}}},
 "features":{"paid":{"hash":"f1","bucketBy":"userId","traffic":[{"key":"everyone","conditions":"*","percentage":100000}]}},
 "variables":{}}`

func moduleConditionsSetup(t *testing.T, modules ...*FeaturevisorModule) (FeaturevisorModuleApi, *[]string) {
	t.Helper()
	diagnostics := []string{}
	level := LogLevelError
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: moduleConditionsDatafile,
		Context:  Context{"country": "nl"},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			diagnostics = append(diagnostics, diagnostic.Code)
		},
	})
	for _, module := range modules {
		f.AddModule(module)
	}
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "@featurevisor/schemas", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	return api, &diagnostics
}

func TestMatchConditionsAnswersAttributesSegmentsAndFeatureLeaves(t *testing.T) {
	api, diagnostics := moduleConditionsSetup(t)
	checks := []struct {
		conditions interface{}
		context    Context
		expected   bool
	}{
		{"*", nil, true},
		{[]interface{}{map[string]interface{}{"attribute": "country", "operator": "equals", "value": "nl"}}, nil, true},
		{"dutch", Context{"country": "de"}, false},
		// A segment that reads a feature runs it through the getters, in one session.
		{"payingDutch", nil, true},
		{map[string]interface{}{"not": []interface{}{map[string]interface{}{"feature": "paid"}}}, nil, false},
		// Conditions as JSON text, as Core writes them by default.
		{`["dutch"]`, nil, true},
	}
	for index, check := range checks {
		if actual := api.MatchConditions(check.conditions, check.context); actual != check.expected {
			t.Fatalf("check %d: %v gave %v", index, check.conditions, actual)
		}
	}
	if len(*diagnostics) != 0 {
		t.Fatalf("diagnostics %v", *diagnostics)
	}
}

func TestMatchConditionsReadsLeavesOnlyThePackageKnows(t *testing.T) {
	api, _ := moduleConditionsSetup(t)
	value := map[string]interface{}{"accountType": "business", "password": "a", "confirm": "a"}
	readers := MatchConditionsOptions{Readers: map[string]ConditionReader{
		"input": func(path string) (interface{}, bool) {
			found, ok := value[path]
			return found, ok
		},
	}}
	leaf := func(input string, operator string, compared interface{}) map[string]interface{} {
		return map[string]interface{}{"input": input, "operator": operator, "value": compared}
	}
	same := map[string]interface{}{"input": "confirm", "operator": "equals", "valueFrom": map[string]interface{}{"input": "password"}}

	if !api.MatchConditions(map[string]interface{}{"and": []interface{}{"dutch", leaf("accountType", "equals", "business")}}, nil, readers) {
		t.Fatal("a reader leaf beside a segment")
	}
	if !api.MatchConditions(same, nil, readers) {
		t.Fatal("two equal reads")
	}
	value["confirm"] = "b"
	if api.MatchConditions(same, nil, readers) {
		t.Fatal("two different reads")
	}
	value["confirm"] = "a"
	// "value" is always a value, even an object naming a reader.
	if api.MatchConditions(leaf("confirm", "equals", map[string]interface{}{"input": "password"}), nil, readers) {
		t.Fatal("value read as a reader")
	}
	// A pattern read from a value never runs, nor a source no reader answers.
	if api.MatchConditions(map[string]interface{}{"input": "confirm", "operator": "matches", "valueFrom": map[string]interface{}{"input": "password"}}, nil, readers) {
		t.Fatal("pattern read from a value")
	}
	if api.MatchConditions(map[string]interface{}{"input": "confirm", "operator": "equals", "valueFrom": map[string]interface{}{"attribute": "country"}}, nil, readers) {
		t.Fatal("source no reader answers")
	}
	// Without a reader for its kind, a leaf does not match.
	if api.MatchConditions(leaf("accountType", "equals", "business"), nil) {
		t.Fatal("leaf without a reader")
	}
	// Absent differs from null.
	if !api.MatchConditions(map[string]interface{}{"input": "missing", "operator": "notExists"}, nil, readers) {
		t.Fatal("absent exists")
	}
	if api.MatchConditions(map[string]interface{}{"input": "missing", "operator": "isNull"}, nil, readers) {
		t.Fatal("absent is null")
	}
	// Without a value to compare, JavaScript compares with undefined, which only an absent read equals.
	value["nothing"] = nil
	if !api.MatchConditions(map[string]interface{}{"input": "missing", "operator": "equals"}, nil, readers) {
		t.Fatal("absent equals undefined")
	}
	if api.MatchConditions(map[string]interface{}{"input": "nothing", "operator": "equals"}, nil, readers) {
		t.Fatal("null equals undefined")
	}
	if !api.MatchConditions(map[string]interface{}{"input": "nothing", "operator": "notEquals"}, nil, readers) {
		t.Fatal("null is not undefined")
	}
	if api.MatchConditions(map[string]interface{}{"input": "nothing", "operator": "equals", "valueFrom": map[string]interface{}{"input": "missing"}}, nil, readers) {
		t.Fatal("null equals an absent read")
	}
}

func TestMatchConditionsFeatureLeavesReachModulesAsDependenciesOfTheEntry(t *testing.T) {
	seen := []EvaluationDependency{}
	observer := &FeaturevisorModule{Name: "observer", AfterEvaluation: func(evaluation Evaluation, options EvaluateOptions) Evaluation {
		if options.DependencyOf != nil {
			seen = append(seen, *options.DependencyOf)
		}
		return evaluation
	}}
	api, _ := moduleConditionsSetup(t, observer)
	if !api.MatchConditions([]interface{}{map[string]interface{}{"feature": "paid"}}, nil, MatchConditionsOptions{Type: "schema", Key: "signUp"}) {
		t.Fatal("feature leaf")
	}
	if !reflect.DeepEqual(seen, []EvaluationDependency{{Type: "schema", Key: "signUp"}}) {
		t.Fatalf("dependencies %#v", seen)
	}
}

func TestEvaluateRunsTheModulesForTheEntryAsAGetterDoesAndAnswersInOneSession(t *testing.T) {
	before := []string{}
	after := []EvaluationDependency{}
	geo := &FeaturevisorModule{
		Name: "geo",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.Key != "" {
				before = append(before, string(options.Type)+" "+options.Key+" "+options.Context["country"].(string))
			}
			// A module that adds context, as one reading a request's country would.
			context := Context{}
			for key, value := range options.Context {
				context[key] = value
			}
			context["country"] = "nl"
			options.Context = context
			return options
		},
		AfterEvaluation: func(evaluation Evaluation, options EvaluateOptions) Evaluation {
			if options.DependencyOf != nil {
				after = append(after, *options.DependencyOf)
			}
			return evaluation
		},
	}
	api, _ := moduleConditionsSetup(t, geo)

	result := map[string]interface{}{}
	api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "signUp", Context: Context{"country": "de"}}, func(scope PackageEvaluationScope) {
		result["country"] = scope.Context["country"]
		result["dutch"] = scope.MatchConditions("dutch", nil)
		result["paid"] = scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "paid"}}, nil)
		result["payingDutch"] = scope.MatchConditions("payingDutch", nil)
	})

	if !reflect.DeepEqual(result, map[string]interface{}{"country": "nl", "dutch": true, "paid": true, "payingDutch": true}) {
		t.Fatalf("result %#v", result)
	}
	if !reflect.DeepEqual(before, []string{"schema signUp de"}) {
		t.Fatalf("before %#v", before)
	}
	// The feature is read once in the evaluation's session, for the entry.
	if !reflect.DeepEqual(after, []EvaluationDependency{{Type: "schema", Key: "signUp"}}) {
		t.Fatalf("after %#v", after)
	}
}

func TestMatchConditionsThatCannotBeAnsweredReportEvaluationError(t *testing.T) {
	api, diagnostics := moduleConditionsSetup(t)
	readers := MatchConditionsOptions{Readers: map[string]ConditionReader{
		"input": func(path string) (interface{}, bool) { panic("broken reader") },
	}}
	if api.MatchConditions(map[string]interface{}{"input": "x", "operator": "equals", "value": 1}, nil, readers) {
		t.Fatal("a broken reader matched")
	}
	if !reflect.DeepEqual(*diagnostics, []string{"evaluation_error"}) {
		t.Fatalf("diagnostics %v", *diagnostics)
	}
}

func TestMatchConditionsReportsJSONTextThatDoesNotParseOnEveryCall(t *testing.T) {
	api, diagnostics := moduleConditionsSetup(t)
	for i := 0; i < 2; i++ {
		if api.MatchConditions(`{"attribute":`, nil) {
			t.Fatal("text that does not parse matched")
		}
	}
	if !reflect.DeepEqual(*diagnostics, []string{"conditions_parse_error", "conditions_parse_error"}) {
		t.Fatalf("diagnostics %v", *diagnostics)
	}
}

func TestModulesListedForEvaluationsStayAsTheyWereAfterChanges(t *testing.T) {
	manager := newModulesManager(modulesManagerOptions{})
	first := &FeaturevisorModule{Name: "first"}
	manager.Add(first)
	listed := manager.GetAll()
	manager.Add(&FeaturevisorModule{Name: "second"})
	manager.Remove("first")
	if len(listed) != 1 || listed[0] != first {
		t.Fatalf("an earlier list changed: %v", listed)
	}
	if all := manager.GetAll(); len(all) != 1 || all[0].Name != "second" {
		t.Fatalf("modules now %v", all)
	}
}
