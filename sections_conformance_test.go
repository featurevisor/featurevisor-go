package featurevisor

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"testing"
)

// Runs conformance/sdk-sections.json: sections change no evaluation, and modules read them by entry.
type sectionsFixture struct {
	Kind            string            `json:"kind"`
	SchemaVersion   int               `json:"schemaVersion"`
	EvaluationCases []json.RawMessage `json:"evaluationCases"`
	CarriageCases   []json.RawMessage `json:"carriageCases"`
}

func readSectionsFixture(t *testing.T) sectionsFixture {
	t.Helper()
	data, err := os.ReadFile("conformance/sdk-sections.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture sectionsFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.sdk-sections" || fixture.SchemaVersion != 1 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	return fixture
}

// datafileText gives a case's datafile, which can be JSON text or an object, as JSON text.
func datafileText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return string(raw)
}

func TestSectionsChangeNoEvaluation(t *testing.T) {
	for _, raw := range readSectionsFixture(t).EvaluationCases {
		var testCase struct {
			Name     string          `json:"name"`
			Datafile json.RawMessage `json:"datafile"`
			Context  Context         `json:"context"`
			Results  []struct {
				Method string      `json:"method"`
				Args   []string    `json:"args"`
				Value  interface{} `json:"value"`
			} `json:"results"`
		}
		if err := json.Unmarshal(raw, &testCase); err != nil {
			t.Fatal(err)
		}
		level := LogLevelFatal
		f := CreateFeaturevisor(FeaturevisorOptions{Datafile: datafileText(t, testCase.Datafile), Context: testCase.Context, LogLevel: &level})
		for run := 0; run < 2; run++ {
			for _, result := range testCase.Results {
				var actual interface{}
				switch result.Method {
				case "isEnabled":
					actual = f.IsEnabled(result.Args[0])
				case "getVariation":
					if variation := f.GetVariation(result.Args[0]); variation != nil {
						actual = *variation
					}
				case "getVariable":
					if len(result.Args) == 1 {
						actual = f.GetGlobalVariable(result.Args[0])
					} else {
						actual = f.GetVariable(result.Args[0], result.Args[1])
					}
				default:
					t.Fatalf("unknown method %s", result.Method)
				}
				if !reflect.DeepEqual(actual, result.Value) {
					t.Fatalf("%s: %s %v gave %#v, expected %#v", testCase.Name, result.Method, result.Args, actual, result.Value)
				}
			}
		}
	}
}

func TestSectionsCarryThroughMergeAndReplace(t *testing.T) {
	type expectation struct {
		Sections  map[string][]string `json:"sections"`
		EntryKeys map[string][]string `json:"entryKeys"`
		Entries   []struct {
			Section string      `json:"section"`
			Key     string      `json:"key"`
			Value   interface{} `json:"value"`
		} `json:"entries"`
	}
	for _, raw := range readSectionsFixture(t).CarriageCases {
		var testCase struct {
			Name    string `json:"name"`
			Initial struct {
				Datafile json.RawMessage `json:"datafile"`
			} `json:"initial"`
			ExpectInitial expectation `json:"expectInitial"`
			Operations    []struct {
				Action   string          `json:"action"`
				Replace  bool            `json:"replace"`
				Datafile json.RawMessage `json:"datafile"`
				Expect   expectation     `json:"expect"`
			} `json:"operations"`
		}
		if err := json.Unmarshal(raw, &testCase); err != nil {
			t.Fatal(err)
		}
		level := LogLevelFatal
		f := CreateFeaturevisor(FeaturevisorOptions{Datafile: datafileText(t, testCase.Initial.Datafile), LogLevel: &level})
		var api FeaturevisorModuleApi
		f.AddModule(&FeaturevisorModule{Name: "sections", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
		var last EventDetails
		f.On(EventNameDatafileSet, func(details EventDetails) { last = details })

		check := func(step string, expected expectation, details EventDetails) {
			if expected.Sections != nil {
				sections, _ := details["sections"].(map[string][]string)
				if len(sections) != len(expected.Sections) {
					t.Fatalf("%s %s: sections %v, expected %v", testCase.Name, step, sections, expected.Sections)
				}
				for name, keys := range expected.Sections {
					if !sameStrings(sections[name], keys) {
						t.Fatalf("%s %s: changed entries of %s %v, expected %v", testCase.Name, step, name, sections[name], keys)
					}
				}
			}
			for section, keys := range expected.EntryKeys {
				if !sameStrings(api.GetEntryKeys(section), keys) {
					t.Fatalf("%s %s: entry keys of %s %v, expected %v", testCase.Name, step, section, api.GetEntryKeys(section), keys)
				}
			}
			for _, entry := range expected.Entries {
				actual, found := api.GetEntry(entry.Section, entry.Key)
				if entry.Value == nil {
					if found {
						t.Fatalf("%s %s: entry %s %s is present", testCase.Name, step, entry.Section, entry.Key)
					}
				} else if !reflect.DeepEqual(actual, entry.Value) {
					t.Fatalf("%s %s: entry %s %s is %v, expected %v", testCase.Name, step, entry.Section, entry.Key, actual, entry.Value)
				}
			}
		}
		check("initially", testCase.ExpectInitial, nil)
		for index, operation := range testCase.Operations {
			if operation.Action != "setDatafile" {
				t.Fatalf("unknown action %s", operation.Action)
			}
			f.SetDatafile(datafileText(t, operation.Datafile), operation.Replace)
			check("after operation "+string(rune('0'+index)), operation.Expect, last)
		}
	}
}

func sameStrings(actual []string, expected []string) bool {
	if len(actual) != len(expected) {
		return false
	}
	a := append([]string{}, actual...)
	b := append([]string{}, expected...)
	sort.Strings(a)
	sort.Strings(b)
	return reflect.DeepEqual(a, b)
}

func TestDatafileJSONKeepsSections(t *testing.T) {
	text := `{"schemaVersion":"4","revision":"1","segments":{},"features":{},"variables":{},"schemas":{"signUp":{"hash":"s1","type":"object"}},"note":"kept"}`
	var datafile DatafileContent
	if err := datafile.FromJSON(text); err != nil {
		t.Fatal(err)
	}
	if hash := datafile.Section("schemas")["signUp"].(map[string]interface{})["hash"]; hash != "s1" {
		t.Fatalf("schemas section lost: %v", datafile.Sections)
	}
	if datafile.Section("note") != nil || datafile.Sections["note"] != "kept" {
		t.Fatalf("a value that is not an object is no section, and is carried: %v", datafile.Sections)
	}
	written, err := datafile.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]interface{}
	if err := json.Unmarshal([]byte(written), &object); err != nil {
		t.Fatal(err)
	}
	if object["note"] != "kept" || object["schemas"] == nil || object["Sections"] != nil || object["sections"] != nil {
		t.Fatalf("written datafile %s", written)
	}
	// A datafile given as a map keeps its sections too.
	var api FeaturevisorModuleApi
	f := CreateFeaturevisor(FeaturevisorOptions{Datafile: object})
	f.AddModule(&FeaturevisorModule{Name: "sections", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	if keys := api.GetEntryKeys("schemas"); !sameStrings(keys, []string{"signUp"}) {
		t.Fatalf("entry keys %v", keys)
	}
}
