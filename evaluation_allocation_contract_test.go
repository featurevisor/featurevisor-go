package featurevisor

import "testing"

func TestWarmFeatureReadBorrowsCachedDefinition(t *testing.T) {
	d := newInstanceEvaluationDataProvider(instanceEvaluationDataProviderOptions{
		Datafile: DatafileContent{SchemaVersion: "4", Features: map[string]Feature{
			"flag": {BucketBy: "userId"},
		}},
		diagnosticReporter: newDiagnosticReporter(diagnosticReporterOptions{}),
	})
	warm := d.getFeatureForEvaluation("flag")
	allocations := testing.AllocsPerRun(100, func() {
		if d.getFeatureForEvaluation("flag") != warm {
			t.Fatal("warm definition was copied")
		}
	})
	if allocations != 0 {
		t.Fatalf("warm feature definition allocated %v times", allocations)
	}
	public := d.GetFeature("flag")
	public.BucketBy = "other"
	if d.getFeatureForEvaluation("flag").BucketBy != "userId" {
		t.Fatal("public struct mutation reached the cached definition")
	}
}

func TestAttributeConditionAllocationsDoNotGrowWithTreeWidth(t *testing.T) {
	d := newInstanceEvaluationDataProvider(instanceEvaluationDataProviderOptions{
		Datafile:           DatafileContent{SchemaVersion: "4"},
		diagnosticReporter: newDiagnosticReporter(diagnosticReporterOptions{}),
	})
	deps := evaluateDependencies{Context: Context{"country": "nl"}, instanceEvaluationDataProvider: d}
	deps.source = providerSource{d}
	leaf := map[string]interface{}{"attribute": "country", "operator": "exists"}
	measure := func(width int) float64 {
		children := make([]interface{}, width)
		for i := range children {
			children[i] = leaf
		}
		tree := map[string]interface{}{"and": children}
		unified := testing.AllocsPerRun(100, func() {
			if !conditionsAreMatched(tree, deps) {
				t.Fatal("matching predicate failed")
			}
		})
		plain := testing.AllocsPerRun(100, func() {
			if !d.AllConditionsAreMatched(tree, deps.Context) {
				t.Fatal("attribute matcher failed")
			}
		})
		return unified - plain
	}
	narrow, wide := measure(1), measure(64)
	if wide > narrow+1 {
		t.Fatalf("dependency struct escaped per predicate: narrow %v, wide %v", narrow, wide)
	}
}

func TestOrdinaryRootDoesNotAllocateDependencyFrameTables(t *testing.T) {
	session := &evaluationSession{}
	observed := false
	f := CreateFeaturevisor(FeaturevisorOptions{Datafile: DatafileContent{
		SchemaVersion: "4", Features: map[string]Feature{"flag": {BucketBy: "userId"}},
	}, Modules: []*FeaturevisorModule{{Name: "observe", AfterEvaluation: func(e Evaluation, _ EvaluateOptions) Evaluation {
		observed = true
		if session.frames != nil || session.memo != nil || session.segments != nil {
			t.Fatal("ordinary root allocated dependency tables")
		}
		return e
	}}}})
	defer f.Close()
	deps := f.getEvaluationDependencies(nil, OverrideOptions{})
	deps.session = session
	opts := EvaluateOptions{evaluateParams: evaluateParams{Type: EvaluationTypeFlag, FeatureKey: "flag"}, evaluateDependencies: deps}
	for attempt := 0; attempt < 2; attempt++ {
		if result := evaluateWithModules(opts); result.Reason == EvaluationReasonError {
			t.Fatal(result.Error)
		}
		if deps.session.frames != nil || deps.session.memo != nil || deps.session.segments != nil {
			t.Fatal("ordinary root allocated dependency tables")
		}
		if deps.session.depth != 0 || deps.session.rootFrameCount != 0 {
			t.Fatal("root frame retained after evaluation")
		}
	}
	if !observed {
		t.Fatal("root observer was not called")
	}
}

// A debug diagnostic nobody receives is never built: a variation chosen by
// weight allocates the same whichever weight it lands on, where each weight
// checked built a diagnostic's details before.
func TestADebugDiagnosticNobodyReceivesIsNeverBuilt(t *testing.T) {
	weighted := func(weights string) *Featurevisor {
		level := LogLevelWarn
		return CreateFeaturevisor(FeaturevisorOptions{Datafile: `{"schemaVersion": "2", "revision": "weights", "segments": {}, "features": {"w": {"bucketBy": "userId",
			"variations": [{"value": "a"}, {"value": "b"}, {"value": "c"}, {"value": "d"}],
			"traffic": [{"key": "all", "segments": "*", "percentage": 100000, "allocation": [], "variationWeights": ` + weights + `}]}}}`, LogLevel: &level})
	}
	first, last := weighted(`{"a": 97, "b": 1, "c": 1, "d": 1}`), weighted(`{"a": 1, "b": 1, "c": 1, "d": 97}`)
	defer first.Close()
	defer last.Close()
	context := Context{"userId": "user-1"}
	if *first.GetVariation("w", context) != "a" || *last.GetVariation("w", context) != "d" {
		t.Fatal("expected the first and the last weight")
	}

	checkedOne := testing.AllocsPerRun(100, func() { first.GetVariation("w", context) })
	checkedFour := testing.AllocsPerRun(100, func() { last.GetVariation("w", context) })
	if checkedFour != checkedOne {
		t.Fatalf("checking four weights allocates %.0f, checking one %.0f", checkedFour, checkedOne)
	}
}

// providerSource is a state source that only hands the data provider back.
type providerSource struct {
	d *instanceEvaluationDataProvider
}

func (providerSource) version() uint64 { return 0 }
func (s providerSource) refresh(current *evaluateDependencies) {
	current.instanceEvaluationDataProvider = s.d
}
func (providerSource) currentStickyVariables() *StickyVariables { return nil }
