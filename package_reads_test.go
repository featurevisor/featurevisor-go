package featurevisor

import (
	"encoding/json"
	"testing"
)

const packageReadsDatafile = `{
  "schemaVersion": "4",
  "revision": "1",
  "segments": {},
  "features": {
    "checkout": {
      "bucketBy": "userId",
      "traffic": [{ "key": "everyone", "conditions": "*", "percentage": 100000 }],
      "variablesSchema": { "limits": { "type": "object", "defaultValue": { "rows": 5 } } }
    }
  },
  "variables": {
    "limit": {
      "type": "integer",
      "defaultValue": 10,
      "overrides": [
        { "key": "nl", "conditions": [{ "attribute": "country", "operator": "equals", "value": "nl" }], "value": 20 }
      ]
    },
    "list": { "type": "object", "defaultValue": { "items": ["a", "b"] } },
    "loop": {
      "type": "integer",
      "defaultValue": 1,
      "overrides": [
        { "key": "self", "conditions": [{ "variable": "loop", "operator": "equals", "value": 1 }], "value": 2 }
      ]
    }
  }
}`

func packageReadsSetup(t *testing.T) (*Featurevisor, FeaturevisorModuleApi, *[]string) {
	t.Helper()
	level := LogLevelError
	reported := []string{}
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: packageReadsDatafile,
		Context:  Context{"userId": "user-1", "country": "nl", "account": map[string]interface{}{"plan": "paid"}},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			reported = append(reported, diagnostic.Code)
		},
	})
	t.Cleanup(f.Close)
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	return f, api, &reported
}

func readFrom(api FeaturevisorModuleApi, source string, context Context) (interface{}, bool) {
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(source), &parsed); err != nil {
		panic(err)
	}
	var value interface{}
	var present bool
	api.Read(PackageEvaluationRequest{Type: "schema", Key: "signUp", Context: context}, func(scope PackageEvaluationScope) {
		value, present = scope.Read(parsed)
	})
	return value, present
}

func TestPackageReadsAttributesAndVariables(t *testing.T) {
	_, api, _ := packageReadsSetup(t)
	cases := []struct {
		source  string
		context Context
		want    interface{}
		present bool
	}{
		{`{"attribute": "country"}`, nil, "nl", true},
		{`{"attribute": "account.plan"}`, nil, "paid", true},
		{`{"attribute": "missing"}`, nil, nil, false},
		{`{"variable": "limit"}`, nil, float64(20), true},
		{`{"variable": "limit"}`, Context{"country": "de"}, float64(10), true},
		{`{"variable": "list", "path": ["items", 1]}`, nil, "b", true},
		{`{"feature": "checkout", "variable": "limits", "path": ["rows"]}`, nil, float64(5), true},
		{`{"variable": "missing"}`, nil, nil, false},
	}
	for _, testCase := range cases {
		value, present := readFrom(api, testCase.source, testCase.context)
		if present != testCase.present {
			t.Fatalf("%s: expected a value %v, got %v", testCase.source, testCase.present, present)
		}
		if present && mustJSON(value) != mustJSON(testCase.want) {
			t.Fatalf("%s: expected %v, got %v", testCase.source, testCase.want, value)
		}
	}
}

func mustJSON(value interface{}) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func TestPackageReadsStickyValues(t *testing.T) {
	f, api, _ := packageReadsSetup(t)
	f.SetStickyVariables(StickyVariables{"limit": 7})
	if value, _ := readFrom(api, `{"variable": "limit"}`, nil); mustJSON(value) != "7" {
		t.Fatalf("expected the sticky value, got %v", value)
	}
}

func TestPackageReadFailureFailsOnlyItselfInReadAndAllOfEvaluate(t *testing.T) {
	_, api, reported := packageReadsSetup(t)
	if value, present := readFrom(api, `{"variable": "loop"}`, nil); present {
		t.Fatalf("a read that fails has no value, got %v", value)
	}
	if len(*reported) != 1 || (*reported)[0] != "evaluation_error" {
		t.Fatalf("expected one evaluation_error, got %v", *reported)
	}

	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "signUp"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		scope.Read(map[string]interface{}{"variable": "loop"})
		// What the callback does with the failure changes nothing.
		return PackageAnswer{Reason: "valid", Details: map[string]interface{}{}}, nil
	})
	if evaluation.Reason != EvaluationReasonError {
		t.Fatalf("expected the evaluation to fail, got %s", evaluation.Reason)
	}
}
