package featurevisor

import "testing"

func TestTheModuleApiCountsEveryChangeBeforeAListenerHearsOfIt(t *testing.T) {
	level := LogLevelFatal
	datafile := func(revision string) string {
		return `{"schemaVersion":"2","revision":"` + revision + `","segments":{},"features":{}}`
	}
	f := CreateFeaturevisor(FeaturevisorOptions{Datafile: datafile("1"), LogLevel: &level})
	generation := func() uint64 { return 0 }
	heard := []uint64{}
	events := []EventName{EventNameDatafileSet, EventNameContextSet, EventNameStickyFeaturesSet, EventNameStickyVariablesSet}
	// Registered before the module, so none of them waits for it.
	for _, event := range events {
		f.On(event, func(EventDetails) { heard = append(heard, generation()) })
	}
	f.AddModule(&FeaturevisorModule{Name: "count", Setup: func(api FeaturevisorModuleApi) { generation = api.GetGeneration }})

	changes := []func(){
		func() { f.SetDatafile(datafile("2")) },
		func() { f.SetContext(Context{"country": "nl"}) },
		func() { f.SetStickyFeatures(StickyFeatures{"experiment": {Enabled: true}}) },
		func() { f.SetStickyVariables(StickyVariables{"title": "Hello"}) },
	}
	last := generation()
	for index, change := range changes {
		change()
		if len(heard) != index+1 || heard[index] != generation() {
			t.Fatalf("%s: heard %v, the count is %d", events[index], heard, generation())
		}
		if generation() <= last {
			t.Fatalf("%s did not count", events[index])
		}
		last = generation()
	}
	f.IsEnabled("experiment")
	if generation() != last {
		t.Fatal("an evaluation counted as a change")
	}
	remove := f.AddModule(&FeaturevisorModule{Name: "another"})
	if generation() <= last {
		t.Fatal("a module did not count")
	}
	last = generation()
	remove()
	if generation() <= last {
		t.Fatal("removing a module did not count")
	}
}
