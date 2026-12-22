package schemas

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// diagnosticLog keeps whole diagnostics, for tests that read their messages and details.
type diagnosticLog struct {
	mu   sync.Mutex
	list []featurevisor.FeaturevisorDiagnostic
}

func (l *diagnosticLog) add(diagnostic featurevisor.FeaturevisorDiagnostic) {
	l.mu.Lock()
	l.list = append(l.list, diagnostic)
	l.mu.Unlock()
}

func (l *diagnosticLog) of(code string) []featurevisor.FeaturevisorDiagnostic {
	l.mu.Lock()
	defer l.mu.Unlock()
	found := []featurevisor.FeaturevisorDiagnostic{}
	for _, diagnostic := range l.list {
		if diagnostic.Code == code {
			found = append(found, diagnostic)
		}
	}
	return found
}

func loggedInstance(t *testing.T, log *diagnosticLog, schemas string) *featurevisor.Featurevisor {
	t.Helper()
	level := featurevisor.LogLevelWarn
	return featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
		Datafile: testDatafile("1", schemas), LogLevel: &level, OnDiagnostic: log.add,
	})
}

func TestAWalkStopsOnlyAtASchemaThatComesBackToItself(t *testing.T) {
	s := New(testInstanceOf(t, nil, `{
	  "pick": {"hash": "p", "type": "string", "enum": ["a", "b"]},
	  "either": {"hash": "e", "type": "object", "properties": {
	    "first": {"oneOf": [{"schema": "pick"}, {"type": "string", "const": "c"}]},
	    "second": {"oneOf": [{"schema": "pick"}, {"type": "string", "const": "d"}]}
	  }},
	  "node": {"hash": "n", "type": "object", "required": ["name"], "properties": {
	    "name": {"type": "string", "minLength": 2},
	    "child": {"schema": "node"}
	  }},
	  "tree": {"hash": "t", "type": "array", "items": {"schema": "tree"}},
	  "lists": {"hash": "l", "type": "object", "properties": {"rows": {"type": "array", "items": {"schema": "tree"}}}}
	}`))
	// Two oneOf branches naming one schema both count.
	options := s.Get("either").FieldOptions()
	values := func(list []Option) []any {
		found := []any{}
		for _, option := range list {
			found = append(found, option.Value)
		}
		return found
	}
	if !reflect.DeepEqual(values(options["first"]), []any{"a", "b", "c"}) || !reflect.DeepEqual(values(options["second"]), []any{"a", "b", "d"}) {
		t.Fatalf("options %v", options)
	}
	// A schema that comes back to itself stops, after the fields it has.
	constraints := s.Get("node").FieldConstraints()
	if len(constraints) != 2 || constraints["name"].MinLength == nil || !constraints["name"].Required {
		t.Fatalf("constraints %v", constraints)
	}
	// A list of such lists has a kind, in a handle, a field's and a view's.
	if s.Get("tree").RenderAs() != RenderAsList || s.Get("lists").Field("rows").RenderAs() != RenderAsList || s.Get("tree").WithInput([]any{}).RenderAs() != RenderAsList {
		t.Fatal("kind of a list of lists")
	}
	if s.Get("lists").WithInput(map[string]any{"rows": []any{}}).Field("rows").RenderAs() != RenderAsList {
		t.Fatal("kind of a list of lists in a view")
	}
}

func TestAFieldValidatedWithoutAValueIsAbsent(t *testing.T) {
	log := &diagnosticLog{}
	s := New(loggedInstance(t, log, `{
	  "form": {"hash": "f", "type": "object",
	    "properties": {"name": {"type": "string", "annotations": {"title": "Name"}, "messages": {"required": "{title} is needed"}}, "nick": {"type": "string"}},
	    "required": ["name", "extra"]},
	  "bare": {"hash": "b", "required": ["x"]}
	}`))
	form := s.Get("form")
	result := form.Field("name").Validate(nil)
	if len(result.Issues) != 1 || result.Issues[0].Code != CodeRequired || result.Issues[0].Message != "Name is needed" ||
		!reflect.DeepEqual(result.Issues[0].Params, map[string]any{"key": "name", "title": "Name"}) || len(result.Issues[0].Path) != 0 {
		t.Fatalf("required %v", result.Issues)
	}
	if !form.Field("nick").Validate(nil).Valid() {
		t.Fatal("an optional field passes without a value")
	}
	// A key required lists is required even when properties does not list it.
	if got := form.Field("extra"); got.Validate(nil).Issues[0].Code != CodeSchemaNotFound {
		t.Fatalf("a field the schema lacks")
	}
	if issues := s.Get("bare").Field("x").Validate(nil).Issues; len(issues) != 0 {
		// bare has no properties, so there is no field x to describe.
		if issues[0].Code != CodeSchemaNotFound {
			t.Fatalf("bare %v", issues)
		}
	}
	// The whole schema validated with nothing is a value, not an absent field.
	if form.Validate(nil).Valid() {
		t.Fatal("nil is not an object")
	}
	// A field the schema lacks is not a schema the datafile lacks.
	if len(log.of("schema_not_found")) != 0 {
		t.Fatalf("diagnostics %v", log.list)
	}
	issue := s.Get("nope").Field("x").Validate("v").Issues[0]
	if issue.Code != CodeSchemaNotFound || len(log.of("schema_not_found")) != 1 {
		t.Fatalf("missing schema %v", log.list)
	}
}

func TestTheTranslatorRunsLastAndSeesTheMutation(t *testing.T) {
	var seen []string
	level := featurevisor.LogLevelError
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{LogLevel: &level, Datafile: testDatafile("1", `{
	  "subject": {"hash": "s", "type": "object", "properties": {"accountType": {"type": "string"}, "taxId": {"type": "string"}},
	    "required": ["accountType"],
	    "mutations": [{"key": "business", "conditions": [{"input": "accountType", "operator": "equals", "value": "business"}],
	      "operations": [{"op": "appendUnique", "path": ["required"], "value": "taxId"}]}]}}`)})
	s := New(f, Options{Translate: func(issue Issue, info *MessageInfo) string {
		seen = append(seen, string(issue.Code)+":"+issue.Mutation)
		return "translated " + issue.Message
	}})
	result := s.Validate("subject", map[string]any{"accountType": "business"})
	if !reflect.DeepEqual(seen, []string{"required:business"}) || result.Issues[0].Mutation != "business" || result.Issues[0].Message[:11] != "translated " {
		t.Fatalf("translator saw %v, issues %v", seen, result.Issues)
	}
}

func TestAUnknownTypeFailsEveryValue(t *testing.T) {
	s := New(testInstanceOf(t, nil, `{"nothing": {"hash": "n", "type": "null"}, "odd": {"hash": "o", "type": 5}}`))
	for _, key := range []string{"nothing", "odd"} {
		for _, value := range []any{nil, "x", 1.0, map[string]any{}} {
			if result := s.Validate(key, value); len(result.Issues) != 1 || result.Issues[0].Code != CodeType {
				t.Fatalf("%s %v: %v", key, value, result.Issues)
			}
		}
	}
}

func TestAChecksFailureIsToldOncePerSchemaCheckAndDatafile(t *testing.T) {
	log := &diagnosticLog{}
	f := loggedInstance(t, log, testSchemas)
	panics := Refinement{Key: "boom", Path: "city", Check: func(context.Context, any, CheckInfo) (bool, error) { panic("down") }}
	fails := Refinement{Key: "err", Path: "username", Check: func(context.Context, any, CheckInfo) (bool, error) { return false, errors.New("nope") }}
	source := OptionSource{Key: "cities", Path: "country", Lookup: func(context.Context, any, CheckInfo) (any, error) { return nil, errors.New("offline") }}
	signUp := New(f).Get("signUp", HandleOptions{Refine: []Refinement{panics, fails}, OptionSources: []OptionSource{source}})
	value := map[string]any{"username": "ada", "password": "long enough", "city": "x", "country": "nl"}
	for round := 0; round < 2; round++ {
		result := signUp.Validate(value)
		if !reflect.DeepEqual(codes(result), []Code{CodeRefineError, CodeRefineError, CodeRefineError}) {
			t.Fatalf("issues %v", result.Issues)
		}
	}
	found := log.of("schema_check_error")
	if len(found) != 3 {
		t.Fatalf("diagnostics %v", found)
	}
	byCheck := map[string]featurevisor.FeaturevisorDiagnostic{}
	for _, diagnostic := range found {
		byCheck[diagnostic.Details["check"].(string)] = diagnostic
	}
	boom := byCheck["boom"]
	if boom.Level != featurevisor.LogLevelError || boom.Message != `Check "boom" of schema "signUp" threw or rejected, so the value it checks fails closed.` ||
		!reflect.DeepEqual(boom.Details, map[string]interface{}{"schemaKey": "signUp", "check": "boom", "path": "city"}) || boom.OriginalError == nil {
		t.Fatalf("boom %+v", boom)
	}
	// A new datafile revision tells again.
	f.SetDatafile(testDatafile("2", testSchemas))
	signUp.Validate(value)
	if len(log.of("schema_check_error")) != 6 {
		t.Fatalf("after a new datafile %d", len(log.of("schema_check_error")))
	}
	// A validation that was cancelled tells nothing.
	f.SetDatafile(testDatafile("3", testSchemas))
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := New(f).Get("signUp", HandleOptions{Refine: []Refinement{{Key: "slow", Path: "username", Check: func(ctx context.Context, _ any, _ CheckInfo) (bool, error) {
		cancel()
		<-ctx.Done()
		return false, ctx.Err()
	}}}})
	if _, err := cancelled.ValidateContext(ctx, value); err == nil || len(log.of("schema_check_error")) != 6 {
		t.Fatalf("cancelled %v %d", err, len(log.of("schema_check_error")))
	}
}

func TestEveryDedupedDiagnosticIsToldAgainForANewDatafile(t *testing.T) {
	log := &diagnosticLog{}
	schemas := `{"loop": {"hash": "l", "schema": "loop"}, "bad": {"hash": "b", "type": "string", "pattern": "(?<name>x)\\1"}}`
	f := loggedInstance(t, log, schemas)
	s := New(f)
	for revision := 1; revision <= 2; revision++ {
		for round := 0; round < 2; round++ {
			s.Validate("loop", "x")
			s.Validate("bad", "x")
			s.Validate("nothing", "x")
		}
		f.SetDatafile(testDatafile("9"+string(rune('0'+revision)), schemas))
	}
	for _, code := range []string{"schema_reference_depth", "schema_pattern_unsupported", "schema_not_found"} {
		if len(log.of(code)) != 2 {
			t.Fatalf("%s told %d times", code, len(log.of(code)))
		}
	}
	depth := log.of("schema_reference_depth")[0]
	if depth.Message != `Schema "loop" fails the value closed, since its references nest more than 128 deep in the value, or come back to it at the same value.` {
		t.Fatalf("message %q", depth.Message)
	}
}

func TestNoHandleIsKeptForAKeyTheDatafileLacks(t *testing.T) {
	s := New(testInstance(t, nil))
	if s.Get("nothing") == s.Get("nothing") {
		t.Fatal("a handle for a missing key was kept")
	}
	if len(s.handles) != 0 {
		t.Fatalf("handles %v", s.handles)
	}
	if s.Get("signUp") != s.Get("signUp") {
		t.Fatal("a handle for a key it has is the same")
	}
}

func TestThePatternCacheIsBoundedAndHoldsFailures(t *testing.T) {
	patternCacheMu.Lock()
	patternCache = map[string]*regexp.Regexp{}
	patternCacheMu.Unlock()
	for index := 0; index < patternCacheLimit+500; index++ {
		compilePattern("^a" + string(rune('A'+index%26)) + "{" + strconv.Itoa(index) + "}$")
	}
	if compilePattern("(?<name>x)\\1") != nil {
		t.Fatal("a pattern RE2 cannot compile")
	}
	patternCacheMu.Lock()
	size := len(patternCache)
	patternCacheMu.Unlock()
	if size > patternCacheLimit {
		t.Fatalf("cache holds %d", size)
	}
}

func TestAViewFollowsTheInstancesContext(t *testing.T) {
	level := featurevisor.LogLevelError
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{LogLevel: &level, Datafile: testDatafile("1", `{
	  "subject": {"hash": "s", "type": "object", "properties": {"taxId": {"type": "string"}}, "required": [],
	    "mutations": [{"key": "pro", "conditions": [{"attribute": "plan", "operator": "equals", "value": "pro"}],
	      "operations": [{"op": "appendUnique", "path": ["required"], "value": "taxId"}]}]}}`)})
	taxId := New(f).Get("subject").WithInput(map[string]any{}).Field("taxId")
	if taxId.Constraints().Required {
		t.Fatal("not required without the plan")
	}
	f.SetContext(featurevisor.Context{"plan": "pro"})
	if !taxId.Constraints().Required {
		t.Fatal("a view reads the context the instance has now")
	}
	f.SetContext(featurevisor.Context{"plan": "free"})
	if taxId.Constraints().Required {
		t.Fatal("and again when it changes back")
	}
}

func TestAnOptionSourceMayGiveSchemasOptions(t *testing.T) {
	source := OptionSource{Key: "cities", Path: "city",
		Search: func(context.Context, string, CheckInfo) ([]any, error) {
			return []any{Option{Value: "utrecht", Fields: map[string]any{"title": "Utrecht"}}, &Option{Value: "ede", Fields: map[string]any{"title": "Ede"}}}, nil
		},
		Lookup: func(_ context.Context, value any, _ CheckInfo) (any, error) {
			return Option{Value: value, Fields: map[string]any{"title": "Utrecht"}}, nil
		},
	}
	city := New(testInstance(t, nil)).Get("signUp", HandleOptions{OptionSources: []OptionSource{source}}).Field("city")
	suggestions, err := city.Search(context.Background(), "u")
	if err != nil || len(suggestions) != 2 || suggestions[0].Value != "utrecht" || suggestions[0].Title() != "Utrecht" || suggestions[1].Title() != "Ede" {
		t.Fatalf("search %v %v", suggestions, err)
	}
	if option, found, err := city.Lookup(context.Background(), "utrecht"); err != nil || !found || option.Value != "utrecht" || option.Title() != "Utrecht" || option.Fields["value"] != "utrecht" {
		t.Fatalf("lookup %v %v %v", option, found, err)
	}
}

func TestValidateContextWaitsForEveryCheckThenReturnsTheContextsError(t *testing.T) {
	var finished sync.WaitGroup
	finished.Add(1)
	started := make(chan struct{})
	signUp := New(testInstance(t, nil)).Get("signUp", HandleOptions{Refine: []Refinement{{Key: "late", Path: "username",
		Check: func(ctx context.Context, _ any, _ CheckInfo) (bool, error) {
			close(started)
			<-ctx.Done()
			finished.Done()
			return true, nil
		}}}})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := signUp.ValidateContext(ctx, valid)
	done := make(chan struct{})
	go func() { finished.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ValidateContext returned before its check finished")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestACancelledContextCallsNoCheck(t *testing.T) {
	var calls atomic.Int32
	signUp := New(testInstance(t, nil)).Get("signUp", HandleOptions{Refine: []Refinement{{Key: "late", Path: "username",
		Check: func(context.Context, any, CheckInfo) (bool, error) { calls.Add(1); return true, nil }}}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := signUp.ValidateContext(ctx, valid); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("err %v, calls %d", err, calls.Load())
	}
	// Rules that fail first leave no check to run, so the validation answers.
	if result, err := signUp.ValidateContext(ctx, map[string]any{}); err != nil || result.Valid() {
		t.Fatalf("%v %v", result.Issues, err)
	}
}
