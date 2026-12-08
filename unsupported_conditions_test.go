package featurevisor

import (
	"encoding/json"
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
