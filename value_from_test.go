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

func TestPackageReadersStayWithThePackage(t *testing.T) {
	// A variable an input is compared with is evaluated as itself, so its own
	// overrides, reading an attribute, are answered without the package's readers.
	level := LogLevelFatal
	seen := 0
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion":"4","revision":"1","segments":{},"features":{},
		 "variables":{"limit":{"type":"integer","defaultValue":10,"overrides":[{"key":"dutch","conditions":{"attribute":"country","operator":"equals","value":"nl"},"value":20}]}}}`,
		LogLevel: &level,
	})
	defer f.Close()
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	readers := map[string]ConditionReader{"input": func(path string) (interface{}, bool) {
		seen++
		return float64(15), true
	}}
	conditions := `{"input":"total","operator":"lessThan","valueFrom":{"variable":"limit"}}`
	if api.MatchConditions(conditions, Context{"country": "de"}, MatchConditionsOptions{Readers: readers}) {
		t.Fatal("15 is below the default 10")
	}
	if !api.MatchConditions(conditions, Context{"country": "nl"}, MatchConditionsOptions{Readers: readers}) {
		t.Fatal("15 is below the Dutch 20")
	}
	if seen != 2 {
		t.Fatalf("the reader read %d times", seen)
	}
}
