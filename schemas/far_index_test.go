package schemas

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// A caller's index in a field path, such as one a request names, must cost nothing in time or memory.
func TestAFarIndexInAFieldPathCostsNothing(t *testing.T) {
	s := New(builtInstance(t, nil))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for _, key := range []string{"booking", "membership"} {
		view := s.Get(key).WithInput(map[string]any{"guests": []any{map[string]any{"name": "a"}}})
		for _, path := range []string{"guests.999999999.name", "guests.999999999", "guests[999999999]"} {
			for _, h := range []*Handle{s.Get(key).Field(path), view.Field(path)} {
				h.Validate("x")
				h.Validate(map[string]any{"name": "x"})
				h.Excluded()
				h.Payload()
				h.Progress()
				h.Constraints()
				h.Options()
			}
		}
		// A row just past the end is a form's new row, and still sits among the others.
		next := view.Field("guests.1.name")
		if got := next.Validate("Ada"); !got.Valid() && len(got.Issues) > 1 {
			t.Fatalf("%v", got.Issues)
		}
	}
	runtime.ReadMemStats(&after)
	if grown := after.TotalAlloc - before.TotalAlloc; grown > 64<<20 {
		t.Fatalf("a far index allocated %d bytes", grown)
	}
}

func TestPlaceStopsAtTheBoundPastTheEnd(t *testing.T) {
	values := map[string]any{"rows": []any{}}
	steps := parsePath("rows.999999999.name")
	if got, placed := place(values, steps, "x"); placed || len(got.(map[string]any)["rows"].([]any)) != 0 {
		t.Fatalf("placed %v", got)
	}
	if got, placed := place(values, parsePath("rows.3.name"), "x"); !placed || len(got.(map[string]any)["rows"].([]any)) != 4 {
		t.Fatalf("not placed %v", got)
	}
}

func TestLongPathsAndNamesAreNotKept(t *testing.T) {
	s := New(builtInstance(t, nil))
	handle := s.Get("booking")
	long := strings.Repeat("a", maxFormName+1)
	if handle.Field(long) == handle.Field(long) {
		t.Fatal("a handle for a long path was kept")
	}
	handle.mu.Lock()
	kept := len(handle.handles)
	handle.mu.Unlock()
	if kept != 0 {
		t.Fatalf("%d handles kept", kept)
	}
	short := "guests"
	if handle.Field(short) != handle.Field(short) {
		t.Fatal("a short path is kept")
	}
	handle.FromFormData(long + "=1&" + short + ".0.name=x")
	stepsMu.RLock()
	_, longKept := stepsKept[long]
	size := len(stepsKept)
	stepsMu.RUnlock()
	if longKept || size > maxStepsKept {
		t.Fatalf("kept a long name %v or %d names", longKept, size)
	}
	var wait sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wait.Add(1)
		go func(worker int) {
			defer wait.Done()
			for index := 0; index < 600; index++ {
				formSteps("n" + strconv.Itoa(worker*1000+index))
			}
		}(worker)
	}
	wait.Wait()
	stepsMu.RLock()
	size = len(stepsKept)
	stepsMu.RUnlock()
	if size > maxStepsKept {
		t.Fatalf("%d names kept", size)
	}
}
