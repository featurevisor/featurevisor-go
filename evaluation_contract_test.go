package featurevisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// contractDatafile is the evaluation contract's datafile: flags, a variation, a
// feature's and a global variable, dependencies through a feature and a
// variable leaf, a feature read twice by two rules, one reading two
// dependencies, a cycle, and a section a package reads.
func contractDatafile(revision string) string {
	return `{
		"schemaVersion": "4",
		"revision": "` + revision + `",
		"segments": {},
		"features": {
			"paid": {"hash": "f1", "bucketBy": "userId", "traffic": [{"key": "everyone", "conditions": "*", "percentage": 100000}]},
			"plain": {"hash": "f2", "bucketBy": "userId", "variations": [{"value": "control"}, {"value": "treatment"}],
				"variablesSchema": {"limit": {"type": "integer", "defaultValue": 5}},
				"traffic": [{"key": "everyone", "conditions": "*", "percentage": 100000, "allocation": [{"variation": "treatment", "range": [0, 100000]}]}]},
			"checkout": {"hash": "f3", "bucketBy": "userId", "traffic": [{"key": "paying", "conditions": [{"feature": "paid"}], "percentage": 100000}]},
			"beta": {"hash": "f4", "bucketBy": "userId", "traffic": [{"key": "light", "conditions": [{"variable": "theme", "operator": "equals", "value": "light"}], "percentage": 100000}]},
			"twice": {"hash": "f6", "bucketBy": "userId", "traffic": [
				{"key": "dutch", "conditions": [{"feature": "paid"}, {"attribute": "country", "operator": "equals", "value": "nl"}], "percentage": 100000},
				{"key": "paying", "conditions": [{"feature": "paid"}], "percentage": 100000}]},
			"both": {"hash": "f7", "bucketBy": "userId", "traffic": [{"key": "two", "conditions": [{"feature": "paid"}, {"feature": "checkout"}], "percentage": 100000}]},
			"loop": {"hash": "f5", "bucketBy": "userId", "traffic": [{"key": "self", "conditions": [{"feature": "loop"}], "percentage": 100000}]}
		},
		"variables": {"theme": {"type": "string", "defaultValue": "light"}},
		"tests": {"first": {"value": "` + revision + `"}}
	}`
}

// contractSeen is what a test observer records of an evaluation.
type contractSeen struct {
	Type   string
	Key    string
	Reason string
	Source EvaluationSource
}

func (seen contractSeen) String() string {
	return seen.Type + " " + seen.Key + " " + seen.Reason + " " + string(seen.Source)
}

// contractRecorder records what it observes, safe from several goroutines.
type contractRecorder struct {
	mu   sync.Mutex
	seen []contractSeen
}

func (r *contractRecorder) observe(evaluation Evaluation, options ObserveEvaluationOptions) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, contractSeen{string(evaluation.Type), evaluation.Key, string(evaluation.Reason), options.Source})
}

func (r *contractRecorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	texts := make([]string, len(r.seen))
	for index, seen := range r.seen {
		texts[index] = seen.String()
	}
	return texts
}

// contractSetup creates an instance with the modules, then a module to reach the
// module API, and counts the diagnostics it reports by code.
func contractSetup(t *testing.T, modules ...*FeaturevisorModule) (*Featurevisor, FeaturevisorModuleApi, func(code string) int) {
	t.Helper()
	var mu sync.Mutex
	codes := map[string]int{}
	level := LogLevelError
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: contractDatafile("1"),
		Context:  Context{"userId": "user-1", "user": map[string]interface{}{"country": "nl"}},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			mu.Lock()
			codes[diagnostic.Code]++
			mu.Unlock()
		},
	})
	t.Cleanup(f.Close)
	for _, module := range modules {
		if f.AddModule(module) == nil {
			t.Fatalf("module %s was not added", module.Name)
		}
	}
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "@featurevisor/test", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})
	return f, api, func(code string) int {
		mu.Lock()
		defer mu.Unlock()
		return codes[code]
	}
}

func expectList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got == nil {
		got = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n expected %q\n got      %q", what, want, got)
	}
}

func TestObserveEvaluationSeesEveryApplicationReadOnceWithItsContext(t *testing.T) {
	recorder := &contractRecorder{}
	regions := []interface{}{}
	f, _, _ := contractSetup(t, &FeaturevisorModule{
		Name: "audit",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			context := Context{}
			for key, value := range options.Context {
				context[key] = value
			}
			context["region"] = "eu"
			options.Context = context
			return options
		},
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			recorder.observe(evaluation, options)
			regions = append(regions, options.Context["region"])
		},
	})

	if !f.IsEnabled("paid") {
		t.Fatal("paid is enabled")
	}
	if f.GetVariation("plain") == nil {
		t.Fatal("plain has a variation")
	}
	if limit := f.GetVariableInteger("plain", "limit"); limit == nil || *limit != 5 {
		t.Fatal("limit is 5")
	}
	if f.GetGlobalVariable("theme") != "light" {
		t.Fatal("theme is light")
	}

	expectList(t, "observed", recorder.list(),
		"flag paid rule application",
		"variation plain allocated application",
		"variable plain variable_default application",
		"variable theme variable_default application",
	)
	// The context after every BeforeEvaluation.
	if !reflect.DeepEqual(regions, []interface{}{"eu", "eu", "eu", "eu"}) {
		t.Fatalf("observed contexts %v", regions)
	}
}

func TestObserveEvaluationSeesDependenciesBeforeTheEvaluationThatAskedForThem(t *testing.T) {
	recorder := &contractRecorder{}
	f, _, _ := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

	if !f.IsEnabled("checkout") || !f.IsEnabled("beta") {
		t.Fatal("checkout and beta are enabled")
	}

	expectList(t, "observed", recorder.list(),
		"flag paid rule dependency",
		"flag checkout rule application",
		"variable theme variable_default dependency",
		"flag beta rule application",
	)
}

// The memo must hold whatever the context holds: numbers that are not finite,
// -0, and times, compared by the instant and offset they name and never by
// their monotonic clock readings. Otherwise a dependency read twice would be
// evaluated, seen by AfterEvaluation and observed twice.
func TestObserveEvaluationSeesADependencyReadTwiceOnceWhateverTheContextHolds(t *testing.T) {
	now := time.Now()
	contexts := map[string]Context{
		"numbers": {"score": math.NaN(), "limit": math.Inf(1), "floor": math.Inf(-1), "zero": math.Copysign(0, -1)},
		"times":   {"now": now, "when": time.Date(2026, 12, 9, 0, 0, 0, 0, time.FixedZone("CET", 3600)), "later": &now},
		"nested":  {"user": map[string]interface{}{"scores": []interface{}{math.NaN(), math.Inf(1)}, "seen": now}},
	}
	for name, context := range contexts {
		t.Run(name, func(t *testing.T) {
			recorder := &contractRecorder{}
			after := 0
			f, api, _ := contractSetup(t, &FeaturevisorModule{
				Name:              "audit",
				AfterEvaluation:   func(evaluation Evaluation, _ EvaluateOptions) Evaluation { after++; return evaluation },
				ObserveEvaluation: recorder.observe,
			})

			api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first", Context: context}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
				first := scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "paid"}}, nil)
				second := scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "paid"}}, nil)
				return PackageAnswer{Reason: "answered", Details: []bool{first, second}}, nil
			})
			// Two rules of one feature read it twice in one evaluation too.
			f.IsEnabled("twice", context)

			expectList(t, "observed", recorder.list(),
				"flag paid rule dependency",
				"test first answered application",
				"flag paid rule dependency",
				"flag twice rule application",
			)
			if after != 4 {
				t.Fatalf("AfterEvaluation ran %d times, not once per evaluation", after)
			}
		})
	}
}

// Times name the same context when they name the same instant with the same
// offset, whatever their monotonic clock readings, and numbers compare by their
// bits, so NaN is the NaN it was and -0 is not 0.
func TestSessionContextComparesTimesAndNumbersByWhatTheyHold(t *testing.T) {
	now := time.Now()
	stripped := now.Round(0)
	if now == stripped {
		t.Fatal("expected a monotonic clock reading to strip")
	}
	snapshot, ok := snapshotContext(Context{"now": now, "nan": math.NaN(), "inf": math.Inf(1), "zero": math.Copysign(0, -1)})
	if !ok {
		t.Fatal("a context holding times and numbers that are not finite is remembered")
	}
	if !sameContext(snapshot, Context{"now": stripped, "nan": math.NaN(), "inf": math.Inf(1), "zero": math.Copysign(0, -1)}) {
		t.Fatal("the same values are the same context")
	}
	for name, other := range map[string]Context{
		"another instant": {"now": now.Add(time.Millisecond), "nan": math.NaN(), "inf": math.Inf(1), "zero": math.Copysign(0, -1)},
		"another offset":  {"now": now.In(time.FixedZone("far", 15*3600)), "nan": math.NaN(), "inf": math.Inf(1), "zero": math.Copysign(0, -1)},
		"another number":  {"now": now, "nan": math.NaN(), "inf": math.Inf(-1), "zero": math.Copysign(0, -1)},
		"0 for -0":        {"now": now, "nan": math.NaN(), "inf": math.Inf(1), "zero": 0.0},
	} {
		if sameContext(snapshot, other) {
			t.Fatalf("%s is another context", name)
		}
	}
}

func TestObserveEvaluationSeesBulkReadsAsBulkAndAChildsOtherReadsAsApplication(t *testing.T) {
	recorder := &contractRecorder{}
	f, _, _ := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

	f.GetFeatureEvaluations(Context{}, []string{"paid"}, OverrideOptions{})
	f.GetVariableEvaluations(Context{}, []string{"theme"}, OverrideOptions{})
	child := f.Spawn(Context{"userId": "user-2"})
	child.IsEnabled("paid")
	child.GetFeatureEvaluations(Context{}, []string{"paid"}, OverrideOptions{})
	child.GetVariableEvaluations(Context{}, []string{"theme"}, OverrideOptions{})
	child.Close()

	expectList(t, "observed", recorder.list(),
		"flag paid rule bulk",
		"variable theme variable_default bulk",
		"flag paid rule application",
		"flag paid rule bulk",
		"variable theme variable_default bulk",
	)
}

// The source goes down the call, never on the instance: a getter an observer
// calls during a bulk read is its own read.
func TestObserveEvaluationSeesWhatAnObserverReadsDuringABulkReadAsApplication(t *testing.T) {
	recorder := &contractRecorder{}
	var f *Featurevisor
	var reading atomic.Bool
	f, _, _ = contractSetup(t, &FeaturevisorModule{
		Name: "reader",
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			recorder.observe(evaluation, options)
			// An observer that reads sees its own reads: guard against reading again for them.
			if reading.CompareAndSwap(false, true) {
				f.IsEnabled("paid")
				reading.Store(false)
			}
		},
	})

	f.GetFeatureEvaluations(Context{}, []string{"paid"}, OverrideOptions{})

	expectList(t, "observed", recorder.list(), "flag paid rule bulk", "flag paid rule application")
}

// Another goroutine's read during a bulk read is that goroutine's own.
func TestObserveEvaluationSeesAnotherGoroutinesReadDuringABulkReadAsApplication(t *testing.T) {
	recorder := &contractRecorder{}
	var f *Featurevisor
	inBulk := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	f, _, _ = contractSetup(t, &FeaturevisorModule{
		Name: "audit",
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			recorder.observe(evaluation, options)
			if options.Source == EvaluationSourceBulk {
				// Hold the bulk read open while another goroutine reads.
				once.Do(func() {
					close(inBulk)
					<-done
				})
			}
		},
	})

	go func() {
		<-inBulk
		f.IsEnabled("checkout")
		close(done)
	}()
	f.GetFeatureEvaluations(Context{}, []string{"paid"}, OverrideOptions{})

	expectList(t, "observed", recorder.list(),
		"flag paid rule bulk",
		"flag paid rule dependency",
		"flag checkout rule application",
	)
}

// Observing reads the membership when it begins, as each phase does, so a module
// removed during AfterEvaluation neither observes nor is observed after it closed.
func TestObserveEvaluationReadsTheObserversWhenObservingBegins(t *testing.T) {
	calls := []string{}
	var f *Featurevisor
	f, _, _ = contractSetup(t,
		&FeaturevisorModule{Name: "remover", AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			f.RemoveModule("removed")
			return evaluation
		}},
		&FeaturevisorModule{
			Name:              "removed",
			Close:             func() { calls = append(calls, "close") },
			ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) { calls = append(calls, "observe") },
		},
	)

	f.IsEnabled("paid")

	expectList(t, "calls", calls, "close")
}

func TestObserveEvaluationSeesWhatAfterEvaluationReturnedAndErrorsWhichAfterEvaluationNeverGets(t *testing.T) {
	after := []string{}
	seen := []string{}
	f, _, _ := contractSetup(t, &FeaturevisorModule{
		Name: "kill switch",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.Type == EvaluationTypeFlag && options.FeatureKey == "plain" {
				panic("boom")
			}
			return options
		},
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			after = append(after, string(evaluation.Type)+" "+evaluation.Key)
			if evaluation.Type == EvaluationTypeFlag {
				disabled := false
				evaluation.Enabled = &disabled
			}
			return evaluation
		},
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			enabled := "unset"
			if evaluation.Enabled != nil {
				enabled = map[bool]string{true: "true", false: "false"}[*evaluation.Enabled]
			}
			seen = append(seen, evaluation.Key+" "+string(evaluation.Reason)+" "+enabled)
		},
	})

	if f.IsEnabled("paid") || f.IsEnabled("plain") {
		t.Fatal("both read as disabled")
	}

	expectList(t, "after", after, "flag paid")
	expectList(t, "observed", seen, "paid rule false", "plain error unset")
}

// A dependency that fails, such as a cycle, fails the evaluation that asked for
// it, which AfterEvaluation does not get: only evaluations that complete reach it.
func TestAfterEvaluationNeverGetsAnEvaluationADependencyFailed(t *testing.T) {
	after := []string{}
	recorder := &contractRecorder{}
	f, _, count := contractSetup(t, &FeaturevisorModule{
		Name: "audit",
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			after = append(after, evaluation.Key)
			return evaluation
		},
		ObserveEvaluation: recorder.observe,
	})

	evaluation := f.EvaluateFlag("loop")

	if evaluation.Reason != EvaluationReasonError || evaluation.Key != "loop" {
		t.Fatalf("expected the loop to fail, got %+v", evaluation)
	}
	expectList(t, "after", after)
	expectList(t, "observed", recorder.list(), "flag loop error application")
	if count("evaluation_error") != 1 {
		t.Fatalf("expected one evaluation_error, got %d", count("evaluation_error"))
	}
}

func TestObserveEvaluationPanicIsReportedOncePerModuleAndDatafile(t *testing.T) {
	recorder := &contractRecorder{}
	f, _, count := contractSetup(t,
		&FeaturevisorModule{Name: "broken", ObserveEvaluation: func(evaluation Evaluation, _ ObserveEvaluationOptions) {
			if evaluation.Key == "paid" {
				panic("observer failed")
			}
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)

	for read := 0; read < 2; read++ {
		if !f.IsEnabled("paid") {
			t.Fatal("observing changes no answer")
		}
	}
	if f.GetGlobalVariable("theme") != "light" {
		t.Fatal("observing changes no answer")
	}
	// The observers after it still see every evaluation.
	expectList(t, "observed", recorder.list(),
		"flag paid rule application", "flag paid rule application", "variable theme variable_default application")
	if count("module_observer_error") != 1 {
		t.Fatalf("expected one module_observer_error, got %d", count("module_observer_error"))
	}

	f.SetDatafile(contractDatafile("1"), true)
	f.IsEnabled("paid")
	if count("module_observer_error") != 2 {
		t.Fatalf("expected a module_observer_error for the new datafile, got %d", count("module_observer_error"))
	}
}

// Reported once per module and datafile however many goroutines observe at once,
// without a lock on the path of an observer that does not panic.
func TestObserveEvaluationPanicIsReportedOnceFromManyGoroutines(t *testing.T) {
	f, _, count := contractSetup(t, &FeaturevisorModule{Name: "broken", ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) {
		panic("observer failed")
	}})
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for read := 0; read < 50; read++ {
				if !f.IsEnabled("paid", Context{"userId": "user-1"}) {
					t.Error("observing changes no answer")
				}
			}
		}()
	}
	group.Wait()
	if count("module_observer_error") != 1 {
		t.Fatalf("expected one module_observer_error, got %d", count("module_observer_error"))
	}
}

func TestEvaluationKeyNamesTheEntryRead(t *testing.T) {
	f, _, _ := contractSetup(t, &FeaturevisorModule{
		Name: "redirect",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.Type == EvaluationTypeFlag && options.FeatureKey == "old" {
				options.FeatureKey = "paid"
			}
			if options.Type == EvaluationTypeFlag && options.FeatureKey == "circle" {
				options.FeatureKey = "loop"
			}
			return options
		},
	})

	for _, check := range []struct {
		evaluation      Evaluation
		key, featureKey string
		reason          EvaluationReason
	}{
		{f.EvaluateFlag("paid"), "paid", "paid", EvaluationReasonRule},
		{f.EvaluateFlag("old"), "paid", "paid", EvaluationReasonRule},
		{f.EvaluateVariation("plain"), "plain", "plain", EvaluationReasonAllocated},
		{f.EvaluateVariable("plain", "limit"), "plain", "plain", EvaluationReasonVariableDefault},
		{f.EvaluateGlobalVariable("theme"), "theme", "", EvaluationReasonVariableDefault},
		{f.EvaluateFlag("missing"), "missing", "missing", EvaluationReasonFeatureNotFound},
		// A failed evaluation is named as a successful one would be.
		{f.EvaluateFlag("circle"), "loop", "loop", EvaluationReasonError},
	} {
		if check.evaluation.Key != check.key || string(check.evaluation.FeatureKey) != check.featureKey || check.evaluation.Reason != check.reason {
			t.Fatalf("expected key %q, featureKey %q and reason %s, got %q, %q and %s",
				check.key, check.featureKey, check.reason, check.evaluation.Key, check.evaluation.FeatureKey, check.evaluation.Reason)
		}
	}
}

// A BeforeEvaluation phase applies whole or not at all: when a module panics
// after another redirected the feature and changed the context, the failed
// evaluation is named as asked and observed with the context it began with.
func TestABeforeEvaluationThatPanicsLeavesNoneOfItsPhasesChanges(t *testing.T) {
	var observedContext Context
	var observed Evaluation
	f, _, _ := contractSetup(t,
		&FeaturevisorModule{Name: "redirect", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			options.FeatureKey = "checkout"
			options.Context = Context{"region": "eu"}
			return options
		}},
		&FeaturevisorModule{Name: "broken", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.FeatureKey == "checkout" {
				panic("module failed")
			}
			return options
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			observed, observedContext = evaluation, options.Context
		}},
	)

	f.IsEnabled("paid")

	if observed.Key != "paid" || observed.FeatureKey != "paid" || observed.Reason != EvaluationReasonError {
		t.Fatalf("expected paid to fail as asked, got %+v", observed)
	}
	if _, present := observedContext["region"]; present || observedContext["userId"] != "user-1" {
		t.Fatalf("expected the context it began with, got %v", observedContext)
	}
}

// Diagnostics that carry an evaluation carry its key, as the detailed getter's result does.
func TestDiagnosticEvaluationsCarryTheirKey(t *testing.T) {
	keys := map[string]string{}
	level := LogLevelDebug
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: contractDatafile("1"),
		Context:  Context{"userId": "user-1"},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			if evaluation, found := diagnostic.Details["evaluation"].(Evaluation); found {
				keys[diagnostic.Code] = evaluation.Key
			}
		},
	})
	defer f.Close()

	f.IsEnabled("paid")
	f.IsEnabled("missing")

	if keys["rule"] != "paid" || keys["feature_not_found"] != "missing" {
		t.Fatalf("diagnostic evaluations lack their keys: %v", keys)
	}
}

func TestEvaluateAnswersThroughEveryPhase(t *testing.T) {
	calls := []string{}
	var observedEvaluation Evaluation
	var observedOptions ObserveEvaluationOptions
	_, api, _ := contractSetup(t, &FeaturevisorModule{
		Name: "phases",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			calls = append(calls, "before "+string(options.Type))
			context := Context{}
			for key, value := range options.Context {
				context[key] = value
			}
			context["region"] = "eu"
			options.Context = context
			return options
		},
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			calls = append(calls, "after "+string(evaluation.Type))
			return evaluation
		},
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			calls = append(calls, "observe "+string(evaluation.Type))
			observedEvaluation, observedOptions = evaluation, options
		},
	})

	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first", Context: Context{"plan": "pro"}}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		calls = append(calls, "callback")
		return PackageAnswer{Reason: "answered", Details: []interface{}{scope.Context["region"], scope.Context["plan"], scope.MatchConditions("*", nil)}}, nil
	})

	expected := Evaluation{Type: "test", Key: "first", Reason: "answered", Details: []interface{}{"eu", "pro", true}}
	if !reflect.DeepEqual(evaluation, expected) {
		t.Fatalf("expected %+v, got %+v", expected, evaluation)
	}
	expectList(t, "calls", calls, "before test", "callback", "after test", "observe test")
	if !reflect.DeepEqual(observedEvaluation, evaluation) || observedOptions.Source != EvaluationSourceApplication ||
		observedOptions.Context["region"] != "eu" || observedOptions.Context["plan"] != "pro" {
		t.Fatalf("observed %+v with %+v", observedEvaluation, observedOptions)
	}
}

// A module that builds options of its own, rather than changing those it got,
// cannot take the instance's own state from an evaluation, nor the name the
// request gave it.
func TestEvaluateKeepsTheInstancesStateWhenAModuleBuildsItsOwnOptions(t *testing.T) {
	recorder := &contractRecorder{}
	_, api, _ := contractSetup(t,
		&FeaturevisorModule{Name: "fresh", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			fresh := EvaluateOptions{}
			fresh.FeatureKey = options.FeatureKey
			fresh.Context = options.Context
			if options.FeatureKey != "" {
				fresh.Type = options.Type
			}
			return fresh
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)

	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: "answered", Details: scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "paid"}}, nil)}, nil
	})

	if evaluation.Type != "test" || evaluation.Key != "first" || evaluation.Reason != "answered" || evaluation.Details != true {
		t.Fatalf("expected an answer named by the request, got %+v", evaluation)
	}
	expectList(t, "observed", recorder.list(), "flag paid rule dependency", "test first answered application")
}

// A package's evaluation is named by its request, as JavaScript names it, so a
// module that changes Key or Type in BeforeEvaluation renames nothing: not the
// evaluation, its diagnostic or what its conditions' dependencies see.
func TestAPackageEvaluationIsNamedByItsRequest(t *testing.T) {
	recorder := &contractRecorder{}
	requesters := []string{}
	var mu sync.Mutex
	_, api, _ := contractSetup(t,
		&FeaturevisorModule{Name: "rename", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.DependencyOf != nil {
				mu.Lock()
				requesters = append(requesters, string(options.DependencyOf.Type)+" "+options.DependencyOf.Key)
				mu.Unlock()
			}
			if options.Type == "test" {
				options.Type, options.Key = "renamed", "other"
			}
			return options
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)

	answered := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: "answered", Details: scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "paid"}}, nil)}, nil
	})
	failed := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{}, nil
	})

	if answered.Type != "test" || answered.Key != "first" || failed.Type != "test" || failed.Key != "first" ||
		!strings.Contains(failed.Error.Error(), `test "first"`) {
		t.Fatalf("expected both named by the request, got %+v and %+v", answered, failed)
	}
	expectList(t, "observed", recorder.list(), "flag paid rule dependency", "test first answered application", "test first error application")
	expectList(t, "requesters", requesters, "test first")
}

func TestEvaluateFailsOnceAFailedDependencyFailedItEvenWhenTheCallbackGoesOn(t *testing.T) {
	recorder := &contractRecorder{}
	_, api, count := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})
	var during error
	var later bool

	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "loop"}}, nil)
		during = scope.Err()
		// Every condition after a failure fails too, so a callback cannot answer in part.
		later = scope.MatchConditions("*", nil)
		return PackageAnswer{Reason: "answered"}, nil
	})

	if evaluation.Type != "test" || evaluation.Key != "first" || evaluation.Reason != EvaluationReasonError {
		t.Fatalf("expected the answer to fail, got %+v", evaluation)
	}
	if evaluation.Error == nil || !strings.Contains(evaluation.Error.Error(), "Circular dependency") || !errors.Is(during, evaluation.Error) {
		t.Fatalf("expected the cycle's error, got %v and %v", evaluation.Error, during)
	}
	if later {
		t.Fatal("a condition after a failure does not match")
	}
	if count("evaluation_error") != 1 {
		t.Fatalf("expected one evaluation_error, got %d", count("evaluation_error"))
	}
	expectList(t, "observed", recorder.list(), "test first error application")
}

func TestEvaluateAnswersErrorForAFailureInAnyPhase(t *testing.T) {
	recorder := &contractRecorder{}
	failIn := ""
	_, api, count := contractSetup(t, &FeaturevisorModule{
		Name: "audit",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if failIn == "before" {
				panic("before failed")
			}
			return options
		},
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			if failIn == "after" {
				panic(errors.New("after failed"))
			}
			return evaluation
		},
		ObserveEvaluation: recorder.observe,
	})

	failures := []string{}
	for _, phase := range []string{"callback", "returned", "before", "after"} {
		failIn = phase
		evaluation := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(PackageEvaluationScope) (PackageAnswer, error) {
			switch phase {
			case "callback":
				panic("callback failed")
			case "returned":
				return PackageAnswer{}, errors.New("returned failed")
			}
			return PackageAnswer{Reason: "answered"}, nil
		})
		if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil {
			t.Fatalf("%s: expected error, got %+v", phase, evaluation)
		}
		failures = append(failures, evaluation.Error.Error())
	}

	expectList(t, "errors", failures, "callback failed", "returned failed", "before failed", "after failed")
	if count("evaluation_error") != 4 {
		t.Fatalf("expected four evaluation_error, got %d", count("evaluation_error"))
	}
	expectList(t, "observed", recorder.list(),
		"test first error application", "test first error application", "test first error application", "test first error application")
}

// A callback written for the released Evaluate does not compile against this
// one, and one that answers no reason fails with an error naming Read.
func TestEvaluateAnswersErrorWhenTheCallbackAnswersNoReason(t *testing.T) {
	recorder := &contractRecorder{}
	_, api, count := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Details: scope.MatchConditions("*", nil)}, nil
	})

	if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil || !strings.Contains(evaluation.Error.Error(), "Read") {
		t.Fatalf("expected an error naming Read, got %+v", evaluation)
	}
	if count("evaluation_error") != 1 {
		t.Fatalf("expected one evaluation_error, got %d", count("evaluation_error"))
	}
	expectList(t, "observed", recorder.list(), "test first error application")
}

// An answer of error fails as a returned error does, so every error evaluation
// has its error and its diagnostic, and AfterEvaluation never gets one.
func TestEvaluateTreatsAnAnsweredErrorAsAReturnedOne(t *testing.T) {
	recorder := &contractRecorder{}
	after := []string{}
	_, api, count := contractSetup(t, &FeaturevisorModule{
		Name: "audit",
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			after = append(after, string(evaluation.Reason))
			return evaluation
		},
		ObserveEvaluation: recorder.observe,
	})

	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: EvaluationReasonError, Details: map[string]interface{}{}}, nil
	})

	if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil || !strings.Contains(evaluation.Error.Error(), "return the error instead") {
		t.Fatalf("expected an error, got %+v", evaluation)
	}
	if count("evaluation_error") != 1 {
		t.Fatalf("expected one evaluation_error, got %d", count("evaluation_error"))
	}
	expectList(t, "after", after)
	expectList(t, "observed", recorder.list(), "test first error application")
}

func TestReadReturnsTheBodysResultWithNoAfterEvaluationAndNothingObserved(t *testing.T) {
	calls := []string{}
	_, api, _ := contractSetup(t, &FeaturevisorModule{
		Name: "audit",
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			calls = append(calls, "after")
			return evaluation
		},
		ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) { calls = append(calls, "observe") },
	})

	var matched bool
	var region interface{}
	api.Read(PackageEvaluationRequest{Type: "schema", Key: "signUp", Context: Context{"region": "eu"}}, func(scope PackageEvaluationScope) {
		matched, region = scope.MatchConditions("*", nil), scope.Context["region"]
	})

	if !matched || region != "eu" {
		t.Fatalf("read %v and %v", matched, region)
	}
	expectList(t, "calls", calls)
}

func TestReadFailsOnlyTheConditionThatFailed(t *testing.T) {
	_, api, count := contractSetup(t)

	answers := []bool{}
	var failure error
	api.Read(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) {
		answers = append(answers, scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "loop"}}, nil))
		failure = scope.Err()
		answers = append(answers, scope.MatchConditions("*", nil))
	})

	if !reflect.DeepEqual(answers, []bool{false, true}) || failure != nil {
		t.Fatalf("expected [false true] and no failure, got %v and %v", answers, failure)
	}
	if count("evaluation_error") != 1 {
		t.Fatalf("expected one evaluation_error, got %d", count("evaluation_error"))
	}
}

// A package's evaluation is an Evaluation whose Type is the package's own, which
// encodes as the package's type and decodes back equal.
func TestAPackageEvaluationEncodesItsOwnType(t *testing.T) {
	_, api, _ := contractSetup(t)
	evaluation := api.Evaluate(PackageEvaluationRequest{Type: "schema", Key: "signUp"}, func(PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: "valid", Details: map[string]interface{}{"valid": true, "hash": "s1", "issues": []interface{}{}}}, nil
	})

	encoded, err := json.Marshal(evaluation)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"type":"schema","key":"signUp","reason":"valid","details":{"hash":"s1","issues":[],"valid":true}}` {
		t.Fatalf("encoded as %s", encoded)
	}
	var decoded Evaluation
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, evaluation) {
		t.Fatalf("decoded %+v, not %+v", decoded, evaluation)
	}
}

// An observer that evaluates starts an evaluation of its own, observed as the
// application's, while the dependency it observes goes on.
func TestAnObserverThatEvaluatesStartsAnEvaluationOfItsOwn(t *testing.T) {
	recorder := &contractRecorder{}
	var f *Featurevisor
	reading := false
	f, _, _ = contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
		recorder.observe(evaluation, options)
		if options.Source == EvaluationSourceDependency && !reading {
			reading = true
			f.IsEnabled("beta")
			reading = false
		}
	}})

	if !f.IsEnabled("checkout") {
		t.Fatal("checkout is enabled")
	}

	expectList(t, "observed", recorder.list(),
		"flag paid rule dependency",
		"variable theme variable_default dependency",
		"flag beta rule application",
		"flag checkout rule application",
	)
}

// A module holds no reference to the instances it is added to, so an instance
// nobody closes is collected while its module lives on.
var contractLongLivedModule = &FeaturevisorModule{Name: "long lived", ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) {}}

// contractSentinel is held by an instance alone, so its finalizer runs once the
// instance is collected. The instance's own closures refer to it, and a
// finalizer on an object in such a cycle never runs.
type contractSentinel struct{ data [64]byte }

func TestAnUnclosedInstanceIsCollectedWhileItsModuleLivesOn(t *testing.T) {
	collected := make(chan struct{})
	func() {
		level := LogLevelFatal
		sentinel := &contractSentinel{}
		runtime.SetFinalizer(sentinel, func(collectedSentinel *contractSentinel) {
			_ = collectedSentinel.data
			close(collected)
		})
		f := CreateFeaturevisor(FeaturevisorOptions{
			Datafile: contractDatafile("1"), LogLevel: &level,
			Context: Context{"userId": "user-1", "sentinel": sentinel},
			Modules: []*FeaturevisorModule{contractLongLivedModule},
		})
		f.IsEnabled("paid")
	}()
	for attempt := 0; attempt < 50; attempt++ {
		runtime.GC()
		select {
		case <-collected:
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("the instance was kept alive")
}

// Getters, bulk reads, children, package evaluations, modules that come and go
// with panicking observers and diagnostic subscriptions, datafile and context
// changes, all at once, for the race detector. Every application read is
// observed once, and no goroutine is left behind.
func TestEverythingAtOnceObservesEveryApplicationReadOnce(t *testing.T) {
	var observedApplication, applicationCalls atomic.Int64
	f, api, _ := contractSetup(t, &FeaturevisorModule{
		Name: "counter",
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			if options.Source == EvaluationSourceApplication && evaluation.Type == EvaluationTypeFlag && evaluation.Key == "both" {
				observedApplication.Add(1)
			}
		},
	})
	goroutines := runtime.NumGoroutine()
	stop := make(chan struct{})
	var group sync.WaitGroup
	run := func(work func(round int)) {
		group.Add(1)
		go func() {
			defer group.Done()
			for round := 0; ; round++ {
				select {
				case <-stop:
					return
				default:
				}
				work(round)
			}
		}()
	}
	for worker := 0; worker < 4; worker++ {
		run(func(round int) {
			f.IsEnabled("both", Context{"n": round})
			applicationCalls.Add(1)
		})
	}
	run(func(int) { f.GetFeatureEvaluations(Context{}, nil, OverrideOptions{}) })
	run(func(int) { f.GetVariableEvaluations(Context{}, nil, OverrideOptions{}) })
	run(func(round int) {
		child := f.Spawn(Context{"userId": "user-" + strings.Repeat("x", round%3)})
		child.IsEnabled("checkout")
		child.GetFeatureEvaluations(Context{}, []string{"paid", "plain"}, OverrideOptions{})
		child.GetFeatureEvaluations(Context{}, nil, OverrideOptions{})
		child.Close()
	})
	run(func(int) {
		api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
			return PackageAnswer{Reason: "answered", Details: scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "checkout"}}, nil)}, nil
		})
	})
	run(func(round int) {
		remove := f.AddModule(&FeaturevisorModule{
			Name:              "churn-" + strings.Repeat("x", round%3),
			BeforeEvaluation:  func(options EvaluateOptions) EvaluateOptions { return options },
			AfterEvaluation:   func(evaluation Evaluation, _ EvaluateOptions) Evaluation { return evaluation },
			ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) { panic("observer failed") },
			Setup: func(api FeaturevisorModuleApi) {
				api.OnDiagnostic(func(FeaturevisorDiagnostic) {})
			},
		})
		if remove != nil {
			remove()
		}
	})
	run(func(round int) {
		f.SetDatafile(contractDatafile("r"+strings.Repeat("x", round%5)), true)
		time.Sleep(time.Millisecond)
	})
	run(func(round int) {
		f.SetContext(Context{"userId": "user-1", "round": round})
		time.Sleep(100 * time.Microsecond)
	})
	time.Sleep(time.Second)
	close(stop)
	group.Wait()

	if observed, made := observedApplication.Load(), applicationCalls.Load(); observed != made || made == 0 {
		t.Fatalf("observed %d application reads of both, made %d", observed, made)
	}
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > goroutines+2 {
		t.Fatalf("goroutines grew from %d to %d", goroutines, after)
	}
}

// A failed package evaluation's evaluation_error reaches every diagnostic
// subscriber, the calling module's own included.
func TestAFailedPackageEvaluationIsReportedToTheCallingModuleToo(t *testing.T) {
	var api FeaturevisorModuleApi
	codes := []string{}
	modules := []string{}
	contractSetup(t, &FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) {
		api = moduleApi
		moduleApi.OnDiagnostic(func(diagnostic FeaturevisorDiagnostic) {
			codes = append(codes, diagnostic.Code)
			modules = append(modules, diagnostic.Module)
		}, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelError})
	}})

	api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "loop"}}, nil)
		return PackageAnswer{Reason: "answered"}, nil
	})
	// The module API's MatchConditions reports a failed condition the same way.
	api.MatchConditions([]interface{}{map[string]interface{}{"feature": "loop"}}, nil, MatchConditionsOptions{Type: "test", Key: "second"})

	expectList(t, "the package's own diagnostics", codes, "evaluation_error", "evaluation_error")
	// The instance reports it, as JavaScript does, so it names no calling module.
	expectList(t, "the diagnostics' modules", modules, "", "")
}

// The context an observer gets is never changed after it returns: a session
// that sees the instance's context change merges the change into a copy.
func TestAnObservedContextNeverChangesAfterTheObserverReturns(t *testing.T) {
	var kept Context
	var f *Featurevisor
	f, _, _ = contractSetup(t, &FeaturevisorModule{
		Name: "tracker",
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			if evaluation.Key == "paid" && options.Source == EvaluationSourceDependency && kept == nil {
				kept = options.Context
				// The instance's context changes before the next dependency is read.
				f.SetContext(Context{"plan": "pro"})
			}
		},
	})

	f.IsEnabled("both")

	if _, changed := kept["plan"]; changed || kept["userId"] != "user-1" {
		t.Fatalf("the context an observer kept changed after it returned: %v", kept)
	}
}

// A tracker that hands a kept context to another goroutine reads a map nothing
// writes any more, for the race detector: Go cannot recover from a concurrent
// map write.
func TestAKeptContextIsSafeToReadFromAnotherGoroutine(t *testing.T) {
	var f *Featurevisor
	var readers sync.WaitGroup
	var once sync.Once
	f, _, _ = contractSetup(t, &FeaturevisorModule{
		Name: "tracker",
		ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
			if evaluation.Key != "paid" || options.Source != EvaluationSourceDependency {
				return
			}
			once.Do(func() {
				context := options.Context
				started := make(chan struct{})
				readers.Add(1)
				go func() {
					defer readers.Done()
					close(started)
					for read := 0; read < 100000; read++ {
						_ = context["plan"]
					}
				}()
				<-started
				f.SetContext(Context{"plan": "pro"})
			})
		},
	})

	f.IsEnabled("both")
	readers.Wait()
}

// A package's scope keeps its context while the dependencies its conditions read
// see the instance's context change.
func TestAScopesContextNeverChangesDuringItsCallback(t *testing.T) {
	f, api, _ := contractSetup(t)
	var during, after interface{}
	api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		f.SetContext(Context{"plan": "pro"})
		matched := scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "checkout"}}, nil)
		during, after = scope.Context["plan"], scope.Context["userId"]
		return PackageAnswer{Reason: "answered", Details: matched}, nil
	})
	if during != nil || after != "user-1" {
		t.Fatalf("the scope's context changed during its callback: plan %v, userId %v", during, after)
	}
}

// A module that leaves a dependency's context nil, or empty, keeps the memo, so a
// dependency read twice is evaluated and observed once.
func TestADependencyReadTwiceIsObservedOnceWithANilOrEmptyContext(t *testing.T) {
	for name, context := range map[string]Context{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			recorder := &contractRecorder{}
			after := 0
			f, _, _ := contractSetup(t,
				&FeaturevisorModule{Name: "strip", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
					if options.FeatureKey == "twice" {
						options.Context = context
					}
					return options
				}},
				&FeaturevisorModule{
					Name:              "audit",
					AfterEvaluation:   func(evaluation Evaluation, _ EvaluateOptions) Evaluation { after++; return evaluation },
					ObserveEvaluation: recorder.observe,
				},
			)

			f.IsEnabled("twice")

			expectList(t, "observed", recorder.list(), "flag paid rule dependency", "flag twice rule application")
			if after != 2 {
				t.Fatalf("AfterEvaluation ran %d times, not once per evaluation", after)
			}
		})
	}
}

// An AfterEvaluation that returns no evaluation, the zero Evaluation, fails the
// evaluation, a getter's and a package's alike, as JavaScript fails one that
// returns nothing.
func TestAnAfterEvaluationThatReturnsNoEvaluationFailsTheEvaluation(t *testing.T) {
	recorder := &contractRecorder{}
	f, api, count := contractSetup(t,
		&FeaturevisorModule{Name: "forgetful", AfterEvaluation: func(Evaluation, EvaluateOptions) Evaluation { return Evaluation{} }},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)

	flag := f.EvaluateFlag("paid")
	if value := f.GetGlobalVariable("theme"); value != nil {
		t.Fatalf("a failed global variable has no value, got %v", value)
	}
	answer := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: "answered"}, nil
	})

	for _, evaluation := range []Evaluation{flag, answer} {
		if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil || !strings.Contains(evaluation.Error.Error(), "afterEvaluation of forgetful returned no evaluation") {
			t.Fatalf("expected the evaluation to fail, got %+v", evaluation)
		}
	}
	if flag.Key != "paid" || answer.Key != "first" {
		t.Fatalf("expected the failures named, got %q and %q", flag.Key, answer.Key)
	}
	if count("evaluation_error") != 3 {
		t.Fatalf("expected three evaluation_error, got %d", count("evaluation_error"))
	}
	expectList(t, "observed", recorder.list(), "flag paid error application", "variable theme error application", "test first error application")
}

// A panic with nil is a panic, in every phase, even when GODEBUG has panicnil=1
// and recover reports it as nothing, as an application whose go.mod predates
// Go 1.21 runs by default.
func TestAPanicWithNilFailsLikeAnyOtherInEveryPhase(t *testing.T) {
	t.Setenv("GODEBUG", "panicnil=1")
	recorder := &contractRecorder{}
	module := func(name string, configure func(*FeaturevisorModule)) *FeaturevisorModule {
		m := &FeaturevisorModule{Name: name}
		configure(m)
		return m
	}
	f, api, count := contractSetup(t,
		module("before", func(m *FeaturevisorModule) {
			m.BeforeEvaluation = func(options EvaluateOptions) EvaluateOptions {
				if options.FeatureKey == "paid" || options.Key == "before" {
					panic(nil)
				}
				return options
			}
		}),
		module("bucket", func(m *FeaturevisorModule) {
			m.BucketValue = func(options ConfigureBucketValueOptions) BucketValue {
				if options.FeatureKey == "plain" {
					panic(nil)
				}
				return options.BucketValue
			}
		}),
		module("after", func(m *FeaturevisorModule) {
			m.AfterEvaluation = func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
				if evaluation.Key == "checkout" || evaluation.Key == "after" {
					panic(nil)
				}
				return evaluation
			}
		}),
		module("observer", func(m *FeaturevisorModule) {
			m.ObserveEvaluation = func(Evaluation, ObserveEvaluationOptions) { panic(nil) }
		}),
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)

	evaluations := []Evaluation{f.EvaluateFlag("paid"), f.EvaluateFlag("plain"), f.EvaluateFlag("checkout")}
	for _, key := range []string{"callback", "before", "after"} {
		evaluations = append(evaluations, api.Evaluate(PackageEvaluationRequest{Type: "test", Key: key}, func(PackageEvaluationScope) (PackageAnswer, error) {
			if key == "callback" {
				panic(nil)
			}
			return PackageAnswer{Reason: "answered"}, nil
		}))
	}

	for _, evaluation := range evaluations {
		if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil {
			t.Fatalf("a panic with nil fails the evaluation, got %+v", evaluation)
		}
	}
	// checkout reads paid, which fails as its own evaluation too.
	if count("evaluation_error") != 7 || count("module_observer_error") != 1 {
		t.Fatalf("expected seven evaluation_error and one module_observer_error, got %d and %d", count("evaluation_error"), count("module_observer_error"))
	}
	if len(recorder.list()) != 7 {
		t.Fatalf("expected every evaluation observed, the dependency checkout reads included, got %q", recorder.list())
	}
	if f.AddModule(&FeaturevisorModule{Name: "setup", Setup: func(FeaturevisorModuleApi) { panic(nil) }}) != nil || count("module_setup_error") != 1 {
		t.Fatal("a setup that panics with nil is not registered")
	}
}

// Read reports a BeforeEvaluation that panics by the module that panicked, and
// goes on with the options as they were.
func TestReadNamesTheModuleWhoseBeforeEvaluationPanicked(t *testing.T) {
	var reported FeaturevisorDiagnostic
	level := LogLevelError
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: contractDatafile("1"),
		Context:  Context{"userId": "user-1"},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			if diagnostic.Code == "evaluation_error" {
				reported = diagnostic
			}
		},
	})
	defer f.Close()
	f.AddModule(&FeaturevisorModule{Name: "broken", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions { panic("before failed") }})
	var api FeaturevisorModuleApi
	f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})

	matched := false
	api.Read(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) {
		matched = scope.MatchConditions("*", nil)
	})

	if !matched || reported.Message != "beforeEvaluation failed" || reported.ModuleName != "broken" || reported.Module != "" {
		t.Fatalf("expected the read to go on and report the module that panicked, got %v and %+v", matched, reported)
	}
}

// The record of observers that panicked lets go of a module once it is removed,
// and of every module once a new datafile is set, as JavaScript's does.
func TestTheObserverFailureRecordHoldsNoRemovedModule(t *testing.T) {
	broken := func(name string) *FeaturevisorModule {
		return &FeaturevisorModule{Name: name, ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) { panic("observer failed") }}
	}
	f, _, count := contractSetup(t)
	remove := f.AddModule(broken("first"))
	f.AddModule(broken("second"))
	f.IsEnabled("paid")
	failures := func() int {
		f.modulesManager.failedMu.Lock()
		defer f.modulesManager.failedMu.Unlock()
		return len(f.modulesManager.failedObservers)
	}
	if failures() != 2 || count("module_observer_error") != 2 {
		t.Fatalf("expected two failures recorded and reported, got %d and %d", failures(), count("module_observer_error"))
	}

	remove()
	if failures() != 1 {
		t.Fatalf("expected the removed module's failure let go, %d left", failures())
	}
	f.RemoveModule("second")
	if failures() != 0 {
		t.Fatalf("expected no failure left, %d left", failures())
	}

	f.AddModule(broken("third"))
	f.IsEnabled("paid")
	f.SetDatafile(contractDatafile("2"), true)
	if failures() != 0 {
		t.Fatalf("expected a new datafile to clear the record, %d left", failures())
	}
}

// Every public getter, on an instance and a child, is observed once as application.
func TestEveryPublicGetterIsObservedOnceAsApplication(t *testing.T) {
	recorder := &contractRecorder{}
	f, _, _ := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})
	c := f.Spawn(Context{"userId": "user-2"})
	defer c.Close()
	var into map[string]interface{}
	var list []string
	calls := map[string]func(){
		"EvaluateFlag":                      func() { f.EvaluateFlag("paid") },
		"IsEnabled":                         func() { f.IsEnabled("paid") },
		"EvaluateVariation":                 func() { f.EvaluateVariation("plain") },
		"GetVariation":                      func() { f.GetVariation("plain") },
		"EvaluateVariable":                  func() { f.EvaluateVariable("plain", "limit") },
		"GetVariable":                       func() { f.GetVariable("plain", "limit") },
		"GetVariableInteger":                func() { f.GetVariableInteger("plain", "limit") },
		"GetVariableDouble":                 func() { f.GetVariableDouble("plain", "limit") },
		"GetVariableString":                 func() { f.GetVariableString("plain", "limit") },
		"GetVariableBoolean":                func() { f.GetVariableBoolean("plain", "limit") },
		"GetVariableArray":                  func() { f.GetVariableArray("plain", "limit") },
		"GetVariableObject":                 func() { f.GetVariableObject("plain", "limit") },
		"GetVariableJSON":                   func() { f.GetVariableJSON("plain", "limit") },
		"GetVariableObjectInto":             func() { _ = f.GetVariableObjectInto("plain", "limit", &into) },
		"GetVariableArrayInto":              func() { _ = f.GetVariableArrayInto("plain", "limit", &list) },
		"EvaluateGlobalVariable":            func() { f.EvaluateGlobalVariable("theme") },
		"GetGlobalVariable":                 func() { f.GetGlobalVariable("theme") },
		"GetGlobalVariableString":           func() { f.GetGlobalVariableString("theme") },
		"GetGlobalVariableObjectInto":       func() { _ = f.GetGlobalVariableObjectInto("theme", &into) },
		"GetGlobalVariableArrayInto":        func() { _ = f.GetGlobalVariableArrayInto("theme", &list) },
		"child.IsEnabled":                   func() { c.IsEnabled("paid") },
		"child.GetVariation":                func() { c.GetVariation("plain") },
		"child.GetVariable":                 func() { c.GetVariable("plain", "limit") },
		"child.GetVariableInteger":          func() { c.GetVariableInteger("plain", "limit") },
		"child.GetVariableObjectInto":       func() { _ = c.GetVariableObjectInto("plain", "limit", &into) },
		"child.GetGlobalVariable":           func() { c.GetGlobalVariable("theme") },
		"child.GetGlobalVariableString":     func() { c.GetGlobalVariableString("theme") },
		"child.GetGlobalVariableObjectInto": func() { _ = c.GetGlobalVariableObjectInto("theme", &into) },
		"child.EvaluateFlag":                func() { c.EvaluateFlag("paid") },
		"child.EvaluateVariable":            func() { c.EvaluateVariable("plain", "limit") },
	}
	for name, call := range calls {
		recorder.mu.Lock()
		recorder.seen = nil
		recorder.mu.Unlock()
		call()
		seen := recorder.list()
		if len(seen) != 1 || !strings.HasSuffix(seen[0], " application") {
			t.Errorf("%s observed %q", name, seen)
		}
	}
}

// bucketKeyFails is a module whose BucketKey panics, so every evaluation that
// buckets fails while evaluating.
func bucketKeyFails() *FeaturevisorModule {
	return &FeaturevisorModule{Name: "buckets", BucketKey: func(ConfigureBucketKeyOptions) BucketKey { panic("bucket key failed") }}
}

// An evaluation that fails while evaluating, as when a module's BucketKey
// panics, never reaches AfterEvaluation, as one failing in any other phase
// does not, and keeps the call's default.
func TestAnEvaluationThatFailsWhileEvaluatingNeverReachesAfterEvaluationAndKeepsTheDefault(t *testing.T) {
	recorder := &contractRecorder{}
	after := []string{}
	f, _, _ := contractSetup(t,
		bucketKeyFails(),
		&FeaturevisorModule{Name: "after", AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			after = append(after, string(evaluation.Type)+" "+evaluation.Key)
			return evaluation
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)
	fallback := VariationValue("fallback")

	flag := f.EvaluateFlag("paid")
	variation := f.EvaluateVariation("plain", OverrideOptions{DefaultVariationValue: &fallback})
	value := f.GetVariation("plain", OverrideOptions{DefaultVariationValue: &fallback})
	limit := f.GetVariable("plain", "limit", OverrideOptions{DefaultVariableValue: 7, DefaultVariableValueSet: true})
	theme := f.GetGlobalVariable("theme")

	if flag.Reason != EvaluationReasonError || flag.Key != "paid" || flag.Error == nil || !strings.Contains(flag.Error.Error(), "bucket key failed") {
		t.Fatalf("expected the flag to fail, got %+v", flag)
	}
	if variation.Reason != EvaluationReasonError || variation.Key != "plain" || variation.VariationValue == nil || *variation.VariationValue != "fallback" {
		t.Fatalf("expected the variation to fail with the call's default, got %+v", variation)
	}
	if value == nil || *value != "fallback" || limit != 7 || theme != "light" {
		t.Fatalf("expected the defaults and the theme, got %v, %v and %v", value, limit, theme)
	}
	expectList(t, "after", after, "variable theme")
	expectList(t, "observed", recorder.list(),
		"flag paid error application",
		"variation plain error application",
		"variation plain error application",
		"variable plain error application",
		"variable theme variable_default application",
	)
}

// A variation or a variable reads its flag first. When that flag fails while
// evaluating, the variation or variable fails with the flag's error, and one
// read reports one evaluation_error.
func TestAVariationOrVariableWhoseFlagFailedIsReportedOnce(t *testing.T) {
	f, _, count := contractSetup(t, bucketKeyFails())

	variation := f.EvaluateVariation("plain")
	variable := f.EvaluateVariable("plain", "limit")
	if count("evaluation_error") != 2 {
		t.Fatalf("expected one evaluation_error for each read, got %d", count("evaluation_error"))
	}
	for _, evaluation := range []Evaluation{variation, variable} {
		if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil || evaluation.Error.Error() != "panic: bucket key failed" {
			t.Fatalf("expected the flag's error, got %+v", evaluation)
		}
	}
	if f.IsEnabled("paid") || f.GetVariation("plain") != nil || f.GetVariable("plain", "limit") != nil {
		t.Fatal("a failed read has no value")
	}
	if count("evaluation_error") != 5 {
		t.Fatalf("expected one evaluation_error for each read, got %d", count("evaluation_error"))
	}
}

// A BeforeEvaluation that returns no options, the zero EvaluateOptions, fails
// the evaluation with an error naming the module, as one returning no
// evaluation from AfterEvaluation does, for a getter, a global variable and a
// package's evaluation. A Read reports it and goes on.
func TestABeforeEvaluationThatReturnsNoOptionsFailsNamingTheModule(t *testing.T) {
	recorder := &contractRecorder{}
	var reported []FeaturevisorDiagnostic
	var mu sync.Mutex
	f, api, count := contractSetup(t,
		&FeaturevisorModule{Name: "forgetful", BeforeEvaluation: func(EvaluateOptions) EvaluateOptions { return EvaluateOptions{} }},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe, Setup: func(moduleApi FeaturevisorModuleApi) {
			moduleApi.OnDiagnostic(func(diagnostic FeaturevisorDiagnostic) {
				mu.Lock()
				reported = append(reported, diagnostic)
				mu.Unlock()
			}, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelError})
		}},
	)

	flag := f.EvaluateFlag("paid")
	global := f.EvaluateGlobalVariable("theme")
	answer := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: "answered"}, nil
	})
	read := false
	api.Read(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) {
		read = scope.Context["userId"] == "user-1"
	})

	for _, evaluation := range []Evaluation{flag, global, answer} {
		if evaluation.Reason != EvaluationReasonError || evaluation.Error == nil || evaluation.Error.Error() != "beforeEvaluation of forgetful returned no options" {
			t.Fatalf("expected the evaluation to fail naming the module, got %+v", evaluation)
		}
	}
	if flag.Key != "paid" || global.Key != "theme" || answer.Key != "first" || !read {
		t.Fatalf("expected the failures named as asked and the read to go on, got %q, %q, %q and %v", flag.Key, global.Key, answer.Key, read)
	}
	if count("evaluation_error") != 4 {
		t.Fatalf("expected four evaluation_error, got %d", count("evaluation_error"))
	}
	mu.Lock()
	last := reported[len(reported)-1]
	mu.Unlock()
	if last.ModuleName != "forgetful" || !strings.Contains(fmt.Sprint(last.OriginalError), "returned no options") {
		t.Fatalf("expected the read's report to name the module, got %+v", last)
	}
	expectList(t, "observed", recorder.list(), "flag paid error application", "variable theme error application", "test first error application")
}

// Options a module builds of its own are options, not nothing, even without a
// Type or a Key: a package's evaluation keeps the name its request gave it.
func TestABeforeEvaluationThatBuildsItsOwnOptionsReturnsOptions(t *testing.T) {
	_, api, count := contractSetup(t, &FeaturevisorModule{Name: "fresh", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
		fresh := EvaluateOptions{}
		fresh.Context = Context{"userId": "user-2"}
		return fresh
	}})

	answer := api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
		return PackageAnswer{Reason: "answered", Details: scope.Context["userId"]}, nil
	})

	if answer.Reason != "answered" || answer.Key != "first" || answer.Details != "user-2" || count("evaluation_error") != 0 {
		t.Fatalf("expected an answer with the module's context, got %+v", answer)
	}
}

// An evaluation a module's AfterEvaluation returns new, without a Key, gets
// the evaluation's key before observers or the caller see it.
func TestANewEvaluationAModuleReturnsGetsItsKeyBeforeAnythingSeesIt(t *testing.T) {
	recorder := &contractRecorder{}
	f, api, count := contractSetup(t,
		&FeaturevisorModule{Name: "fresh", AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			return Evaluation{
				Type: evaluation.Type, FeatureKey: evaluation.FeatureKey, VariableKey: evaluation.VariableKey, Reason: evaluation.Reason,
				Enabled: evaluation.Enabled, VariationValue: evaluation.VariationValue, Variation: evaluation.Variation,
				VariableValue: evaluation.VariableValue, Details: evaluation.Details,
			}
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe},
	)

	evaluations := []Evaluation{
		f.EvaluateFlag("checkout"),
		f.EvaluateVariation("plain"),
		f.EvaluateGlobalVariable("theme"),
		api.Evaluate(PackageEvaluationRequest{Type: "test", Key: "first"}, func(PackageEvaluationScope) (PackageAnswer, error) {
			return PackageAnswer{Reason: "answered", Details: true}, nil
		}),
	}

	keys := []string{}
	for _, evaluation := range evaluations {
		keys = append(keys, evaluation.Key)
	}
	expectList(t, "keys", keys, "checkout", "plain", "theme", "first")
	expectList(t, "observed", recorder.list(),
		"flag paid rule dependency",
		"flag checkout rule application",
		"variation plain allocated application",
		"variable theme variable_default application",
		"test first answered application",
	)
	if count("evaluation_error") != 0 {
		t.Fatalf("expected no evaluation_error, got %d", count("evaluation_error"))
	}
}

// A module changes the context by returning new options with a new context,
// never by writing into the one it gets, so the caller's context, the
// instance's and what an observer kept of an earlier evaluation never change.
func TestAModuleReturnsANewContextAndLeavesTheOneItGot(t *testing.T) {
	var kept []Context
	f, _, _ := contractSetup(t,
		&FeaturevisorModule{Name: "plan", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			context := make(Context, len(options.Context)+1)
			for key, value := range options.Context {
				context[key] = value
			}
			context["plan"] = string(options.FeatureKey)
			options.Context = context
			return options
		}},
		&FeaturevisorModule{Name: "audit", ObserveEvaluation: func(_ Evaluation, options ObserveEvaluationOptions) {
			kept = append(kept, options.Context)
		}},
	)
	caller := Context{"country": "nl"}

	f.IsEnabled("paid", caller)
	f.GetFeatureEvaluations(caller, []string{"paid", "checkout"}, OverrideOptions{})

	if len(caller) != 1 || f.GetContext(nil)["plan"] != nil {
		t.Fatalf("the caller's or the instance's context changed: %v and %v", caller, f.GetContext(nil))
	}
	plans := []string{}
	for _, context := range kept {
		plans = append(plans, context["plan"].(string))
	}
	expectList(t, "the plans observers kept", plans, "paid", "paid", "paid", "checkout")
}

// A dependency is observed once for each evaluation that reads it, since a
// module may answer it differently for each: both reads paid, and so does
// checkout, which both reads too.
func TestADependencyIsObservedOnceForEachEvaluationThatReadsIt(t *testing.T) {
	recorder := &contractRecorder{}
	f, _, _ := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

	if !f.IsEnabled("both") {
		t.Fatal("both is enabled")
	}

	expectList(t, "observed", recorder.list(),
		"flag paid rule dependency",
		"flag paid rule dependency",
		"flag checkout rule dependency",
		"flag both rule application",
	)
}

// Observing reads the observers when it begins, so a module a diagnostic handler
// adds while an evaluation is in progress, even after its AfterEvaluation
// failed, observes that evaluation.
func TestAModuleAddedByADiagnosticHandlerObservesTheEvaluationInProgress(t *testing.T) {
	recorder := &contractRecorder{}
	var f *Featurevisor
	added := false
	level := LogLevelError
	f = CreateFeaturevisor(FeaturevisorOptions{
		Datafile: contractDatafile("1"),
		Context:  Context{"userId": "user-1"},
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			if diagnostic.Code == "evaluation_error" && !added {
				added = true
				f.AddModule(&FeaturevisorModule{Name: "late", ObserveEvaluation: recorder.observe})
			}
		},
	})
	defer f.Close()
	f.AddModule(&FeaturevisorModule{Name: "broken", AfterEvaluation: func(Evaluation, EvaluateOptions) Evaluation { panic("after failed") }})

	f.IsEnabled("paid")

	expectList(t, "observed", recorder.list(), "flag paid error application")
}

// A failure of a package's Read, a condition's or a module's, and of the module
// API's MatchConditions, reaches every diagnostic subscriber, the calling
// module's own included, as Evaluate's does.
func TestReadFailuresReachTheCallingModuleToo(t *testing.T) {
	var api FeaturevisorModuleApi
	codes := []string{}
	contractSetup(t,
		&FeaturevisorModule{Name: "broken", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.Type == "test" && options.Key == "broken" {
				panic("before failed")
			}
			return options
		}},
		&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) {
			api = moduleApi
			moduleApi.OnDiagnostic(func(diagnostic FeaturevisorDiagnostic) {
				codes = append(codes, diagnostic.Code)
			}, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelError})
		}},
	)

	api.Read(PackageEvaluationRequest{Type: "test", Key: "first"}, func(scope PackageEvaluationScope) {
		scope.MatchConditions([]interface{}{map[string]interface{}{"feature": "loop"}}, nil)
	})
	api.Read(PackageEvaluationRequest{Type: "test", Key: "broken"}, func(PackageEvaluationScope) {})
	api.MatchConditions([]interface{}{map[string]interface{}{"feature": "loop"}}, nil)

	expectList(t, "the package's own diagnostics", codes, "evaluation_error", "evaluation_error", "evaluation_error")
}

// Modules of one name added from many goroutines at once: one is added, and
// every other is a duplicate whose Setup never runs, since the name is held
// while the first sets up. A Setup that adds its own name is a duplicate too.
func TestOneModuleNameFromManyGoroutinesIsSetUpOnce(t *testing.T) {
	f, _, count := contractSetup(t)
	var setups, closes, added atomic.Int32
	var start, done sync.WaitGroup
	start.Add(1)
	for index := 0; index < 16; index++ {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			module := &FeaturevisorModule{
				Name: "shared",
				Setup: func(FeaturevisorModuleApi) {
					setups.Add(1)
					time.Sleep(time.Millisecond)
				},
				Close: func() { closes.Add(1) },
			}
			if f.AddModule(module) != nil {
				added.Add(1)
			}
		}()
	}
	start.Done()
	done.Wait()

	if added.Load() != 1 || setups.Load() != 1 || closes.Load() != 0 || count("duplicate_module") != 15 {
		t.Fatalf("expected one module set up, got %d added, %d setups, %d closes and %d duplicates", added.Load(), setups.Load(), closes.Load(), count("duplicate_module"))
	}

	inner := false
	f.AddModule(&FeaturevisorModule{Name: "nested", Setup: func(FeaturevisorModuleApi) {
		inner = f.AddModule(&FeaturevisorModule{Name: "nested"}) != nil
	}})
	if inner || count("duplicate_module") != 16 {
		t.Fatalf("expected the nested module to be a duplicate, got %v and %d", inner, count("duplicate_module"))
	}
	// A module whose Setup panicked lets go of its name.
	f.AddModule(&FeaturevisorModule{Name: "retried", Setup: func(FeaturevisorModuleApi) { panic("setup failed") }})
	if f.AddModule(&FeaturevisorModule{Name: "retried"}) == nil {
		t.Fatal("a module whose Setup failed kept its name")
	}
}

// An evaluation's JSON is written as JavaScript writes one, its error as the
// error's message, and reads back with that message.
func TestAnEvaluationWritesItsErrorAsItsMessage(t *testing.T) {
	f, _, _ := contractSetup(t)
	evaluation := f.EvaluateFlag("loop")

	encoded, err := json.Marshal(evaluation)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"type":"flag","key":"loop","featureKey":"loop","reason":"error","error":"Circular dependency"}` {
		t.Fatalf("encoded as %s", encoded)
	}
	var decoded Evaluation
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Key != "loop" || decoded.Reason != EvaluationReasonError || decoded.Error == nil || decoded.Error.Error() != "Circular dependency" {
		t.Fatalf("decoded %+v", decoded)
	}
	variable, _ := json.Marshal(f.EvaluateVariable("plain", "limit"))
	if !strings.Contains(string(variable), `"variableSchema":{`) || strings.Contains(string(variable), `"error"`) {
		t.Fatalf("expected a feature's fields at the top level and no error, got %s", variable)
	}
}

// A composition that cannot be read, such as one composing a reserved key, is a
// dependency failure: the variable composing it fails with one evaluation_error
// and the inner one is not observed. A module's own panic in a nested
// evaluation is not: that evaluation is observed as a failed dependency, and
// the variable composing it reads no value, as in JavaScript.
func TestANestedCompositionThatCannotBeReadFailsTheCallOnce(t *testing.T) {
	recorder := &contractRecorder{}
	level := LogLevelError
	failures := 0
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile: `{"schemaVersion": "4", "revision": "1", "segments": {}, "features": {}, "variables": {
			"theme": {"type": "string", "defaultValue": "light"},
			"reserved": {"type": "object", "compose": [{"key": "__proto__", "variable": "theme"}]},
			"outer": {"type": "object", "compose": [{"key": "nested", "variable": "reserved"}]},
			"guarded": {"type": "object", "compose": [{"key": "theme", "variable": "theme"}]},
			"around": {"type": "object", "compose": [{"key": "nested", "variable": "guarded"}]}
		}}`,
		LogLevel: &level,
		OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
			if diagnostic.Code == "evaluation_error" {
				failures++
			}
		},
	})
	defer f.Close()
	f.AddModule(&FeaturevisorModule{Name: "guard", BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
		if options.VariableKey != nil && *options.VariableKey == "guarded" {
			panic("guard failed")
		}
		return options
	}})
	f.AddModule(&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

	outer := f.EvaluateGlobalVariable("outer")
	if outer.Reason != EvaluationReasonError || failures != 1 {
		t.Fatalf("expected the outer variable to fail once, got %+v and %d", outer, failures)
	}
	around := f.GetGlobalVariable("around")
	if !reflect.DeepEqual(around, map[string]interface{}{"nested": nil}) || failures != 2 {
		t.Fatalf("expected the nested member without a value and one more evaluation_error, got %v and %d", around, failures)
	}
	expectList(t, "observed", recorder.list(),
		"variable outer error application",
		"variable guarded error dependency",
		"variable around variable_composed application",
	)
}

// A diagnostic handler that panics while an observer's failure is reported, an
// instance's, a module's or an error event listener's, neither escapes the
// getter nor stops the observers after the one that failed.
func TestAHandlerThatPanicsWhileAnObserverFailureIsReportedStopsNothing(t *testing.T) {
	recorder := &contractRecorder{}
	level := LogLevelError
	f := CreateFeaturevisor(FeaturevisorOptions{
		Datafile:     contractDatafile("1"),
		Context:      Context{"userId": "user-1"},
		LogLevel:     &level,
		OnDiagnostic: func(FeaturevisorDiagnostic) { panic("handler failed") },
	})
	defer f.Close()
	f.On(EventNameError, func(EventDetails) { panic("listener failed") })
	f.AddModule(&FeaturevisorModule{Name: "broken", ObserveEvaluation: func(Evaluation, ObserveEvaluationOptions) { panic("observer failed") }, Setup: func(api FeaturevisorModuleApi) {
		api.OnDiagnostic(func(FeaturevisorDiagnostic) { panic(nil) }, FeaturevisorModuleDiagnosticOptions{LogLevel: LogLevelError})
	}})
	f.AddModule(&FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

	if !f.IsEnabled("paid") {
		t.Fatal("paid is enabled")
	}

	expectList(t, "observed", recorder.list(), "flag paid rule application")
}

// contractPlan is an application's own named type, as an enum often is.
type contractPlan string

// The memo holds for every collection and common value type conditions read
// from a context, typed lists and maps, named types, a UUID's array and a
// struct of exported fields, so a dependency read twice is observed once.
func TestADependencyReadTwiceIsObservedOnceWhateverCollectionTheContextHolds(t *testing.T) {
	values := map[string]interface{}{
		"strings":   []string{"nl", "de"},
		"numbers":   []int{1, 2, 3},
		"labels":    map[string]string{"tier": "gold"},
		"nested":    map[string][]float64{"scores": {0.5, math.NaN()}},
		"named":     contractPlan("pro"),
		"uuid":      [16]byte{1, 2, 3, 4},
		"structure": struct{ Plan string }{Plan: "pro"},
	}
	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			recorder := &contractRecorder{}
			f, _, _ := contractSetup(t, &FeaturevisorModule{Name: "audit", ObserveEvaluation: recorder.observe})

			f.IsEnabled("twice", Context{"value": value})

			expectList(t, "observed", recorder.list(), "flag paid rule dependency", "flag twice rule application")
		})
	}
}

// contractReader is what an instance and a child share to read a variation or a variable.
type contractReader interface {
	EvaluateVariation(string, ...interface{}) Evaluation
	GetVariation(string, ...interface{}) *string
	EvaluateVariable(string, VariableKey, ...interface{}) Evaluation
	GetVariable(string, string, ...interface{}) VariableValue
	EvaluateGlobalVariable(string, ...interface{}) Evaluation
	GetGlobalVariable(string, ...interface{}) VariableValue
}

// A failed variation or variable gives the call's default whatever failed, a
// module's AfterEvaluation, its BeforeEvaluation for a global variable, or the
// dependency session, and the detailed evaluation carries it with reason error.
func TestAFailedVariationOrVariableGivesTheCallsDefaultWhateverFailed(t *testing.T) {
	failing := &FeaturevisorModule{
		Name: "failing",
		BeforeEvaluation: func(options EvaluateOptions) EvaluateOptions {
			if options.GlobalVariable {
				panic("before failed")
			}
			return options
		},
		AfterEvaluation: func(evaluation Evaluation, _ EvaluateOptions) Evaluation {
			if evaluation.Type == EvaluationTypeVariation || evaluation.Key == "plain" {
				panic("after failed")
			}
			return evaluation
		},
	}
	f, _, _ := contractSetup(t, failing)
	fallback := VariationValue("fallback")
	variationOptions := OverrideOptions{DefaultVariationValue: &fallback}
	variableOptions := func(value VariableValue) OverrideOptions {
		return OverrideOptions{DefaultVariableValue: value, DefaultVariableValueSet: true}
	}

	for name, children := range map[string]func() contractReader{
		"instance": func() contractReader { return f },
		"child":    func() contractReader { return f.Spawn(Context{}) },
	} {
		t.Run(name, func(t *testing.T) {
			reader := children()

			variation := reader.EvaluateVariation("plain", Context{}, variationOptions)
			if variation.Reason != EvaluationReasonError || variation.VariationValue == nil || *variation.VariationValue != "fallback" {
				t.Fatalf("the detailed variation was %+v", variation)
			}
			if got := reader.GetVariation("plain", Context{}, variationOptions); got == nil || *got != "fallback" {
				t.Fatalf("the variation was %v", got)
			}
			if got := reader.GetVariation("plain"); got != nil {
				t.Fatalf("without a default the variation was %v", *got)
			}

			limit := reader.EvaluateVariable("plain", "limit", Context{}, variableOptions(3))
			if limit.Reason != EvaluationReasonError || limit.VariableValue != 3 {
				t.Fatalf("the detailed variable was %+v", limit)
			}
			if got := reader.GetVariable("plain", "limit", Context{}, variableOptions(3)); got != 3 {
				t.Fatalf("the variable was %v", got)
			}
			if got := reader.GetVariable("plain", "limit"); got != nil {
				t.Fatalf("without a default the variable was %v", got)
			}

			theme := reader.EvaluateGlobalVariable("theme", Context{}, variableOptions("dark"))
			if theme.Reason != EvaluationReasonError || theme.VariableValue != "dark" {
				t.Fatalf("the detailed global variable was %+v", theme)
			}
			if got := reader.GetGlobalVariable("theme", Context{}, variableOptions("dark")); got != "dark" {
				t.Fatalf("the global variable was %v", got)
			}
			if got := reader.GetGlobalVariable("theme"); got != nil {
				t.Fatalf("without a default the global variable was %v", got)
			}

			// A dependency cycle fails the evaluation that asked for it.
			if got := reader.GetVariation("loop", Context{}, variationOptions); got == nil || *got != "fallback" {
				t.Fatalf("the variation of a cycle was %v", got)
			}
		})
	}
}

// A getter's own recovery returns the call's default, as JavaScript's getter
// catch does. No datafile or module can make the evaluation panic past its own
// recovery, so the test builds an instance with only its diagnostics, which
// panics in the getter outside the evaluation.
func TestGetterRecoveryReturnsTheCallsDefault(t *testing.T) {
	real, _, _ := contractSetup(t)
	broken := &Featurevisor{diagnostics: real.diagnostics}
	child := &FeaturevisorChild{parent: broken}
	variation := VariationValue("fallback")
	options := OverrideOptions{
		DefaultVariationValue:   &variation,
		DefaultVariableValue:    "fallback-value",
		DefaultVariableValueSet: true,
	}

	for name, getters := range map[string]struct {
		variation func() *string
		variable  func() VariableValue
	}{
		"instance": {
			func() *string { return broken.GetVariation("plain", options) },
			func() VariableValue { return broken.GetVariable("plain", "limit", options) },
		},
		"child": {
			func() *string { return child.GetVariation("plain", options) },
			func() VariableValue { return child.GetVariable("plain", "limit", options) },
		},
	} {
		if got := getters.variation(); got == nil || *got != "fallback" {
			t.Errorf("%s GetVariation = %v, want the default", name, got)
		}
		if got := getters.variable(); got != "fallback-value" {
			t.Errorf("%s GetVariable = %v, want the default", name, got)
		}
	}

	if got := broken.GetVariation("plain"); got != nil {
		t.Errorf("GetVariation without a default = %v, want nil", *got)
	}
	if got := broken.GetVariable("plain", "limit"); got != nil {
		t.Errorf("GetVariable without a default = %v, want nil", got)
	}
}
