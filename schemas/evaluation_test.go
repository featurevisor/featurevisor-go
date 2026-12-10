package schemas

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// evaluationSchema reads an input with one mutation, and, cyclic, a feature in a
// dependency cycle with another.
func evaluationDatafile(cyclic bool) string {
	loops := ""
	if cyclic {
		loops = `, {"key": "loops", "conditions": [{"feature": "loop"}], "operations": [{"op": "set", "path": ["required"], "value": ["email", "country"]}]}`
	}
	return `{"schemaVersion": "4", "revision": "1", "segments": {},
		"features": {"loop": {"hash": "f1", "bucketBy": "userId", "traffic": [{"key": "self", "conditions": [{"feature": "loop"}], "percentage": 100000}]}},
		"variables": {},
		"schemas": {"signUp": {"hash": "s1", "type": "object",
			"properties": {"email": {"type": "string", "minLength": 3}, "country": {"type": "string"}, "state": {"type": "string"}},
			"required": ["email"],
			"messages": {"email": {"minLength": "At least {minLength} characters"}},
			"mutations": [{"key": "unitedStates", "conditions": [{"input": "country", "operator": "equals", "value": "US"}], "operations": [{"op": "set", "path": ["required"], "value": ["email", "state"]}]}` + loops + `]}}}`
}

func evaluationSetup(t *testing.T, cyclic bool, options Options, modules ...*featurevisor.FeaturevisorModule) (*Schemas, *recorder) {
	t.Helper()
	diagnostics := &recorder{}
	level := featurevisor.LogLevelError
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
		Datafile: evaluationDatafile(cyclic), Context: featurevisor.Context{"userId": "user-1"}, LogLevel: &level,
		OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) { diagnostics.add(diagnostic.Code) },
	})
	t.Cleanup(f.Close)
	for _, module := range modules {
		f.AddModule(module)
	}
	s := New(f, options)
	t.Cleanup(s.Close)
	return s, diagnostics
}

// schemaObserver records the schema evaluations it observes.
type schemaObserver struct {
	mu   sync.Mutex
	seen []featurevisor.Evaluation
}

func (o *schemaObserver) module() *featurevisor.FeaturevisorModule {
	return &featurevisor.FeaturevisorModule{Name: "audit", ObserveEvaluation: func(evaluation featurevisor.Evaluation, _ featurevisor.ObserveEvaluationOptions) {
		o.mu.Lock()
		o.seen = append(o.seen, evaluation)
		o.mu.Unlock()
	}}
}

func (o *schemaObserver) reasons() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	reasons := []string{}
	for _, evaluation := range o.seen {
		reasons = append(reasons, string(evaluation.Type)+" "+evaluation.Key+" "+string(evaluation.Reason))
	}
	return reasons
}

func TestModulesObserveValidationsWithTheirReasonAndDetailsNeverValuesOrMessages(t *testing.T) {
	observer := &schemaObserver{}
	s, _ := evaluationSetup(t, false, Options{}, observer.module())

	if result := s.Validate("signUp", map[string]any{"email": "ada@example.com"}); !result.Valid() {
		t.Fatalf("expected valid, got %v", result.Issues)
	}
	s.Validate("signUp", map[string]any{"email": "a", "country": "US"})
	s.Validate("missing", map[string]any{})

	expected := []featurevisor.Evaluation{
		{Type: EvaluationType, Key: "signUp", Reason: ReasonValid, Details: EvaluationDetails{Valid: true, Hash: "s1", Issues: []EvaluationIssue{}}},
		{Type: EvaluationType, Key: "signUp", Reason: ReasonInvalid, Details: EvaluationDetails{Valid: false, Hash: "s1", Issues: []EvaluationIssue{
			{Path: []any{"state"}, Code: CodeRequired, Mutation: "unitedStates"},
			{Path: []any{"email"}, Code: CodeMinLength},
		}}},
		{Type: EvaluationType, Key: "missing", Reason: ReasonSchemaNotFound, Details: EvaluationDetails{Valid: false, Issues: []EvaluationIssue{
			{Path: []any{}, Code: CodeSchemaNotFound},
		}}},
	}
	if !reflect.DeepEqual(observer.seen, expected) {
		t.Fatalf("observed\n%+v\nnot\n%+v", observer.seen, expected)
	}
	encoded, _ := json.Marshal(observer.seen)
	if strings.Contains(string(encoded), "ada@example.com") || strings.Contains(string(encoded), "At least") {
		t.Fatalf("an observation holds a value or a message: %s", encoded)
	}
}

// Every valid validation of a schema shares the answer compiled with it.
func TestValidValidationsShareOneAnswer(t *testing.T) {
	observer := &schemaObserver{}
	s, _ := evaluationSetup(t, false, Options{}, observer.module())

	s.Validate("signUp", map[string]any{"email": "ada@example.com"})
	s.Validate("signUp", map[string]any{"email": "grace@example.com"})

	first, second := observer.seen[0].Details.(EvaluationDetails), observer.seen[1].Details.(EvaluationDetails)
	if reflect.ValueOf(first.Issues).Pointer() != reflect.ValueOf(second.Issues).Pointer() || first.Hash != "s1" {
		t.Fatalf("expected one shared answer, got %+v and %+v", first, second)
	}
}

func TestDescribingAFieldIsAReadSoNothingIsObserved(t *testing.T) {
	observer := &schemaObserver{}
	s, _ := evaluationSetup(t, false, Options{}, observer.module())

	if !s.Get("signUp").WithInput(map[string]any{"country": "US"}).Field("state").Constraints().Required {
		t.Fatal("state is required in the United States")
	}

	if len(observer.reasons()) != 0 {
		t.Fatalf("observed %v", observer.reasons())
	}
}

func TestAValidationAnswersFromWhatAfterEvaluationReturns(t *testing.T) {
	turn := featurevisor.EvaluationReason("")
	s, _ := evaluationSetup(t, false, Options{}, &featurevisor.FeaturevisorModule{
		Name: "override",
		AfterEvaluation: func(evaluation featurevisor.Evaluation, _ featurevisor.EvaluateOptions) featurevisor.Evaluation {
			if evaluation.Type == EvaluationType && turn != "" {
				evaluation.Reason = turn
			}
			return evaluation
		},
	})

	turn = ReasonValid
	if result := s.Validate("signUp", map[string]any{"email": "a"}); !result.Valid() {
		t.Fatalf("valid drops the rules' issues, got %v", result.Issues)
	}

	turn = ReasonInvalid
	result := s.Validate("signUp", map[string]any{"email": "ada@example.com"})
	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError || len(result.Issues[0].Path) != 0 {
		t.Fatalf("invalid with no issue fails closed, got %v", result.Issues)
	}
}

// A module that replaces a validation's evaluation with a new one, copying its
// fields, keeps its reason text and details, so the value is valid or invalid as
// it was, and the new evaluation keeps its key for observers.
func TestAModuleThatCopiesAValidationWholeKeepsItsAnswer(t *testing.T) {
	observer := &schemaObserver{}
	s, diagnostics := evaluationSetup(t, false, Options{}, &featurevisor.FeaturevisorModule{
		Name: "copy",
		AfterEvaluation: func(evaluation featurevisor.Evaluation, _ featurevisor.EvaluateOptions) featurevisor.Evaluation {
			return featurevisor.Evaluation{Type: evaluation.Type, Reason: evaluation.Reason, Details: evaluation.Details}
		},
	}, observer.module())

	if result := s.Validate("signUp", map[string]any{"email": "ada@example.com"}); !result.Valid() {
		t.Fatalf("expected valid, got %v", result.Issues)
	}
	result := s.Validate("signUp", map[string]any{"email": "a"})
	if len(result.Issues) != 1 || result.Issues[0].Code != CodeMinLength {
		t.Fatalf("expected the rule's issue, got %v", result.Issues)
	}
	if reasons := observer.reasons(); !reflect.DeepEqual(reasons, []string{"schema signUp valid", "schema signUp invalid"}) {
		t.Fatalf("observed %v", reasons)
	}
	if diagnostics.count("evaluation_error") != 0 {
		t.Fatalf("expected no evaluation_error, got %d", diagnostics.count("evaluation_error"))
	}
}

func TestAMutationWhoseConditionFailsFailsTheValueClosedReportedOnce(t *testing.T) {
	observer := &schemaObserver{}
	checked := false
	s, diagnostics := evaluationSetup(t, true, Options{}, observer.module())
	handle := s.Get("signUp", HandleOptions{Refinements: []Refinement{{Key: "checked", Check: func(context.Context, any, CheckInfo) (bool, error) {
		checked = true
		return true, nil
	}}}})

	result := handle.Validate(map[string]any{"email": "ada@example.com"})

	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError || len(result.Issues[0].Path) != 0 {
		t.Fatalf("expected the value failed closed, got %v", result.Issues)
	}
	if diagnostics.count("evaluation_error") != 1 {
		t.Fatalf("expected one evaluation_error, got %d", diagnostics.count("evaluation_error"))
	}
	// A value failed closed runs no check in code.
	if checked {
		t.Fatal("a check ran on a value failed closed")
	}
	if reasons := observer.reasons(); !reflect.DeepEqual(reasons, []string{"schema signUp error"}) {
		t.Fatalf("observed %v", reasons)
	}
}

func TestTheIssueOfAValueFailedClosedIsWordedThroughTheTranslator(t *testing.T) {
	s, _ := evaluationSetup(t, true, Options{Translate: func(issue Issue, _ *MessageInfo) string {
		return "translated " + string(issue.Code)
	}})

	result := s.Validate("signUp", map[string]any{"email": "ada@example.com"})

	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError || result.Issues[0].Message != "translated refineError" {
		t.Fatalf("expected a translated refineError, got %v", result.Issues)
	}
}

// Once a condition failed the evaluation, nothing of the application's runs for
// issues the caller will not get, in a view too, where a mutation's condition is
// matched while the field is located.
func TestNothingTheCallerNeverGetsIsWordedOnceAConditionFailed(t *testing.T) {
	var mu sync.Mutex
	worded := []string{}
	messages := 0
	s, _ := evaluationSetup(t, true, Options{
		Translate: func(issue Issue, _ *MessageInfo) string {
			mu.Lock()
			worded = append(worded, string(issue.Code))
			mu.Unlock()
			if issue.Code != CodeRefineError {
				panic("translator broke")
			}
			return ""
		},
		// A message function chosen for an issue after the condition failed would run application code too.
		Messages: map[Code]Message{CodeType: MessageFunc(func(map[string]any, *MessageInfo) string {
			messages++
			return "too short"
		})},
	})

	result := s.Get("signUp").WithInput(map[string]any{"country": "NL"}).Field("email").Validate("a")
	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError {
		t.Fatalf("expected the value failed closed, got %v", result.Issues)
	}
	result = s.Validate("signUp", map[string]any{"email": 5})
	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError {
		t.Fatalf("expected the value failed closed, got %v", result.Issues)
	}

	if !reflect.DeepEqual(worded, []string{"refineError", "refineError"}) || messages != 0 {
		t.Fatalf("worded %v and %d messages", worded, messages)
	}
}

// A panic of the application's own code, such as a translator's, reaches the
// caller once modules have seen the evaluation fail.
func TestAnErrorOfTheApplicationsOwnReachesTheCaller(t *testing.T) {
	observer := &schemaObserver{}
	s, _ := evaluationSetup(t, false, Options{Translate: func(Issue, *MessageInfo) string {
		panic("translator broke")
	}}, observer.module())

	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		// required on email has no message of the schema's own, so the translator words it.
		s.Validate("signUp", map[string]any{})
		return nil
	}()

	if recovered != "translator broke" {
		t.Fatalf("expected the translator's panic, got %v", recovered)
	}
	if reasons := observer.reasons(); !reflect.DeepEqual(reasons, []string{"schema signUp error"}) {
		t.Fatalf("observed %v", reasons)
	}
}

// A field of a view from the schema's root with a check in code reads the issues
// the whole input has, which is a read, so the validation is observed once.
func TestAFieldInARootViewWithACheckIsObservedOnce(t *testing.T) {
	observer := &schemaObserver{}
	s, _ := evaluationSetup(t, false, Options{}, observer.module())
	handle := s.Get("signUp", HandleOptions{Refinements: []Refinement{{Key: "known", Path: "state", Reads: []string{"country"}, Check: func(context.Context, any, CheckInfo) (bool, error) {
		return true, nil
	}}}})

	result := handle.WithInput(map[string]any{"email": "ada@example.com", "country": "US"}).Field("state").Validate("CA")

	if !result.Valid() {
		t.Fatalf("expected valid, got %v", result.Issues)
	}
	if reasons := observer.reasons(); !reflect.DeepEqual(reasons, []string{"schema signUp valid"}) {
		t.Fatalf("observed %v", reasons)
	}
}

// A check in code that panics with nil fails the value closed as any panic does,
// even when GODEBUG has panicnil=1 and recover reports it as nothing.
func TestACheckThatPanicsWithNilFailsClosed(t *testing.T) {
	t.Setenv("GODEBUG", "panicnil=1")
	s, diagnostics := evaluationSetup(t, false, Options{})
	handle := s.Get("signUp", HandleOptions{Refinements: []Refinement{{Key: "broken", Path: "email", Check: func(context.Context, any, CheckInfo) (bool, error) {
		panic(nil)
	}}}})

	result := handle.Validate(map[string]any{"email": "ada@example.com"})

	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError || diagnostics.count("schema_check_error") != 1 {
		t.Fatalf("expected one refineError and one schema_check_error, got %v", result.Issues)
	}
}

// A panic of the application's own code reaches the caller as it was, and the
// evaluation's error keeps the stack it was raised on, which %+v prints.
func TestTheEvaluationKeepsTheStackOfTheApplicationsPanic(t *testing.T) {
	var failure error
	s, _ := evaluationSetup(t, false, Options{Translate: func(Issue, *MessageInfo) string {
		panic("translator broke")
	}}, &featurevisor.FeaturevisorModule{Name: "audit", ObserveEvaluation: func(evaluation featurevisor.Evaluation, _ featurevisor.ObserveEvaluationOptions) {
		failure = evaluation.Error
	}})

	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		s.Validate("signUp", map[string]any{})
		return nil
	}()

	if recovered != "translator broke" || failure == nil || failure.Error() != "translator broke" {
		t.Fatalf("expected the translator's panic and its error, got %v and %v", recovered, failure)
	}
	if stack := fmt.Sprintf("%+v", failure); !strings.Contains(stack, "TestTheEvaluationKeepsTheStackOfTheApplicationsPanic") {
		t.Fatalf("expected the stack the panic was raised on, got %s", stack)
	}
}

// A module whose AfterEvaluation panics on a validation fails the value closed,
// with one evaluation_error, and its panic never reaches the caller.
func TestAnAfterEvaluationThatPanicsFailsTheValueClosed(t *testing.T) {
	observer := &schemaObserver{}
	s, diagnostics := evaluationSetup(t, false, Options{}, &featurevisor.FeaturevisorModule{Name: "bad", AfterEvaluation: func(evaluation featurevisor.Evaluation, _ featurevisor.EvaluateOptions) featurevisor.Evaluation {
		if evaluation.Type == EvaluationType {
			panic("after broke")
		}
		return evaluation
	}}, observer.module())

	result := s.Validate("signUp", map[string]any{"email": "ada@example.com"})

	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError || diagnostics.count("evaluation_error") != 1 {
		t.Fatalf("expected one refineError and one evaluation_error, got %v", result.Issues)
	}
	if reasons := observer.reasons(); !reflect.DeepEqual(reasons, []string{"schema signUp error"}) {
		t.Fatalf("observed %v", reasons)
	}
}

// A field in a view whose schema's mutation reads a dependency cycle runs none of
// the application's code, no check, option source or message function, but the
// translator on the root refineError the caller gets.
func TestAFieldWhoseConditionFailsRunsNoApplicationCode(t *testing.T) {
	var calls atomic.Int64
	var mu sync.Mutex
	translated := []string{}
	s, _ := evaluationSetup(t, true, Options{
		Translate: func(issue Issue, _ *MessageInfo) string {
			mu.Lock()
			translated = append(translated, string(issue.Code))
			mu.Unlock()
			return ""
		},
		Messages: map[Code]Message{CodeMinLength: MessageFunc(func(map[string]any, *MessageInfo) string { calls.Add(1); return "x" })},
	})
	handle := s.Get("signUp", HandleOptions{
		Refinements:   []Refinement{{Key: "c", Path: "email", Check: func(context.Context, any, CheckInfo) (bool, error) { calls.Add(1); return true, nil }}},
		OptionSources: []OptionSource{{Key: "o", Path: "email", Lookup: func(context.Context, any, CheckInfo) (any, error) { calls.Add(1); return true, nil }}},
	})

	result := handle.WithInput(map[string]any{"country": "NL"}).Field("email").Validate("a")

	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRefineError || calls.Load() != 0 || !reflect.DeepEqual(translated, []string{"refineError"}) {
		t.Fatalf("application code ran after a condition failed: %v, %d calls, translated %v", result.Issues, calls.Load(), translated)
	}
}

// Validations, views and descriptions from many goroutines while the datafile
// changes and modules that observe come and go, for the race detector.
func TestValidationsAreSafeWhileTheDatafileAndModulesChange(t *testing.T) {
	observer := &schemaObserver{}
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: evaluationDatafile(false), Context: featurevisor.Context{"userId": "user-1"}, LogLevel: &level})
	defer f.Close()
	f.AddModule(observer.module())
	s := New(f, Options{Translate: func(Issue, *MessageInfo) string { return "t" }})
	defer s.Close()
	stop := make(chan struct{})
	var group sync.WaitGroup
	loop := func(work func(round int)) {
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
		loop(func(int) {
			s.Validate("signUp", map[string]any{"email": "ab", "country": "US"})
			s.Get("signUp").WithInput(map[string]any{"country": "US"}).Field("state").Validate("CA")
			s.Get("signUp").WithInput(map[string]any{"country": "US"}).Field("state").Constraints()
		})
	}
	loop(func(round int) {
		f.SetDatafile(evaluationDatafile(round%2 == 0), true)
		time.Sleep(time.Millisecond)
	})
	loop(func(round int) {
		remove := f.AddModule(&featurevisor.FeaturevisorModule{
			Name: fmt.Sprintf("m%d", round%2),
			AfterEvaluation: func(evaluation featurevisor.Evaluation, _ featurevisor.EvaluateOptions) featurevisor.Evaluation {
				return evaluation
			},
			ObserveEvaluation: func(featurevisor.Evaluation, featurevisor.ObserveEvaluationOptions) {},
		})
		if remove != nil {
			remove()
		}
	})
	time.Sleep(time.Second)
	close(stop)
	group.Wait()
	if len(observer.reasons()) == 0 {
		t.Fatal("nothing was observed")
	}
}
