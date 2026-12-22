package schemas

import (
	"context"
	"reflect"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const contactsSchema = `{"contacts": {
  "hash": "con1",
  "type": "object",
  "properties": {
    "contact": {"type": "string"},
    "summary": {"type": "string"},
    "notifications": {
      "type": "object",
      "properties": {"sms": {"type": "boolean"}, "phone": {"type": "string"}},
      "mutations": [{"key": "smsOn", "conditions": [{"input": "sms", "operator": "equals", "value": true}],
        "operations": [{"op": "appendUnique", "path": ["required"], "value": "phone"}]}]
    },
    "invites": {
      "type": "array",
      "items": {"type": "object", "properties": {"name": {"type": "string"}, "email": {"type": "string"}},
        "mutations": [{"key": "named", "conditions": [{"input": "name", "operator": "exists"}],
          "operations": [{"op": "appendUnique", "path": ["required"], "value": "email"}]}]}
    },
    "emergencyContacts": {
      "type": "array",
      "items": {"type": "object", "properties": {"primary": {"type": "boolean"}}}
    },
    "lines": {"type": "array", "items": {"type": "object", "properties": {"qty": {"type": "number"}}}},
    "total": {"type": "number"}
  },
  "mutations": [{"key": "smsContact", "conditions": [{"input": "notifications.sms", "operator": "equals", "value": true}],
    "operations": [{"op": "appendUnique", "path": ["required"], "value": "contact"}]}]
}}`

func contactsHandle(t *testing.T) *Handle {
	t.Helper()
	level := featurevisor.LogLevelFatal
	s := New(featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: testDatafile("1", contactsSchema), LogLevel: &level}))
	pass := func(context.Context, any, CheckInfo) (bool, error) { return true, nil }
	return s.Get("contacts", HandleOptions{Refine: []Refinement{
		{Key: "uniqueEmail", Path: "invites[].email", Reads: []string{"invites[].email"}, Check: pass},
		{Key: "summaryFits", Path: "summary", Reads: []string{"invites[].email"}, Check: pass},
		{Key: "totalMatches", Path: "total", Reads: []string{"lines"}, Check: pass},
		{Key: "onePrimary", Path: "emergencyContacts", Reads: []string{"emergencyContacts[].primary"}, Check: func(_ context.Context, rows any, _ CheckInfo) (bool, error) {
			primaries := 0
			list, _ := rows.([]any)
			for _, row := range list {
				if primary, _ := row.(map[string]any)["primary"].(bool); primary {
					primaries++
				}
			}
			return primaries == 1, nil
		}},
		{Key: "rowFits", Path: "emergencyContacts[]", Reads: []string{"emergencyContacts[].primary"}, Check: func(_ context.Context, row any, _ CheckInfo) (bool, error) {
			_, has := row.(map[string]any)["primary"]
			return has, nil
		}},
	}})
}

func TestAFieldsHandleRunsACheckThatReadsOnlyInsideTheField(t *testing.T) {
	handle := contactsHandle(t)
	two := []any{map[string]any{"primary": true}, map[string]any{"primary": true}}
	if got := codes(handle.Field("emergencyContacts").Validate(two)); !reflect.DeepEqual(got, []Code{CodeRefine}) {
		t.Fatalf("expected one refine issue, got %v", got)
	}
	if result := handle.Field("emergencyContacts").Validate([]any{map[string]any{"primary": true}}); !result.Valid() {
		t.Fatalf("expected valid, got %v", result.Issues)
	}
	// A row's handle does not hold the other rows that a read of [] names, so it runs none of them.
	one := []any{map[string]any{"primary": true}, map[string]any{}}
	issues := handle.Field("emergencyContacts").Validate(one).Issues
	if len(issues) != 1 || !reflect.DeepEqual(issues[0].Path, []any{1}) {
		t.Fatalf("expected one issue at the second row, got %v", issues)
	}
	if result := handle.Field("emergencyContacts.1").Validate(map[string]any{}); !result.Valid() {
		t.Fatalf("expected valid, got %v", result.Issues)
	}
}

func TestDependentsAreWhatReadsInsideAndAroundAFieldAndNotTheFieldsInsideIt(t *testing.T) {
	handle := contactsHandle(t)
	for path, want := range map[string][]string{
		"notifications.sms": {"contact", "notifications.phone"},
		"notifications":     {"contact"},
		"invites":           {"summary"},
		"invites.0":         {"invites[].email", "summary"},
		// A name makes its row's email required, which the checks that read every email wait for.
		"invites.1.name":  {"invites.1.email", "invites[].email", "summary"},
		"invites.1.email": {"invites[].email", "summary"},
		"lines.0.qty":     {"total"},
		"lines":           {"total"},
		"nothing.here":    {},
	} {
		if got := sortedTexts(handle.Dependents(path)); !reflect.DeepEqual(got, sortedTexts(want)) {
			t.Fatalf("%s dependents %v, expected %v", path, got, want)
		}
	}
}
