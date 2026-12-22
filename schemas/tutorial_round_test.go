package schemas

import (
	"context"
	"reflect"
	"sync/atomic"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const tutorialSchemas = `{
  "register": {"hash": "r1", "type": "object", "required": ["name"], "properties": {
    "name": {"type": "string", "annotations": {"title": "Name"}},
    "email": {"type": "string"},
    "tags": {"type": "array", "annotations": {"title": "Tags"}, "items": {"type": "string"}}
  }, "mutations": [{"key": "withNick", "conditions": [{"input": "name", "operator": "equals", "value": "Ada"}],
    "operations": [{"op": "set", "path": ["properties", "nick"], "value": {"type": "string", "annotations": {"title": "Nickname"}}}]}]}
}`

func tutorialInstance(t *testing.T) *Schemas {
	t.Helper()
	return New(testInstanceOf(t, nil, tutorialSchemas))
}

func TestAFailedCheckGivesParamsToItsIssueAndMessage(t *testing.T) {
	s := tutorialInstance(t)
	handle := s.Get("register", HandleOptions{Refine: []Refinement{{
		Key: "free", Path: "name", Message: "{taken} is taken, try {suggestion}",
		Verify: func(context.Context, any, CheckInfo) (bool, map[string]any, error) {
			return false, map[string]any{"taken": "Ada", "suggestion": "Ada2", "refine": "no", "title": "no"}, nil
		},
	}}})
	issues := handle.Validate(map[string]any{"name": "Ada"}).Issues
	if len(issues) != 1 || issues[0].Message != "Ada is taken, try Ada2" || issues[0].Params["refine"] != "free" || issues[0].Params["title"] != "Name" || issues[0].Params["suggestion"] != "Ada2" {
		t.Fatalf("%v", issues)
	}
}

func TestChecksOnOnePlaceRunInOrderAndStopAtTheFirstFailure(t *testing.T) {
	s := tutorialInstance(t)
	var calls atomic.Int32
	var order []string
	check := func(name string, passes bool) func(context.Context, any, CheckInfo) (bool, error) {
		return func(context.Context, any, CheckInfo) (bool, error) {
			calls.Add(1)
			order = append(order, name)
			return passes, nil
		}
	}
	handle := s.Get("register", HandleOptions{Refine: []Refinement{
		{Key: "first", Path: "name", Check: check("first", false)},
		{Key: "second", Path: "name", Check: check("second", true)},
	}})
	issues := handle.Validate(map[string]any{"name": "Ada"}).Issues
	if len(issues) != 1 || calls.Load() != 1 || !reflect.DeepEqual(order, []string{"first"}) {
		t.Fatalf("%v %d %v", issues, calls.Load(), order)
	}
	// Lookups come first, then the refinements.
	order = nil
	handle = s.Get("register", HandleOptions{
		Refine: []Refinement{{Key: "second", Path: "name", Check: check("refine", true)}},
		OptionSources: []OptionSource{{Key: "names", Path: "name", Lookup: func(context.Context, any, CheckInfo) (any, error) {
			order = append(order, "lookup")
			return true, nil
		}}},
	})
	handle.Validate(map[string]any{"name": "Ada"})
	if !reflect.DeepEqual(order, []string{"lookup", "refine"}) {
		t.Fatalf("%v", order)
	}
}

func TestACheckOnAFieldAMutationAddsHasItsTitle(t *testing.T) {
	s := tutorialInstance(t)
	handle := s.Get("register", HandleOptions{Refine: []Refinement{{
		Key: "free", Path: "nick", Message: "{title} is taken",
		Check: func(context.Context, any, CheckInfo) (bool, error) { return false, nil },
	}}})
	issues := handle.Validate(map[string]any{"name": "Ada", "nick": "ada"}).Issues
	if len(issues) != 1 || issues[0].Params["title"] != "Nickname" || issues[0].Message != "Nickname is taken" {
		t.Fatalf("%v", issues)
	}
}

func TestWhatChecksReadIsReadAndDependedOn(t *testing.T) {
	s := tutorialInstance(t)
	handle := s.Get("register", HandleOptions{Refine: []Refinement{{
		Key: "free", Path: "email", Reads: []string{"name"},
		Check: func(context.Context, any, CheckInfo) (bool, error) { return true, nil },
	}}})
	if reads := handle.Reads(); !reflect.DeepEqual(reads, []string{"name"}) {
		t.Fatalf("reads %v", reads)
	}
	if dependents := handle.Dependents("name"); !reflect.DeepEqual(dependents, []string{"nick", "email"}) {
		t.Fatalf("dependents %v", dependents)
	}
}

func TestAVersionHoldsNoContextInClear(t *testing.T) {
	f := testInstanceOf(t, nil, keywordSchemas)
	f.SetContext(featurevisor.Context{"minimumAge": 18, "secret": "hunter2"})
	s := New(f)
	version := s.Get("order").Version()
	if version == "" || len(version) > 40 {
		t.Fatalf("%q", version)
	}
	f.SetContext(featurevisor.Context{"minimumAge": 21})
	if s.Get("order").Version() == version {
		t.Fatal("the context its keywords read changed")
	}
}
