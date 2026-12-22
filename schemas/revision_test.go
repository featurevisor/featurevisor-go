package schemas

import "testing"

// A datafile set with the revision of the last, as fixtures often do, must not keep answering with the old schema.
func TestADatafileWithTheSameRevisionReplacesWhatWasKept(t *testing.T) {
	first := `{"first": {"hash": "same", "type": "object", "properties": {"a": {"type": "string", "minLength": 2}}, "required": ["a"]}}`
	second := `{"first": {"hash": "same", "type": "object", "properties": {"a": {"type": "string", "minLength": 5}, "b": {"type": "string"}}, "required": ["a", "b"]}}`
	f := testInstanceOf(t, nil, first)
	s := New(f)
	handle := s.Get("first")
	view := handle.WithInput(map[string]any{"a": "abc"})
	if min := view.Field("a").Constraints().MinLength; min == nil || *min != 2 || len(view.Fields()) != 1 || len(view.Progress().Required) != 1 {
		t.Fatal("the first datafile")
	}
	if !handle.Validate(map[string]any{"a": "abc"}).Valid() {
		t.Fatal("valid at first")
	}
	if !f.SetDatafile(testDatafile("1", second)) {
		t.Fatal("not accepted")
	}
	if min := view.Field("a").Constraints().MinLength; min == nil || *min != 5 {
		t.Fatalf("a view kept the old rules: %v", min)
	}
	if len(view.Fields()) != 2 || len(view.Progress().Required) != 2 {
		t.Fatalf("a view kept the old fields: %d", len(view.Fields()))
	}
	if handle.Validate(map[string]any{"a": "abc", "b": "x"}).Valid() {
		t.Fatal("the new rules apply")
	}
}
