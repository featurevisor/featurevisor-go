package schemas

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"sync"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// writtenCheck is a check in code or an option source that conformance/schemas-datafile.json writes as
// data: it answers what it is given here, whatever its value.
type writtenCheck struct {
	Key     string   `json:"key"`
	Path    string   `json:"path"`
	Reads   []string `json:"reads"`
	Message string   `json:"message"`
	Answer  any      `json:"answer"`
	// Finds is nil for a source that only searches.
	Finds *bool `json:"finds"`
}

// TestBuiltDatafileChecks runs the checks of conformance/schemas-datafile.json: which are asked, what
// holds one back and how their issues are worded.
func TestBuiltDatafileChecks(t *testing.T) {
	data, err := os.ReadFile("../conformance/schemas-datafile.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Checks struct {
			Datafile json.RawMessage `json:"datafile"`
			Cases    []struct {
				Schema        string              `json:"schema"`
				Refine        []writtenCheck      `json:"refine"`
				OptionSources []writtenCheck      `json:"optionSources"`
				Input         *any                `json:"input"`
				Field         string              `json:"field"`
				Value         any                 `json:"value"`
				Issues        []any               `json:"issues"`
				Asked         []any               `json:"asked"`
				Reads         []string            `json:"reads"`
				Dependents    map[string][]string `json:"dependents"`
			} `json:"cases"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Checks.Cases) == 0 {
		t.Fatal("no checks in the fixture")
	}
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(fixture.Checks.Datafile), LogLevel: &level})
	defer f.Close()
	for index, testCase := range fixture.Checks.Cases {
		var mu sync.Mutex
		asked := []any{}
		ask := func(key string, value any) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, []any{key, value})
		}
		options := HandleOptions{}
		for _, written := range testCase.Refine {
			written := written // one for each closure, under the loop variables of Go 1.21
			options.Refine = append(options.Refine, Refinement{Key: written.Key, Path: written.Path, Reads: written.Reads, Message: written.Message,
				Verify: func(_ context.Context, value any, _ CheckInfo) (bool, map[string]any, error) {
					ask(written.Key, value)
					if answer, isBool := written.Answer.(bool); isBool {
						return answer, nil, nil
					}
					return false, asMap(asMap(written.Answer)["params"]), nil
				}})
		}
		for _, written := range testCase.OptionSources {
			written := written
			source := OptionSource{Key: written.Key, Path: written.Path, Reads: written.Reads, Message: written.Message}
			if written.Finds == nil {
				source.Search = func(context.Context, string, CheckInfo) ([]any, error) { return nil, nil }
			} else {
				source.Lookup = func(_ context.Context, value any, _ CheckInfo) (any, error) {
					ask(written.Key, value)
					if *written.Finds {
						return "found", nil
					}
					return nil, nil
				}
			}
			options.OptionSources = append(options.OptionSources, source)
		}
		handle := New(f).Get(testCase.Schema, options)
		one := handle
		if testCase.Input != nil {
			one = one.WithInput(*testCase.Input)
		}
		if testCase.Field != "" {
			one = one.Field(testCase.Field)
		}
		result, err := one.ValidateContext(context.Background(), testCase.Value)
		if err != nil {
			t.Fatalf("case %d: %v", index, err)
		}
		issues := []any{}
		for _, issue := range result.Issues {
			issues = append(issues, jsonOf(t, issue))
		}
		if canonical(byOpenKey(issues)) != canonical(byOpenKey(testCase.Issues)) {
			t.Errorf("case %d issues\nactual:   %s\nexpected: %s", index, canonical(issues), canonical(testCase.Issues))
		}
		if got, want := canonical(sortedValues(asked)), canonical(sortedValues(testCase.Asked)); got != want {
			t.Errorf("case %d asked\nactual:   %s\nexpected: %s", index, got, want)
		}
		reads := append([]string{}, handle.Reads()...)
		sort.Strings(reads)
		sort.Strings(testCase.Reads)
		if got, want := canonical(reads), canonical(testCase.Reads); got != want {
			t.Errorf("case %d reads\nactual:   %s\nexpected: %s", index, got, want)
		}
		for path, wanted := range testCase.Dependents {
			if got, want := canonical(append([]string{}, handle.Dependents(path)...)), canonical(wanted); got != want {
				t.Errorf("case %d dependents of %s\nactual:   %s\nexpected: %s", index, path, got, want)
			}
		}
	}
}

// byOpenKey puts the issues about neighbouring values of the open object in one order. A Go map keeps
// no order, so its keys are walked sorted, where JavaScript keeps the order they were written in.
func byOpenKey(issues []any) []any {
	ordered := append([]any{}, issues...)
	open := func(index int) bool { return asMap(asMap(ordered[index])["params"])["key"] != nil }
	for start := 0; start < len(ordered); {
		end := start + 1
		for open(start) && end < len(ordered) && open(end) {
			end++
		}
		run := ordered[start:end]
		sort.Slice(run, func(i int, j int) bool { return canonical(run[i]) < canonical(run[j]) })
		start = end
	}
	return ordered
}
