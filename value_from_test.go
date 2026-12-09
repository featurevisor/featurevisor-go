package featurevisor

import (
	"testing"
)

// valueFromInstance builds an instance whose feature "subject" is on where its
// rule's conditions match, counting the evaluations of each variable read as a
// dependency.
func valueFromInstance(t *testing.T, conditions string, features string, variables string) (*Featurevisor, map[string]int) {
	t.Helper()
	if features != "" {
		features = "," + features
	}
	reads := map[string]int{}
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},
		 "features":{"subject":{"bucketBy":"userId","traffic":[{"key":"subject","conditions":` + conditions + `,"percentage":100000}]}` + features + `},
		 "variables":{` + variables + `}}`,
		LogLevel: &level,
		Modules: []*FeaturevisorModule{{Name: "counter", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.DependencyOf != nil && options.VariableKey != nil {
				reads[options.FeatureKey+"/"+*options.VariableKey]++
			}
			return options
		}}},
	})
	return f, reads
}

func TestAVariableWithNoValueIsEvaluatedOnceForTwoComparisons(t *testing.T) {
	// Two comparisons reading the same variable, which has no value, share the dependency memo.
	f, reads := valueFromInstance(t,
		`[{"attribute":"a","operator":"notEquals","valueFrom":{"feature":"closed","variable":"threshold"}},
		  {"attribute":"b","operator":"notIn","valueFrom":{"feature":"closed","variable":"threshold"}}]`,
		`"closed":{"bucketBy":"userId","variablesSchema":{"threshold":{"type":"integer","defaultValue":4000}},"traffic":[{"key":"everyone","conditions":"*","percentage":0}]}`,
		``)
	defer f.Close()
	if !f.IsEnabled("subject", Context{"userId": "user-1", "a": 1, "b": 2}) {
		t.Fatal("negative operators against a missing other side")
	}
	if reads["closed/threshold"] != 1 {
		t.Fatalf("evaluated %d times", reads["closed/threshold"])
	}
}

func TestTheOtherSideIsNotReadWhenTheLeftSideIsMissing(t *testing.T) {
	f, reads := valueFromInstance(t,
		`{"attribute":"cartTotal","operator":"notEquals","valueFrom":{"variable":"threshold"}}`, ``,
		`"threshold":{"type":"integer","defaultValue":4000}`)
	defer f.Close()
	if f.IsEnabled("subject", Context{"userId": "user-1"}) {
		t.Fatal("a missing left side matched")
	}
	if reads["/threshold"] != 0 {
		t.Fatalf("read the other side %d times", reads["/threshold"])
	}
	if !f.IsEnabled("subject", Context{"userId": "user-1", "cartTotal": 100}) || reads["/threshold"] != 1 {
		t.Fatalf("a present left side, read %d times", reads["/threshold"])
	}
}

func TestOperatorsThatTakeNoValueNeverCompareWithARead(t *testing.T) {
	variables := `"pattern":{"type":"string","defaultValue":".*"},"empty":{"type":"string","defaultValue":""},"nothing":{"type":"string","defaultValue":null}`
	for _, operator := range []string{"exists", "notExists", "isNull", "notNull", "empty", "notEmpty", "matches", "notMatches"} {
		for _, conditions := range []string{
			`{"attribute":"left","operator":"` + operator + `","valueFrom":{"attribute":"other"}}`,
			`{"attribute":"left","operator":"` + operator + `","valueFrom":{"variable":"pattern"}}`,
			`{"variable":"empty","operator":"` + operator + `","valueFrom":{"attribute":"other"}}`,
			`{"variable":"nothing","operator":"` + operator + `","valueFrom":{"variable":"empty"}}`,
		} {
			f, _ := valueFromInstance(t, conditions, ``, variables)
			if f.IsEnabled("subject", Context{"userId": "user-1", "left": "", "other": ".*"}) {
				t.Errorf("%s matched", conditions)
			}
			f.Close()
		}
	}
}

func TestAVariableWithNoValueIsMissingOnEitherSide(t *testing.T) {
	closed := `"closed":{"bucketBy":"userId","variablesSchema":{"threshold":{"type":"integer","defaultValue":4000},"limits":{"type":"object","defaultValue":{"free":4000}}},"traffic":[{"key":"everyone","conditions":"*","percentage":0}]}`
	for conditions, expected := range map[string]bool{
		// On the left, nothing matches.
		`{"variable":"threshold","feature":"closed","operator":"notEquals","valueFrom":{"attribute":"cartTotal"}}`:              false,
		`{"variable":"limits","feature":"closed","path":["free"],"operator":"notEquals","valueFrom":{"attribute":"cartTotal"}}`: false,
		// On the other side, only negative operators match.
		`{"attribute":"cartTotal","operator":"notEquals","valueFrom":{"feature":"closed","variable":"threshold"}}`: true,
		`{"attribute":"cartTotal","operator":"equals","valueFrom":{"feature":"closed","variable":"threshold"}}`:    false,
		// Compared with a literal, a variable with no value read whole is null, as it always was,
		// with no path or an empty one.
		`{"variable":"threshold","feature":"closed","operator":"isNull"}`:              true,
		`{"variable":"threshold","feature":"closed","operator":"equals","value":null}`: true,
		`{"variable":"threshold","feature":"closed","path":[],"operator":"isNull"}`:    true,
		`{"variable":"threshold","feature":"closed","path":[],"operator":"notExists"}`: false,
		// A path into it finds nothing.
		`{"variable":"limits","feature":"closed","path":["free"],"operator":"isNull"}`: false,
		// Read through valueFrom, it is missing, with an empty path too.
		`{"attribute":"cartTotal","operator":"notEquals","valueFrom":{"feature":"closed","variable":"threshold","path":[]}}`: true,
		`{"attribute":"cartTotal","operator":"equals","valueFrom":{"feature":"closed","variable":"threshold","path":[]}}`:    false,
	} {
		f, _ := valueFromInstance(t, conditions, closed, ``)
		if actual := f.IsEnabled("subject", Context{"userId": "user-1", "cartTotal": 4000}); actual != expected {
			t.Errorf("%s: expected %v, got %v", conditions, expected, actual)
		}
		f.Close()
	}
}

func TestANullVariableIsPresent(t *testing.T) {
	variables := `"nothing":{"type":"string","defaultValue":null}`
	for conditions, expected := range map[string]bool{
		`{"attribute":"left","operator":"equals","valueFrom":{"variable":"nothing"}}`:    true,
		`{"attribute":"left","operator":"notEquals","valueFrom":{"variable":"nothing"}}`: false,
		`{"variable":"nothing","operator":"equals","valueFrom":{"attribute":"left"}}`:    true,
	} {
		f, _ := valueFromInstance(t, conditions, ``, variables)
		if actual := f.IsEnabled("subject", Context{"userId": "user-1", "left": nil}); actual != expected {
			t.Errorf("%s: expected %v, got %v", conditions, expected, actual)
		}
		f.Close()
	}
}

func TestReadsInsideASegmentUseTheDependencySession(t *testing.T) {
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1",
		 "segments":{"overThreshold":{"conditions":{"attribute":"cartTotal","operator":"greaterThanOrEquals","valueFrom":{"variable":"threshold"}}},
		   "abroad":{"conditions":{"attribute":"shipping","operator":"notEquals","valueFrom":{"attribute":"billing"}}}},
		 "features":{"banner":{"bucketBy":"userId","traffic":[{"key":"rule","conditions":{"and":["overThreshold",{"not":["abroad"]}]},"percentage":100000}]}},
		 "variables":{"threshold":{"type":"integer","defaultValue":4000,"overrides":[{"key":"dutch","conditions":{"attribute":"country","operator":"equals","value":"nl"},"value":5000}]}}}`,
		LogLevel: &level,
	})
	defer f.Close()
	for _, check := range []struct {
		context Context
		want    bool
	}{
		{Context{"userId": "user-1", "cartTotal": 4500, "shipping": "de", "billing": "de"}, true},
		{Context{"userId": "user-1", "cartTotal": 4500, "shipping": "de", "billing": "de", "country": "nl"}, false},
		{Context{"userId": "user-1", "cartTotal": 4500, "shipping": "nl", "billing": "de"}, false},
		{Context{"userId": "user-1", "cartTotal": 4500, "billing": "de"}, true},
	} {
		if actual := f.IsEnabled("banner", check.context); actual != check.want {
			t.Errorf("%v: expected %v, got %v", check.context, check.want, actual)
		}
	}
}

func TestASegmentKeepsWhetherItsConditionsReadAttributesAlone(t *testing.T) {
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1",
		 "segments":{"grouped":{"conditions":[{"or":[{"attribute":"country","operator":"equals","value":"nl"},{"not":[{"attribute":"device","operator":"equals","value":"desktop"}]}]}]},
		   "twoAttributes":{"conditions":{"attribute":"shipping","operator":"notEquals","valueFrom":{"attribute":"billing"}}},
		   "readsVariable":{"conditions":{"attribute":"cartTotal","operator":"greaterThanOrEquals","valueFrom":{"variable":"threshold"}}},
		   "variable":{"conditions":[{"variable":"threshold","operator":"equals","value":4000}]},
		   "feature":{"conditions":[{"attribute":"country","operator":"equals","value":"nl"},{"feature":"banner"}]}},
		 "features":{"banner":{"bucketBy":"userId","traffic":[{"key":"rule","conditions":"*","percentage":100000}]}},
		 "variables":{"threshold":{"type":"integer","defaultValue":4000}}}`,
		LogLevel: &level,
	})
	defer f.Close()
	for key, want := range map[string]bool{"grouped": true, "twoAttributes": true, "readsVariable": false, "variable": false, "feature": false} {
		if actual := f.instanceEvaluationDataProvider.getSegmentForEvaluation(key).attributeOnly; actual != want {
			t.Errorf("%s: expected %v, got %v", key, want, actual)
		}
	}
}

func TestAPackageThatChangesItsConditionsGetsAnswersForThem(t *testing.T) {
	level := LogLevelWarn
	others := []string{}
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{}}`,
		Context:  Context{"country": "nl"},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			others = append(others, diagnostic.Code)
		},
	})
	defer f.Close()
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	readers := map[string]ConditionReader{"input": func(string) (interface{}, bool) { return "nl", true }}
	leaf := map[string]interface{}{"attribute": "country", "operator": "equals", "value": "nl"}
	read := map[string]interface{}{"input": "country", "operator": "equals", "value": "be"}
	conditions := []interface{}{map[string]interface{}{"or": []interface{}{leaf, read}}}
	match := func() (matched bool) {
		api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "signUp"}, func(scope PackageEvaluationScope) {
			matched = scope.MatchConditions(conditions, readers)
		})
		return matched
	}
	if !match() {
		t.Fatal("expected the first match")
	}
	// The same objects, changed after the first match, are matched as they are now.
	leaf["value"] = "de"
	if match() {
		t.Fatal("expected no match once the attribute's value changed")
	}
	read["value"] = "nl"
	if !match() {
		t.Fatal("expected a match once the input's value changed")
	}
	if len(others) > 0 {
		t.Fatalf("unexpected diagnostics %v", others)
	}
}

func TestPackageReadersStayWithThePackage(t *testing.T) {
	// A variable a package's conditions read is evaluated as itself. Its own override
	// reads another variable through valueFrom, which the package's reader named
	// "variable" would answer instead if the readers reached the variable's evaluation.
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{},
		 "variables":{
		  "threshold":{"type":"integer","defaultValue":100},
		  "limit":{"type":"integer","defaultValue":10,"overrides":[{"key":"big","conditions":{"attribute":"cartTotal","operator":"greaterThan","valueFrom":{"variable":"threshold"}},"value":20}]}}}`,
		LogLevel: &level,
	})
	defer f.Close()
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	leaked := 0
	readers := map[string]ConditionReader{
		"input": func(path string) (interface{}, bool) { return float64(15), true },
		"variable": func(path string) (interface{}, bool) {
			leaked++
			return float64(0), true
		},
	}
	conditions := `{"variable":"limit","operator":"greaterThan","valueFrom":{"input":"total"}}`
	options := MatchConditionsOptions{Type: "schema", Key: "order", Readers: readers}
	// A cart of 50 is not above the threshold of 100, so the limit stays 10, below 15.
	if api.MatchConditions(conditions, Context{"cartTotal": 50}, options) {
		t.Fatal("the variable's override read the package's reader")
	}
	// A cart of 150 is, so the limit is 20, above 15.
	if !api.MatchConditions(conditions, Context{"cartTotal": 150}, options) {
		t.Fatal("the variable's override did not apply")
	}
	matched := false
	api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "order", Context: Context{"cartTotal": 50}}, func(scope PackageEvaluationScope) {
		matched = scope.MatchConditions(conditions, readers)
	})
	if matched {
		t.Fatal("the variable's override read the package's reader in an evaluation")
	}
	if leaked != 0 {
		t.Fatalf("the reader named variable was read %d times", leaked)
	}
}

func TestAFeaturesRulesReadingAVariableItDoesNotHaveDoNotFail(t *testing.T) {
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{
		 "self":{"bucketBy":"userId","variablesSchema":{"color":{"type":"string","defaultValue":"red"}},"traffic":[
		   {"key":"reads","conditions":{"feature":"self","variable":"missing","operator":"equals","value":1},"percentage":100000},
		   {"key":"fallback","conditions":"*","percentage":100000}]},
		 "loop":{"bucketBy":"userId","variablesSchema":{"color":{"type":"string","defaultValue":"red"}},"traffic":[
		   {"key":"reads","conditions":{"feature":"loop","variable":"color","operator":"equals","value":"red"},"percentage":100000}]}}}`,
		LogLevel: &level,
	})
	defer f.Close()
	context := Context{"userId": "user-1"}
	// Read from the feature's own rules, a variable it does not have is missing, from every getter.
	if evaluation := f.EvaluateFlag("self", context); evaluation.Reason != EvaluationReasonRule || *evaluation.RuleKey != "fallback" {
		t.Fatalf("flag: %+v", evaluation)
	}
	if evaluation := f.EvaluateVariable("self", "color", context); evaluation.Reason != EvaluationReasonVariableDefault || evaluation.VariableValue != "red" {
		t.Fatalf("its variable: %+v", evaluation)
	}
	if evaluation := f.EvaluateVariable("self", "missing", context); evaluation.Reason != EvaluationReasonVariableNotFound {
		t.Fatalf("the variable it does not have: %+v", evaluation)
	}
	if evaluation := f.EvaluateVariation("self", context); evaluation.Reason == EvaluationReasonError {
		t.Fatalf("variation: %+v", evaluation)
	}
	// A variable it has, read from its own rules, is still a cycle.
	if evaluation := f.EvaluateFlag("loop", context); evaluation.Reason != EvaluationReasonError {
		t.Fatalf("a real cycle: %+v", evaluation)
	}
}

func TestAFeatureLeafIsReadAsWritten(t *testing.T) {
	level := LogLevelFatal
	for leaf, want := range map[string]bool{
		`{"feature":"on"}`:                         true,
		`{"feature":"on","enabled":null}`:          true,
		`{"feature":"on","enabled":true}`:          true,
		`{"feature":"on","enabled":"true"}`:        false,
		`{"feature":"off","enabled":false}`:        true,
		`{"feature":"off","enabled":0}`:            false,
		`{"feature":"on","variation":"treatment"}`: true,
		`{"feature":"on","variation":"control"}`:   false,
		`{"feature":"on","variation":null}`:        false,
		`{"feature":"on","variation":1}`:           false,
	} {
		f := CreateFeaturevisor(FeaturevisorOptions{
			Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{
			 "on":{"bucketBy":"userId","variations":[{"value":"treatment"}],"traffic":[{"key":"all","conditions":"*","percentage":100000,"allocation":[{"variation":"treatment","range":[0,100000]}]}]},
			 "off":{"bucketBy":"userId","traffic":[{"key":"all","conditions":"*","percentage":0}]},
			 "subject":{"bucketBy":"userId","traffic":[{"key":"leaf","conditions":` + leaf + `,"percentage":100000},{"key":"fallback","conditions":"*","percentage":0}]}}}`,
			LogLevel: &level,
		})
		evaluation := f.EvaluateFlag("subject", Context{"userId": "user-1"})
		if evaluation.Reason == EvaluationReasonError || f.IsEnabled("subject", Context{"userId": "user-1"}) != want {
			t.Errorf("%s: expected %v, got %+v", leaf, want, evaluation)
		}
		f.Close()
	}
}
