package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
