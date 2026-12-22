package schemas

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const testSchemas = `{
  "signUp": {"hash": "s1", "type": "object",
    "properties": {
      "username": {"type": "string", "minLength": 3, "annotations": {"title": "Username"}},
      "password": {"type": "string", "minLength": 8},
      "confirm": {"type": "string"},
      "city": {"type": "string"},
      "country": {"type": "string", "enum": ["nl", "de"]},
      "code": {"type": "string", "pattern": "^[A-Z]{2}$"},
      "tags": {"type": "array", "items": {"type": "string"}}
    },
    "required": ["username", "password"]},
  "spaced": {"hash": "p1", "type": "string", "pattern": "^a\\sb$"},
  "braces": {"hash": "b1", "type": "string", "pattern": "^a{$"},
  "dots": {"hash": "d1", "type": "string", "pattern": "^a.b$"},
  "broken": {"hash": "x1", "type": "string", "pattern": "(?<name>x)\\1"}
}`

func testDatafile(revision string, schemas string) string {
	return `{"schemaVersion":"4","revision":"` + revision + `","segments":{},"features":{},"variables":{},"schemas":` + schemas + `}`
}

type recorder struct {
	mu    sync.Mutex
	codes []string
}

func (r *recorder) add(code string) {
	r.mu.Lock()
	r.codes = append(r.codes, code)
	r.mu.Unlock()
}

func (r *recorder) count(code string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, existing := range r.codes {
		if existing == code {
			count++
		}
	}
	return count
}

func testInstance(t *testing.T, diagnostics *recorder) *featurevisor.Featurevisor {
	t.Helper()
	return testInstanceOf(t, diagnostics, testSchemas)
}

func testInstanceOf(t *testing.T, diagnostics *recorder, schemas string) *featurevisor.Featurevisor {
	t.Helper()
	level := featurevisor.LogLevelWarn
	return featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
		Datafile: testDatafile("1", schemas),
		LogLevel: &level,
		OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
			if diagnostics != nil {
				diagnostics.add(diagnostic.Code)
			}
		},
	})
}

var valid = map[string]any{"username": "ada", "password": "long enough", "confirm": "long enough"}

type request struct {
	Username string `json:"username"`
	Password string `json:"password"`
	City     string `json:"city,omitempty"`
}

func codes(result Result) []Code {
	list := []Code{}
	for _, issue := range result.Issues {
		list = append(list, issue.Code)
	}
	return list
}

func TestContextAModuleAddsReachesMutationsIssueEntriesAndViewsAsItReachesFlags(t *testing.T) {
	schemas := `{"signUp":{"hash":"s1","type":"object","properties":{"taxId":{"type":"string"},"name":{"type":"string"}},"required":[],` +
		`"mutations":[{"key":"dutch","conditions":[{"attribute":"country","operator":"equals","value":"nl"}],"operations":[{"op":"appendUnique","path":["required"],"value":"taxId"}]}],` +
		`"issues":[{"key":"noAda","conditions":["dutch",{"input":"name","operator":"equals","value":"Ada"}],"path":"name","message":"Pick another name"}]}}`
	datafile := `{"schemaVersion":"4","revision":"1","features":{},"variables":{},` +
		`"segments":{"dutch":{"conditions":[{"attribute":"country","operator":"equals","value":"nl"}]}},"schemas":` + schemas + `}`
	seen := []string{}
	var mu sync.Mutex
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: datafile, LogLevel: &level})
	f.AddModule(&featurevisor.FeaturevisorModule{Name: "geo", BeforeEvaluation: func(options featurevisor.EvaluateOptions) featurevisor.EvaluateOptions {
		mu.Lock()
		seen = append(seen, string(options.Type)+" "+options.Key)
		mu.Unlock()
		context := featurevisor.Context{}
		for key, value := range options.Context {
			context[key] = value
		}
		context["country"] = "nl"
		options.Context = context
		return options
	}})
	s := New(f)
	at := func(result Result) []string {
		found := []string{}
		for _, issue := range result.Issues {
			parts := []string{}
			for _, part := range issue.Path {
				parts = append(parts, partText(part))
			}
			found = append(found, string(issue.Code)+" "+strings.Join(parts, "."))
		}
		return found
	}

	// The entry about the name reads no field, so a missing VAT number does not hold it back.
	if got := at(s.Validate("signUp", map[string]any{"name": "Ada"})); !reflect.DeepEqual(got, []string{"required taxId", "refine name"}) {
		t.Fatalf("mutation %v", got)
	}
	if got := at(s.Validate("signUp", map[string]any{"name": "Ada", "taxId": "x"})); !reflect.DeepEqual(got, []string{"refine name"}) {
		t.Fatalf("issue entry %v", got)
	}
	if !s.Get("signUp").WithInput(map[string]any{}).Field("taxId").Constraints().Required {
		t.Fatal("view")
	}
	// One evaluation per validation and per view, each the schema's own.
	if len(seen) == 0 {
		t.Fatal("no evaluation")
	}
	for _, evaluation := range seen {
		if evaluation != "schema signUp" {
			t.Fatalf("evaluation %q", evaluation)
		}
	}
}

func TestValidatesMapsStructsAndJSON(t *testing.T) {
	s := New(testInstance(t, nil))
	if !s.Validate("signUp", valid).Valid() {
		t.Fatal("valid map")
	}
	result := s.Validate("signUp", request{Username: "ad", Password: "short"})
	if !reflect.DeepEqual(codes(result), []Code{CodeMinLength, CodeMinLength}) {
		t.Fatalf("struct issues %v", result.Issues)
	}
	// omitempty leaves a field out, so it counts as absent.
	if !s.IsValid("signUp", request{Username: "ada", Password: "long enough"}) {
		t.Fatal("struct without city")
	}
	if !s.IsValid("signUp", json.RawMessage(`{"username":"ada","password":"long enough","tags":["a"]}`)) {
		t.Fatal("raw JSON")
	}
	if received := s.Validate("signUp", map[string]any{"username": 5, "password": "long enough"}).Issues[0].Params["received"]; received != "number" {
		t.Fatalf("an int is a number, got %v", received)
	}
}

func TestParseReturnsAErrorThatFlattens(t *testing.T) {
	s := New(testInstance(t, nil))
	value, err := s.Parse("signUp", valid)
	if err != nil || !reflect.DeepEqual(value, valid) {
		t.Fatalf("parse %v %v", value, err)
	}
	_, err = s.Parse("signUp", map[string]any{"password": "x"})
	var failure *Error
	if !errors.As(err, &failure) || failure.Schema != "signUp" {
		t.Fatalf("parse error %v", err)
	}
	if err.Error() != `signUp: 2 issues. Username is required.` {
		t.Fatalf("message %q", err.Error())
	}
	if messages := failure.Flattened().FieldErrors["username"]; !reflect.DeepEqual(messages, []string{`Username is required.`}) {
		t.Fatalf("flattened %v", messages)
	}
}

func TestWordsIssuesFromTheFormTheApplicationAndTheTranslator(t *testing.T) {
	s := New(testInstance(t, nil), Options{Messages: map[Code]Message{
		CodeRequired: Template("{title} is needed"),
		CodeMinLength: MessageFunc(func(params map[string]any, info *MessageInfo) string {
			return "At least " + formatParam(params["minLength"])
		}),
	}})
	messages := func(result Result) []string {
		list := []string{}
		for _, issue := range result.Issues {
			list = append(list, issue.Message)
		}
		sort.Strings(list)
		return list
	}
	short := map[string]any{"password": "x"}
	if got := messages(s.Validate("signUp", short)); !reflect.DeepEqual(got, []string{"At least 8", "Username is needed"}) {
		t.Fatalf("app messages %v", got)
	}
	form := s.Get("signUp", HandleOptions{Messages: map[string]any{"password": map[Code]Message{CodeMinLength: Template("Use {minLength} characters or more")}}})
	if got := messages(form.Validate(short)); !reflect.DeepEqual(got, []string{"Use 8 characters or more", "Username is needed"}) {
		t.Fatalf("form messages %v", got)
	}
	translated := New(testInstance(t, nil), Options{Translate: func(issue Issue, info *MessageInfo) string {
		if issue.Code == CodeRequired {
			return "Vereist"
		}
		return ""
	}})
	if got := translated.Validate("signUp", map[string]any{"password": "long enough"}).Issues[0].Message; got != "Vereist" {
		t.Fatalf("translated %q", got)
	}
}

func TestRefinementsRunAfterTheRulesWhereTheyFoundNothing(t *testing.T) {
	match := Refinement{Key: "passwordsMatch", Path: "confirm", Reads: []string{"password"}, Message: "Passwords must match",
		Check: func(ctx context.Context, value any, info CheckInfo) (bool, error) {
			return value == info.Read("password"), nil
		}}
	taken := Refinement{Key: "usernameFree", Path: "username",
		Check: func(ctx context.Context, value any, info CheckInfo) (bool, error) {
			time.Sleep(time.Millisecond)
			return value != "taken", nil
		}}
	broken := Refinement{Key: "broken", Path: "city",
		Check: func(ctx context.Context, value any, info CheckInfo) (bool, error) { return false, errors.New("down") }}
	signUp := New(testInstance(t, nil)).Get("signUp", HandleOptions{Refine: []Refinement{match, taken, broken}})
	if !signUp.Validate(valid).Valid() {
		t.Fatal("valid with checks")
	}
	result := signUp.Validate(map[string]any{"username": "taken", "password": "long enough", "confirm": "other", "city": "Utrecht"})
	if !reflect.DeepEqual(codes(result), []Code{CodeRefine, CodeRefine, CodeRefineError}) {
		t.Fatalf("checks %v", result.Issues)
	}
	if result.Issues[0].Message != "Passwords must match" || !reflect.DeepEqual(result.Issues[1].Params, map[string]any{"refine": "usernameFree", "title": "Username"}) {
		t.Fatalf("check issues %v", result.Issues)
	}
	if result.Issues[2].Message != `Value at "city" could not be checked.` {
		t.Fatalf("refine error %q", result.Issues[2].Message)
	}
	// A rule's issue at the field, or in a field a check reads, holds the check back.
	held := signUp.Validate(map[string]any{"username": "ab", "password": "short", "confirm": "other"})
	if !reflect.DeepEqual(codes(held), []Code{CodeMinLength, CodeMinLength}) {
		t.Fatalf("held back %v", held.Issues)
	}
	// A context that ends before the checks answer ends the validation.
	slow := New(testInstance(t, nil)).Get("signUp", HandleOptions{Refine: []Refinement{{Key: "slow", Path: "username",
		Check: func(ctx context.Context, value any, info CheckInfo) (bool, error) {
			<-ctx.Done()
			return false, ctx.Err()
		}}}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if _, err := slow.ValidateContext(ctx, valid); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline %v", err)
	}
}

func TestOptionSourcesLookUpValuesAndSuggestChoices(t *testing.T) {
	cities := map[string]string{"utrecht": "Utrecht", "rotterdam": "Rotterdam", "amsterdam": "Amsterdam"}
	source := OptionSource{Key: "cities", Path: "city",
		Search: func(ctx context.Context, query string, info CheckInfo) ([]any, error) {
			found := []any{}
			for value, title := range cities {
				if strings.HasPrefix(strings.ToLower(title), strings.ToLower(query)) {
					found = append(found, map[string]any{"value": value, "title": title})
				}
			}
			return found, nil
		},
		Lookup: func(ctx context.Context, value any, info CheckInfo) (any, error) {
			if title, found := cities[value.(string)]; found {
				return map[string]any{"title": title}, nil
			}
			return nil, nil
		},
	}
	signUp := New(testInstance(t, nil)).Get("signUp", HandleOptions{OptionSources: []OptionSource{source}})
	city := signUp.Field("city")
	if !city.CanSearch() || signUp.Field("username").CanSearch() {
		t.Fatal("which fields search")
	}
	suggestions, err := city.Search(context.Background(), "ut")
	if err != nil || len(suggestions) != 1 || suggestions[0].Value != "utrecht" || suggestions[0].Title() != "Utrecht" {
		t.Fatalf("search %v %v", suggestions, err)
	}
	if option, found, _ := city.Lookup(context.Background(), "rotterdam"); !found || option.Title() != "Rotterdam" {
		t.Fatalf("lookup %v", option)
	}
	if _, found, _ := city.Lookup(context.Background(), "amstelveen"); found {
		t.Fatal("amstelveen is no city")
	}
	// The schema's own choices come first.
	if option, found, _ := signUp.Field("country").Lookup(context.Background(), "nl"); !found || option.Value != "nl" {
		t.Fatalf("own choice %v", option)
	}
	result := signUp.Validate(map[string]any{"username": "ada", "password": "long enough", "city": "amstelveen"})
	if !reflect.DeepEqual(codes(result), []Code{CodeEnum}) || !reflect.DeepEqual(result.Issues[0].Params, map[string]any{"optionSource": "cities"}) {
		t.Fatalf("lookup issue %v", result.Issues)
	}
	if result.Issues[0].Message != `Value at "city" is not one of its choices.` {
		t.Fatalf("lookup message %q", result.Issues[0].Message)
	}
}

func TestPatternsMeanWhatTheyMeanInJavaScript(t *testing.T) {
	diagnostics := &recorder{}
	s := New(testInstance(t, diagnostics))
	code := func(text string) map[string]any {
		return map[string]any{"username": "ada", "password": "long enough", "code": text}
	}
	// A dollar sign is the end of the value, never a final line break.
	if !s.IsValid("signUp", code("DE")) || s.IsValid("signUp", code("DE\n")) {
		t.Fatal("anchors")
	}
	// A whitespace class takes JavaScript's whitespace, such as a no break space and the BOM.
	if !s.IsValid("spaced", "a\u00a0b") || !s.IsValid("spaced", "a\ufeffb") || !s.IsValid("spaced", "a\vb") {
		t.Fatal("whitespace")
	}
	// A brace that starts no quantifier does not compile with the u flag, so it fails every value, as in JavaScript.
	if s.IsValid("braces", "a{") {
		t.Fatal("brace")
	}
	// The u flag reads code points, so a dot takes an emoji whole.
	if !s.IsValid("dots", "a\U0001F600b") {
		t.Fatal("emoji")
	}
	// A dot takes U+0085 and refuses a carriage return, as JavaScript's does.
	if !s.IsValid("dots", "a\u0085b") || s.IsValid("dots", "a\rb") || s.IsValid("dots", "a\u2028b") {
		t.Fatal("dot")
	}
	// A pattern RE2 cannot compile fails every value, and says so once.
	if !reflect.DeepEqual(codes(s.Validate("broken", "xx")), []Code{CodePattern}) {
		t.Fatal("broken pattern")
	}
	s.Validate("broken", "y")
	if diagnostics.count("schema_pattern_unsupported") != 2 {
		t.Fatalf("diagnostics %v", diagnostics.codes)
	}
}

func TestAMissingSchemaOrFieldIsAnIssueReportedOnce(t *testing.T) {
	diagnostics := &recorder{}
	s := New(testInstance(t, diagnostics))
	missing := s.Validate("nothing", map[string]any{})
	if !reflect.DeepEqual(codes(missing), []Code{CodeSchemaNotFound}) || missing.Issues[0].Message != `Schema "nothing" was not found.` {
		t.Fatalf("missing %v", missing.Issues)
	}
	s.Validate("nothing", map[string]any{})
	if diagnostics.count("schema_not_found") != 1 {
		t.Fatalf("diagnostics %v", diagnostics.codes)
	}
	params := s.Get("signUp").Field("address.city").Validate("x").Issues[0].Params
	if !reflect.DeepEqual(params, map[string]any{"schema": "signUp", "field": "address.city"}) {
		t.Fatalf("field params %v", params)
	}
	if !reflect.DeepEqual(s.Keys(), []string{"braces", "broken", "dots", "signUp", "spaced"}) || !s.Has("signUp") || s.Has("nothing") {
		t.Fatalf("keys %v", s.Keys())
	}
}

func TestHandlesReadTheCurrentDatafileAndTellWhenTheirSchemaChanges(t *testing.T) {
	f := testInstance(t, nil)
	s := New(f)
	signUp := s.Get("signUp")
	if signUp != s.Get("signUp") || signUp.Field("username") != signUp.Field("username") {
		t.Fatal("handles are kept")
	}
	changes := 0
	stop := signUp.Subscribe(func() { changes++ })
	if *signUp.Field("username").Constraints().MinLength != 3 {
		t.Fatal("constraints")
	}
	// A datafile that leaves the schema alone changes nothing.
	f.SetDatafile(testDatafile("2", "{}"))
	if changes != 0 {
		t.Fatalf("changes %d", changes)
	}
	f.SetDatafile(testDatafile("3", `{"signUp":{"hash":"s2","type":"object","properties":{"username":{"type":"string","minLength":5}}}}`))
	if changes != 1 || *signUp.Field("username").Constraints().MinLength != 5 {
		t.Fatalf("changes %d", changes)
	}
	if !reflect.DeepEqual(codes(signUp.Validate(map[string]any{"username": "ada"})), []Code{CodeMinLength}) {
		t.Fatal("new rules")
	}
	stop()
	f.SetDatafile(testDatafile("4", `{"signUp":{"hash":"s3","type":"object"}}`))
	if changes != 1 {
		t.Fatalf("changes after stopping %d", changes)
	}
}

func TestASchemaThatReferencesItselfFollowsTheValueAndFailsALoopClosed(t *testing.T) {
	diagnostics := &recorder{}
	s := New(testInstanceOf(t, diagnostics, `{
		"list": {"hash": "l1", "type": "array", "items": {"oneOf": [{"schema": "list"}, {"type": "string"}]}},
		"tree": {"hash": "t1", "oneOf": [{"schema": "tree"}, {"type": "string"}]}}`))
	if !s.IsValid("list", []any{"a", []any{"b", []any{"c"}}}) {
		t.Fatal("nested lists of strings are a list")
	}
	if got := codes(s.Validate("list", []any{1})); !reflect.DeepEqual(got, []Code{CodeOneOf}) {
		t.Fatalf("list codes %v", got)
	}
	// Lint refuses a branch that leads back to its own schema at the same value, and it fails closed at once.
	if got := codes(s.Validate("tree", "a")); !reflect.DeepEqual(got, []Code{CodeOneOf}) {
		t.Fatalf("tree codes %v", got)
	}
	if got := codes(s.Validate("tree", 1)); !reflect.DeepEqual(got, []Code{CodeOneOf}) {
		t.Fatalf("tree codes %v", got)
	}
	if diagnostics.count("schema_reference_depth") != 1 {
		t.Fatalf("diagnostics %v", diagnostics.codes)
	}
}

func TestInstancesShareAFeaturevisorInstanceAndCloseCleanly(t *testing.T) {
	diagnostics := &recorder{}
	f := testInstance(t, diagnostics)
	first, second := New(f), New(f)
	if !first.IsValid("signUp", valid) || !second.IsValid("signUp", valid) {
		t.Fatal("both validate")
	}
	first.Close()
	if !second.IsValid("signUp", valid) {
		t.Fatal("second after first closes")
	}
	third := New(f)
	if !third.IsValid("signUp", valid) {
		t.Fatal("third")
	}
	third.Close()
	if diagnostics.count("duplicate_module") != 0 {
		t.Fatalf("diagnostics %v", diagnostics.codes)
	}
}

func TestValidatesFromManyGoroutinesAtOnce(t *testing.T) {
	signUp := New(testInstance(t, nil)).Get("signUp")
	var group sync.WaitGroup
	failures := make(chan int, 400)
	for index := 0; index < 400; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			if index%2 == 0 && !signUp.IsValid(valid) {
				failures <- index
			}
			if index%2 == 1 && signUp.IsValid(map[string]any{"username": "a", "password": "b"}) {
				failures <- index
			}
		}(index)
	}
	group.Wait()
	close(failures)
	for index := range failures {
		t.Fatalf("validation %d", index)
	}
}

func TestAnApplicationMessageThatIsNotThereIsPassedOverAsAFormsIs(t *testing.T) {
	var nothing MessageFunc
	s := New(testInstance(t, nil), Options{Messages: map[Code]Message{CodeRequired: nothing, CodeMinLength: nil}})
	result := s.Validate("signUp", map[string]any{"password": "x"})
	got := []string{}
	for _, issue := range result.Issues {
		got = append(got, issue.Message)
	}
	sort.Strings(got)
	want := []string{`Username is required.`, `Value at "password" must be at least 8 characters long (got 1).`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("messages %v", got)
	}
	form := s.Get("signUp", HandleOptions{Messages: map[string]any{"": map[Code]Message{CodeRequired: nothing}}})
	if issues := form.Validate(map[string]any{"password": "long enough"}).Issues; len(issues) != 1 || issues[0].Message != `Username is required.` {
		t.Fatalf("form %v", issues)
	}
}

func TestAKeyThatStartsWithADigitButIsNotAnIndexGivesTheHandleAtGives(t *testing.T) {
	f := testInstanceOf(t, nil, `{"account":{"hash":"a1","type":"object","properties":{"2fa":{"type":"boolean"},"2":{"type":"string"},"name":{"type":"string"}}}}`)
	account := New(f).Get("account")
	if account.child("2fa") != account.Field("2fa") || account.child("name") != account.Field("name") {
		t.Fatal("a key that reads as itself is the handle Field gives")
	}
	if account.child("2") == account.Field("2") {
		t.Fatal("an index is not a key")
	}
	same := false
	for _, field := range account.Fields() {
		same = same || field == account.Field("2fa")
	}
	if !same {
		t.Fatal("Fields gives the handle Field gives")
	}
}

func TestFlatteningKeepsAFieldNamedLikeABuiltInMember(t *testing.T) {
	f := testInstanceOf(t, nil, `{"closed":{"hash":"c1","type":"object","properties":{"name":{"type":"string"}},"additionalProperties":false}}`)
	result := New(f).Validate("closed", map[string]any{"constructor": 1, "__proto__": 2, "toString": 3})
	flattened := result.Flattened()
	for _, field := range []string{"constructor", "__proto__", "toString"} {
		if len(flattened.FieldErrors[field]) != 1 {
			t.Fatalf("%s: %v", field, flattened.FieldErrors)
		}
	}
}

func TestACompiledNodeIsKeptForEveryHandleUntilTheDatafileChanges(t *testing.T) {
	schemas := `{"signUp":{"hash":"s1","type":"object","properties":{"name":{"type":"string"},"labels":{"type":"array"}},` +
		`"mutations":[{"key":"long","conditions":[{"input":"name","operator":"equals","value":"Ada"}],"operations":[{"op":"set","path":["properties","name","minLength"],"value":5}]}]}}`
	f := testInstanceOf(t, nil, schemas)
	s := New(f)
	compiled := func() int {
		s.store.mu.Lock()
		defer s.store.mu.Unlock()
		return len(s.store.compiled.current)
	}
	validate := func(name string) {
		view := s.Get("signUp").WithInput(map[string]any{"name": name})
		view.Field("name").Validate(name)
		view.Field("labels[]").Validate("x")
		view.Field("labels.0").Validate("x")
		view.Validate(map[string]any{"name": name})
	}
	validate("Ada")
	validate("Bob")
	settled := compiled()
	for round := 0; round < 5; round++ {
		validate("Ada")
		validate("Bob")
	}
	if compiled() != settled {
		t.Fatalf("views compiled again: %d then %d", settled, compiled())
	}
	if issues := s.Get("signUp").WithInput(map[string]any{"name": "Ada"}).Field("name").Validate("Ada").Issues; len(issues) != 1 || issues[0].Code != CodeMinLength {
		t.Fatalf("view %v", issues)
	}
	// A datafile that leaves the schemas section out keeps the entries, so nothing compiles again.
	before := compiled()
	if !f.SetDatafile(`{"schemaVersion":"4","revision":"2","segments":{},"features":{},"variables":{}}`) {
		t.Fatal("datafile")
	}
	validate("Ada")
	validate("Bob")
	// A node compiled as part of another is held by it, so it need not be asked for again.
	if compiled() > before {
		t.Fatalf("compiled again: %d then %d", before, compiled())
	}
	// What two datafiles leave unused is gone.
	f.SetDatafile(`{"schemaVersion":"4","revision":"3","segments":{},"features":{},"variables":{}}`)
	f.SetDatafile(`{"schemaVersion":"4","revision":"4","segments":{},"features":{},"variables":{}}`)
	if compiled() != 0 {
		t.Fatalf("an unused node stays: %d", compiled())
	}
}
