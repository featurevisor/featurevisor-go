package featurevisor

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// datafile_set details are worked out only when a listener or an info
// diagnostic receiver reads them, as in JavaScript.

func detailsDatafile(revision, country string) string {
	return fmt.Sprintf(`{
		"schemaVersion": "4",
		"revision": %q,
		"segments": {
			"netherlands": {"conditions": {"attribute": "country", "operator": "equals", "value": %q}},
			"benelux": {"conditions": ["netherlands"]}
		},
		"features": {
			"checkout": {"hash": "checkout-1", "bucketBy": "userId", "conditions": "benelux", "traffic": [{"key": "all", "conditions": "*", "percentage": 100000}]},
			"payments": {"hash": "payments-1", "bucketBy": "userId", "conditions": {"feature": "checkout"}, "traffic": [{"key": "all", "conditions": "*", "percentage": 100000}]},
			"simple": {"hash": "simple-1", "bucketBy": "userId", "traffic": [{"key": "all", "conditions": "*", "percentage": 100000}]}
		},
		"variables": {}
	}`, revision, country)
}

func sortedKeys(details EventDetails, field string) []string {
	keys := append([]string{}, details[field].([]string)...)
	sort.Strings(keys)
	return keys
}

func TestDatafileSetDetailsSkippedWhenNobodyReads(t *testing.T) {
	level := LogLevelWarn
	var diagnostics []FeaturevisorDiagnostic
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile:     detailsDatafile("1", "nl"),
		LogLevel:     &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) { diagnostics = append(diagnostics, diagnostic) },
	})
	context := Context{"userId": "user-4", "country": "be"}
	if f.IsEnabled("payments", context) {
		t.Fatal("payments before the update")
	}
	if !f.SetDatafile(detailsDatafile("2", "be")) || !f.SetDatafile(`{"schemaVersion": "4", "revision": "3", "segments": {}, "features": {}}`) {
		t.Fatal("update rejected")
	}
	if !f.IsEnabled("payments", context) || f.GetRevision() != "3" {
		t.Fatal("update not applied")
	}
	if len(diagnostics) != 0 || f.dependencyIndex != nil {
		t.Fatalf("diagnostics %v, index kept %v", diagnostics, f.dependencyIndex != nil)
	}
}

func TestDatafileSetDetailsForALateListener(t *testing.T) {
	level := LogLevelFatal
	quiet := CreateFeaturevisor(FeaturevisorOptions{Datafile: detailsDatafile("1", "nl"), LogLevel: &level})
	listening := CreateFeaturevisor(FeaturevisorOptions{Datafile: detailsDatafile("1", "nl"), LogLevel: &level})
	var always []EventDetails
	listening.On(EventNameDatafileSet, func(details EventDetails) { always = append(always, details) })
	for _, f := range []*Featurevisor{quiet, listening} {
		f.SetDatafile(detailsDatafile("2", "de"))
		f.SetDatafile(detailsDatafile("3", "be"), true)
		f.SetDatafile(`{"schemaVersion": "4", "revision": "4", "segments": {}, "features": {}}`)
	}
	var late []EventDetails
	quiet.On(EventNameDatafileSet, func(details EventDetails) { late = append(late, details) })
	for _, f := range []*Featurevisor{quiet, listening} {
		f.SetDatafile(detailsDatafile("5", "lu"))
	}
	if len(late) != 1 {
		t.Fatalf("got %d events", len(late))
	}
	last := always[len(always)-1]
	for _, field := range []string{"features", "variables", "segments"} {
		if !reflect.DeepEqual(sortedKeys(late[0], field), sortedKeys(last, field)) {
			t.Fatalf("%s: %v against %v", field, late[0][field], last[field])
		}
	}
	if !reflect.DeepEqual(sortedKeys(late[0], "features"), []string{"checkout", "payments"}) {
		t.Fatalf("features %v", late[0]["features"])
	}
}

func TestDatafileSetDetailsAfterSetLogLevel(t *testing.T) {
	level := LogLevelWarn
	var diagnostics []FeaturevisorDiagnostic
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile:     detailsDatafile("1", "nl"),
		LogLevel:     &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) { diagnostics = append(diagnostics, diagnostic) },
	})
	f.SetDatafile(detailsDatafile("2", "de"))
	f.SetLogLevel(LogLevelInfo)
	f.SetDatafile(detailsDatafile("3", "be"))
	if len(diagnostics) != 1 || diagnostics[0].Code != "datafile_set" {
		t.Fatalf("got %v", diagnostics)
	}
	details := EventDetails(diagnostics[0].Details)
	if details["previousRevision"] != "2" || !reflect.DeepEqual(sortedKeys(details, "features"), []string{"checkout", "payments"}) {
		t.Fatalf("got %v", details)
	}
}

func TestDatafileSetDetailsForAChildAndModules(t *testing.T) {
	level := LogLevelFatal
	f := CreateFeaturevisor(FeaturevisorOptions{Datafile: detailsDatafile("1", "nl"), LogLevel: &level})
	child := f.Spawn(Context{"country": "be"})
	var events []EventDetails
	stop := child.On(EventNameDatafileSet, func(details EventDetails) { events = append(events, details) })
	f.SetDatafile(detailsDatafile("2", "be"))
	if len(events) != 1 || f.dependencyIndex == nil {
		t.Fatalf("a child's listener did not count: %d events", len(events))
	}
	stop()
	f.SetDatafile(detailsDatafile("3", "de"))
	if len(events) != 1 || f.dependencyIndex != nil {
		t.Fatal("still working out details after the last listener left")
	}

	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "details-test", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	var warn, info []FeaturevisorDiagnostic
	stopWarn := api.OnDiagnostic(func(diagnostic FeaturevisorDiagnostic) { warn = append(warn, diagnostic) }, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelWarn})
	f.SetDatafile(detailsDatafile("4", "be"))
	if len(warn) != 0 || f.dependencyIndex != nil {
		t.Fatal("a warn subscription counted")
	}
	stopInfo := api.OnDiagnostic(func(diagnostic FeaturevisorDiagnostic) { info = append(info, diagnostic) }, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelInfo})
	f.SetDatafile(detailsDatafile("5", "de"))
	if len(info) != 1 || info[0].Code != "datafile_set" || f.dependencyIndex == nil {
		t.Fatalf("an info subscription did not count: %v", info)
	}
	stopInfo()
	stopWarn()
	f.SetDatafile(detailsDatafile("6", "be"))
	if len(info) != 1 || f.dependencyIndex != nil {
		t.Fatal("still working out details after the subscriptions left")
	}
}
