package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

func TestAsksForTestsAgainWithoutSchemaSpecsWhenTheNodeCliPredatesThem(t *testing.T) {
	directory := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *"list --tests"*"--with-schemas"*)
    printf '%s\n' "$*" >> listings.log
    printf '%s\n' '{"error":{"code":"invalid_cli_arguments","message":"Unknown arguments: with-schemas, withSchemas","details":{}}}'
    exit 1 ;;
  *"list --tests"*)
    printf '%s\n' "$*" >> listings.log
    printf '%s\n' '{"kind":"featurevisor.test-execution","schemaVersion":1,"tests":[]}' ;;
  *) exit 8 ;;
esac
`
	if err := os.WriteFile(filepath.Join(directory, "npx"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := listsSchemaSpecs
	listsSchemaSpecs = true
	defer func() { listsSchemaSpecs = previous }()

	for attempt := 0; attempt < 2; attempt++ {
		tests, err := getTestsForReport(directory, CLIOptions{}, "")
		if err != nil || len(tests) != 0 {
			t.Fatalf("tests %v, error %v", tests, err)
		}
	}
	log, err := os.ReadFile(filepath.Join(directory, "listings.log"))
	if err != nil {
		t.Fatal(err)
	}
	listings := strings.Split(strings.TrimSpace(string(log)), "\n")
	// Asked with the option once, then without it for the rest of the run.
	if len(listings) != 3 || !strings.Contains(listings[0], "--with-schemas") ||
		strings.Contains(listings[1], "--with-schemas") || strings.Contains(listings[2], "--with-schemas") {
		t.Fatalf("listings %q", listings)
	}
}

func TestOnlyTheCliOutputTellsThatItRejectedSchemaSpecs(t *testing.T) {
	echoed := &testError{"command failed: npx featurevisor list --tests --with-schemas --json\nCould not read featurevisor.config.js"}
	if rejectsSchemaSpecs(echoed) {
		t.Fatal("the command line names the option, not the failure")
	}
	rejected := &testError{"command failed: npx featurevisor list --tests --with-schemas --json\n{\"error\":{\"message\":\"Unknown arguments: with-schemas, withSchemas\"}}"}
	if !rejectsSchemaSpecs(rejected) {
		t.Fatal("an unknown option")
	}
}

type testError struct{ message string }

func (e *testError) Error() string { return e.message }

func schemaDatafile(schemaVersion string, schemas map[string]interface{}) featurevisor.DatafileContent {
	return datafileContentFromRaw(map[string]interface{}{
		"schemaVersion": schemaVersion, "revision": "1", "segments": map[string]interface{}{}, "features": map[string]interface{}{},
		"variables": map[string]interface{}{"limit": map[string]interface{}{"type": "integer", "defaultValue": 3}},
		"schemas":   schemas,
	})
}

func TestASchemaSpecGivesTheValidatorStickyValuesAndTheFieldsItExpectsConstraintsFor(t *testing.T) {
	previous := schemaValidator
	defer func() { schemaValidator = previous }()
	var seenPaths [][]interface{}
	var seenSticky interface{}
	RegisterSchemaValidator(func(f *featurevisor.Featurevisor, schema string, value interface{}, paths [][]interface{}, wantExcluded bool) SchemaChecked {
		seenPaths = paths
		seenSticky = f.GetGlobalVariable("limit")
		return SchemaChecked{Issues: []map[string]interface{}{}, Constraints: []map[string]interface{}{{"required": true, "maxLength": 5}, {}}}
	})
	datafile := schemaDatafile("4", map[string]interface{}{"form": map[string]interface{}{"hash": "h"}})
	result := runSchemaAssertion(map[string]interface{}{
		"stickyVariables": map[string]interface{}{"limit": 9.0},
		"value":           map[string]interface{}{},
		"expectedConstraints": []interface{}{
			map[string]interface{}{"path": []interface{}{"name"}, "required": true, "maxLength": 5.0},
			map[string]interface{}{"path": []interface{}{"rows", 0.0, "phone"}, "required": false, "step": 1.0, "min": 2.0},
		},
	}, "form", datafile)
	if seenSticky != 9 && seenSticky != 9.0 {
		t.Fatalf("sticky values did not reach the instance, the variable is %v", seenSticky)
	}
	if len(seenPaths) != 2 || len(seenPaths[1]) != 3 {
		t.Fatalf("paths %v", seenPaths)
	}
	want := "      ✘ The constraints differ from expectedConstraints:\n" +
		"       [\"rows\",0,\"phone\"] min: expected 2, found undefined\n" +
		"       [\"rows\",0,\"phone\"] step: expected 1, found undefined\n"
	if !result.HasError || result.Errors != want {
		t.Fatalf("errors %q", result.Errors)
	}
}

func TestASchemaSpecSaysWhyTheDatafileLacksTheSchema(t *testing.T) {
	for _, testCase := range []struct {
		assertion map[string]interface{}
		version   string
		message   string
	}{
		{map[string]interface{}{"target": "web"}, "4", `Target "web" does not deliver schema "form". Tag the schema for it, or list it in its includeSchemas.`},
		{map[string]interface{}{"target": "web"}, "2", `Target "web" builds datafiles with schema "2", which carry no schemas. Test schema "form" without a target, or with one that builds schema "4".`},
		{map[string]interface{}{"environment": "production"}, "4", `The datafile for environment "production" lacks schema "form", since its file could not be read. Run lint to see why.`},
		{map[string]interface{}{}, "4", `The datafile lacks schema "form", since its file could not be read. Run lint to see why.`},
	} {
		result := runSchemaAssertion(testCase.assertion, "form", schemaDatafile(testCase.version, map[string]interface{}{}))
		if result.Errors != "      ✘ "+testCase.message+"\n" {
			t.Fatalf("%v: %q", testCase.assertion, result.Errors)
		}
	}
}

func TestExcludedLinesNameWhatIsMissingAndWhatIsNot(t *testing.T) {
	lines := excludedLines([]interface{}{[]interface{}{"a"}, []interface{}{"b", 0.0}}, [][]interface{}{{"b", 0}, {"c"}})
	want := []string{"       missing: [\"a\"]", "       unexpected: [\"c\"]"}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%q", lines)
	}
	if lines := excludedLines([]interface{}{}, nil); len(lines) != 0 {
		t.Fatalf("%q", lines)
	}
	if got := constraintLines([]interface{}{map[string]interface{}{"path": []interface{}{"invites"}, "minItems": 2.0}}, []map[string]interface{}{{"multiple": true, "minItems": 1}}); len(got) != 1 || got[0] != "       [\"invites\"] minItems: expected 2, found 1" {
		t.Fatalf("%q", got)
	}
}

func TestASpecLintRefusesFailsEveryCaseWithItsRefusalsAndRunsNothing(t *testing.T) {
	refused := map[string]interface{}{
		"segment": "paid",
		"assertions": []interface{}{
			map[string]interface{}{"description": "The ${{ row.plan }} plan", "_case": map[string]interface{}{"id": "one"}},
			map[string]interface{}{"description": "Other", "_case": map[string]interface{}{"id": "two"}},
		},
		"_test": map[string]interface{}{
			"source": "tests/segments/paidMatrix.spec.yml", "set": nil, "entityType": "segment",
			"refusal": []interface{}{
				map[string]interface{}{"path": []interface{}{"assertions", 0.0, "description"}, "message": "Unknown matrix value \"row.plan\""},
				map[string]interface{}{"path": []interface{}{}, "message": "Not a spec"},
			},
		},
	}
	// No datafile, no segments and no instance exist, so any case that ran would fail another way.
	spec, collectors := executeReportSpec(refused, map[string]interface{}{}, map[string]interface{}{}, CLIOptions{}, "")
	if spec.Passed || len(spec.Cases) != 2 || len(collectors) != 0 {
		t.Fatalf("%+v", spec)
	}
	for _, testCase := range spec.Cases {
		if testCase.Passed || len(testCase.Errors) != 2 ||
			testCase.Errors[0].Message != "tests/segments/paidMatrix.spec.yml, assertions.0.description: Unknown matrix value \"row.plan\"" ||
			testCase.Errors[1].Message != "tests/segments/paidMatrix.spec.yml: Not a spec" ||
			testCase.Errors[0].Type != "spec" || testCase.Errors[0].Details["code"] != "invalid_test_spec" {
			t.Fatalf("%+v", testCase.Errors)
		}
	}
	// A spec without an assertion fails as one case, and a spec nobody refused is run as before.
	bare := map[string]interface{}{"segment": "paid", "_test": map[string]interface{}{"source": "s.yml", "refusal": []interface{}{map[string]interface{}{"path": []interface{}{}, "message": "x"}}}}
	if spec, _ := executeReportSpec(bare, nil, nil, CLIOptions{}, ""); len(spec.Cases) != 1 || spec.Passed {
		t.Fatalf("%+v", spec)
	}
}

func TestACaseOfARefusedSpecCarriesItsOwnRefusalsAndFallsBackToTheSpecs(t *testing.T) {
	refusal := func(path []interface{}, message string) interface{} {
		return map[string]interface{}{"path": path, "message": message}
	}
	refused := map[string]interface{}{
		"segment": "paid",
		"assertions": []interface{}{
			map[string]interface{}{"_case": map[string]interface{}{"id": "one", "refusal": []interface{}{refusal([]interface{}{"assertions", 0.0, "description"}, "Unknown matrix value")}}},
			map[string]interface{}{"_case": map[string]interface{}{"id": "two", "refusal": []interface{}{refusal([]interface{}{"assertions", 1.0}, "Not run, since lint refuses this spec at assertions.0.description")}}},
			map[string]interface{}{"_case": map[string]interface{}{"id": "three"}},
		},
		"_test": map[string]interface{}{"source": "s.yml", "refusal": []interface{}{refusal([]interface{}{"assertions", 0.0, "description"}, "Unknown matrix value")}},
	}
	spec, _ := executeReportSpec(refused, map[string]interface{}{}, map[string]interface{}{}, CLIOptions{}, "")
	got := []string{}
	for _, testCase := range spec.Cases {
		if len(testCase.Errors) != 1 {
			t.Fatalf("%+v", testCase.Errors)
		}
		got = append(got, testCase.Errors[0].Message)
	}
	want := []string{
		"s.yml, assertions.0.description: Unknown matrix value",
		"s.yml, assertions.1: Not run, since lint refuses this spec at assertions.0.description",
		"s.yml, assertions.0.description: Unknown matrix value",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%q", got)
	}
}

func TestAConstraintPathThatNamesNoFieldFails(t *testing.T) {
	lines := constraintLines([]interface{}{
		map[string]interface{}{"path": []interface{}{"nmae"}, "required": false},
		map[string]interface{}{"path": []interface{}{"name"}, "required": false},
	}, []map[string]interface{}{nil, {}})
	if len(lines) != 1 || lines[0] != "       [\"nmae\"] names no field" {
		t.Fatalf("%q", lines)
	}
}
