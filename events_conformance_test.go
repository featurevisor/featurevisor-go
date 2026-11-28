package featurevisor

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"testing"
)

// Runs conformance/sdk-events.json: the keys of context_set and the segments of datafile_set.
type eventsFixture struct {
	Kind          string `json:"kind"`
	SchemaVersion int    `json:"schemaVersion"`
	ContextCases  []struct {
		Name         string  `json:"name"`
		Context      Context `json:"context"`
		ChildContext Context `json:"childContext"`
		Operations   []struct {
			Target  string          `json:"target"`
			Replace bool            `json:"replace"`
			Context Context         `json:"context"`
			Expect  json.RawMessage `json:"expect"`
		} `json:"operations"`
	} `json:"contextCases"`
	DatafileCases []struct {
		Name    string `json:"name"`
		Initial *struct {
			Datafile json.RawMessage `json:"datafile"`
		} `json:"initial"`
		Operations []struct {
			Replace  bool            `json:"replace"`
			Datafile json.RawMessage `json:"datafile"`
			Expect   json.RawMessage `json:"expect"`
		} `json:"operations"`
	} `json:"datafileCases"`
}

func readEventsFixture(t *testing.T) eventsFixture {
	t.Helper()
	data, err := os.ReadFile("conformance/sdk-events.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture eventsFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.sdk-events" || fixture.SchemaVersion != 1 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	return fixture
}

// portableDetails reads event details as JSON does, with their lists in order.
func portableDetails(t *testing.T, value interface{}) map[string]interface{} {
	t.Helper()
	var raw []byte
	if message, ok := value.(json.RawMessage); ok {
		raw = message
	} else {
		var err error
		if raw, err = json.Marshal(value); err != nil {
			t.Fatal(err)
		}
	}
	var details map[string]interface{}
	if err := json.Unmarshal(raw, &details); err != nil {
		t.Fatal(err)
	}
	sortList := func(value interface{}) interface{} {
		items, ok := value.([]interface{})
		if !ok {
			return value
		}
		keys := make([]string, 0, len(items))
		for _, item := range items {
			keys = append(keys, item.(string))
		}
		sort.Strings(keys)
		return keys
	}
	for _, field := range []string{"keys", "features", "variables", "segments"} {
		if value, ok := details[field]; ok {
			details[field] = sortList(value)
		}
	}
	if sections, ok := details["sections"].(map[string]interface{}); ok {
		for key, value := range sections {
			sections[key] = sortList(value)
		}
	}
	return details
}

func TestContextSetKeysConformance(t *testing.T) {
	for _, testCase := range readEventsFixture(t).ContextCases {
		t.Run(testCase.Name, func(t *testing.T) {
			level := LogLevelFatal
			root := CreateFeaturevisor(FeaturevisorOptions{Context: testCase.Context, LogLevel: &level})
			childContext := testCase.ChildContext
			if childContext == nil {
				childContext = Context{}
			}
			child := root.Spawn(childContext)
			events := []EventDetails{}
			root.On(EventNameContextSet, func(details EventDetails) { events = append(events, details) })
			child.On(EventNameContextSet, func(details EventDetails) { events = append(events, details) })

			for index, operation := range testCase.Operations {
				events = events[:0]
				if operation.Target == "child" {
					child.SetContext(operation.Context, operation.Replace)
				} else {
					root.SetContext(operation.Context, operation.Replace)
				}
				if len(events) != 1 {
					t.Fatalf("operation %d: %d events", index, len(events))
				}
				actual, expected := portableDetails(t, events[0]), portableDetails(t, operation.Expect)
				if !reflect.DeepEqual(actual, expected) {
					t.Fatalf("operation %d:\n got %#v\nwant %#v", index, actual, expected)
				}
			}
		})
	}
}

func TestDatafileSetSegmentsConformance(t *testing.T) {
	for _, testCase := range readEventsFixture(t).DatafileCases {
		t.Run(testCase.Name, func(t *testing.T) {
			level := LogLevelFatal
			options := FeaturevisorOptions{LogLevel: &level}
			if testCase.Initial != nil {
				options.Datafile = string(testCase.Initial.Datafile)
			}
			f := CreateFeaturevisor(options)
			events := []EventDetails{}
			f.On(EventNameDatafileSet, func(details EventDetails) { events = append(events, details) })

			for index, operation := range testCase.Operations {
				events = events[:0]
				if !f.SetDatafile(string(operation.Datafile), operation.Replace) {
					t.Fatalf("operation %d: datafile rejected", index)
				}
				if len(events) != 1 {
					t.Fatalf("operation %d: %d events", index, len(events))
				}
				actual, expected := portableDetails(t, events[0]), portableDetails(t, operation.Expect)
				if !reflect.DeepEqual(actual, expected) {
					t.Fatalf("operation %d:\n got %#v\nwant %#v", index, actual, expected)
				}
			}
		})
	}
}

func TestContextSetKeysReadGoValues(t *testing.T) {
	level := LogLevelFatal
	account := map[string]interface{}{"plan": "pro"}
	f := CreateFeaturevisor(FeaturevisorOptions{Context: Context{"age": 30, "account": account, "tags": []string{"beta"}}, LogLevel: &level})
	var keys []string
	f.On(EventNameContextSet, func(details EventDetails) { keys = details["keys"].([]string) })

	// An int and a float64 holding the same number, and an equal map or slice, keep their values.
	f.SetContext(Context{"age": 30.0, "account": map[string]interface{}{"plan": "pro"}, "tags": []interface{}{"beta"}})
	if len(keys) != 0 {
		t.Fatalf("got %v", keys)
	}

	// The same map given again may have been changed in place.
	nested := map[string]interface{}{"plan": "pro"}
	f.SetContext(Context{"account": nested})
	nested["plan"] = "basic"
	f.SetContext(Context{"account": nested})
	if !reflect.DeepEqual(keys, []string{"account"}) {
		t.Fatalf("got %v", keys)
	}

	// Without a listener, no keys are worked out.
	g := CreateFeaturevisor(FeaturevisorOptions{LogLevel: &level})
	var diagnostics []FeaturevisorDiagnostic
	g.SetContext(Context{"country": "nl"})
	debug := LogLevelDebug
	h := CreateFeaturevisor(FeaturevisorOptions{LogLevel: &debug, OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
		if diagnostic.Code == "context_set" {
			diagnostics = append(diagnostics, diagnostic)
		}
	}})
	h.SetContext(Context{"country": "nl"})
	if len(diagnostics) != 1 || !reflect.DeepEqual(diagnostics[0].Details["keys"], []string{"country"}) {
		t.Fatalf("got %#v", diagnostics)
	}
}
