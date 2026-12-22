package schemas

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

// ../conformance/schemas-datafile.json: a datafile the CLI built, with
// conditions as JSON text, against what the JavaScript package answers for it,
// messages and handle members included.

type builtExpectations struct {
	Kind          string          `json:"kind"`
	SchemaVersion int             `json:"schemaVersion"`
	Datafile      json.RawMessage `json:"datafile"`
	Cases         []struct {
		Schema  string               `json:"schema"`
		Value   any                  `json:"value"`
		Context featurevisor.Context `json:"context"`
		Issues  []map[string]any     `json:"issues"`
		// Flattened is what flattening the issues gives, as JSON.
		Flattened any `json:"flattened"`
	} `json:"cases"`
	Members map[string]map[string]any `json:"members"`
	Starts  []struct {
		Schema         string               `json:"schema"`
		Saved          any                  `json:"saved"`
		Context        featurevisor.Context `json:"context"`
		StartingValues any                  `json:"startingValues"`
	} `json:"starts"`
	Paths []struct {
		Schema string `json:"schema"`
		Field  string `json:"field"`
		Path   string `json:"path"`
		Name   string `json:"name"`
	} `json:"paths"`
	Forms []struct {
		Schema string      `json:"schema"`
		Body   string      `json:"body"`
		Data   [][2]string `json:"data"`
		Value  any         `json:"value"`
	} `json:"forms"`
	Merged []struct {
		Schema string `json:"schema"`
		Value  any    `json:"value"`
		Extra  []struct {
			Path    []any  `json:"path"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"extra"`
		Ordered   [][]any `json:"ordered"`
		Flattened any     `json:"flattened"`
	} `json:"merged"`
	FarIndexes []struct {
		Schema string `json:"schema"`
		Input  any    `json:"input"`
		Field  string `json:"field"`
		Value  any    `json:"value"`
		Issues []any  `json:"issues"`
	} `json:"farIndexes"`
	Translations []struct {
		Schema   string   `json:"schema"`
		Value    any      `json:"value"`
		Messages []string `json:"messages"`
	} `json:"translations"`
	Updates []struct {
		Datafile json.RawMessage `json:"datafile"`
		Schema   string          `json:"schema"`
		Value    any             `json:"value"`
		Issues   []any           `json:"issues"`
	} `json:"updates"`
	ViewFields []struct {
		Schema string `json:"schema"`
		Input  any    `json:"input"`
		Field  string `json:"field"`
		Value  any    `json:"value"`
		Issues []any  `json:"issues"`
	} `json:"viewFields"`
	FormsUnderMutations struct {
		Datafile json.RawMessage `json:"datafile"`
		Cases    []struct {
			Schema  string               `json:"schema"`
			Body    string               `json:"body"`
			Context featurevisor.Context `json:"context"`
			Value   any                  `json:"value"`
		} `json:"cases"`
	} `json:"formsUnderMutations"`
	OpenKeys struct {
		Datafile json.RawMessage `json:"datafile"`
		Cases    []struct {
			Schema string `json:"schema"`
			Field  string `json:"field"`
			Input  any    `json:"input"`
			Value  any    `json:"value"`
			Issues []any  `json:"issues"`
		} `json:"cases"`
	} `json:"openKeys"`
	ByValue struct {
		Datafile json.RawMessage `json:"datafile"`
		Forms    []struct {
			Schema string `json:"schema"`
			Body   string `json:"body"`
			Input  any    `json:"input"`
			Value  any    `json:"value"`
			Issues []any  `json:"issues"`
		} `json:"forms"`
		Fields []struct {
			Schema      string               `json:"schema"`
			Field       string               `json:"field"`
			Input       any                  `json:"input"`
			Context     featurevisor.Context `json:"context"`
			Value       any                  `json:"value"`
			Path        string               `json:"path"`
			RenderAs    any                  `json:"renderAs"`
			Constraints any                  `json:"constraints"`
			Annotations any                  `json:"annotations"`
			Reads       []string             `json:"reads"`
			Dependents  map[string][]string  `json:"dependents"`
			Progress    any                  `json:"progress"`
			Issues      []any                `json:"issues"`
		} `json:"fields"`
		Starts []struct {
			Schema         string `json:"schema"`
			Saved          any    `json:"saved"`
			StartingValues any    `json:"startingValues"`
		} `json:"starts"`
		Dependents []struct {
			Schema     string   `json:"schema"`
			Path       string   `json:"path"`
			Dependents []string `json:"dependents"`
		} `json:"dependents"`
	} `json:"byValue"`
	KeptRevision struct {
		Context featurevisor.Context `json:"context"`
		Schema  string               `json:"schema"`
		Value   any                  `json:"value"`
		Steps   []struct {
			Datafile       json.RawMessage `json:"datafile"`
			VersionChanged bool            `json:"versionChanged"`
			Constraints    any             `json:"constraints"`
			Issues         []any           `json:"issues"`
		} `json:"steps"`
	} `json:"keptRevision"`
	KeptRevisionMerged struct {
		Schema string          `json:"schema"`
		First  json.RawMessage `json:"first"`
		Merge  json.RawMessage `json:"merge"`
		Values []any           `json:"values"`
		Before mergedAnswers   `json:"before"`
		After  mergedAnswers   `json:"after"`
	} `json:"keptRevisionMerged"`
	Diagnostics struct {
		Context featurevisor.Context `json:"context"`
		First   json.RawMessage      `json:"first"`
		Second  json.RawMessage      `json:"second"`
		Cases   []struct {
			Schema  string           `json:"schema"`
			Value   any              `json:"value"`
			First   []map[string]any `json:"first"`
			Again   []map[string]any `json:"again"`
			Renewed []map[string]any `json:"renewed"`
			Issues  []map[string]any `json:"issues"`
		} `json:"cases"`
	} `json:"diagnostics"`
	Codes struct {
		Issues   []string `json:"issues"`
		RenderAs []string `json:"renderAs"`
	} `json:"codes"`
}

// mergedAnswers is what a handle says of a schema on one side of a merge.
type mergedAnswers struct {
	Constraints any `json:"constraints"`
	Results     []struct {
		Value  any   `json:"value"`
		Issues []any `json:"issues"`
	} `json:"results"`
}

func readBuiltExpectations(t *testing.T) builtExpectations {
	t.Helper()
	data, err := os.ReadFile("../conformance/schemas-datafile.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected builtExpectations
	if err := json.Unmarshal(data, &expected); err != nil {
		t.Fatal(err)
	}
	if expected.Kind != "featurevisor.schemas-datafile" || expected.SchemaVersion != 1 {
		t.Fatalf("unsupported fixture %s %d", expected.Kind, expected.SchemaVersion)
	}
	return expected
}

func builtInstance(t *testing.T, context featurevisor.Context) *featurevisor.Featurevisor {
	t.Helper()
	level := featurevisor.LogLevelFatal
	return featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: string(readBuiltExpectations(t).Datafile), Context: context, LogLevel: &level})
}

func TestBuiltDatafileValidatesAsJavaScriptDoes(t *testing.T) {
	for _, testCase := range readBuiltExpectations(t).Cases {
		s := New(builtInstance(t, testCase.Context))
		result := s.Validate(testCase.Schema, testCase.Value)
		actual := issueTexts(result.Issues)
		expected := objectTexts(testCase.Issues)
		if canonical(actual) != canonical(expected) {
			t.Fatalf("%s %v\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Value, actual, expected)
		}
	}
}

// issueTexts writes issues whole, sorted, as the fixture's are compared.
func issueTexts(issues []Issue) []string {
	texts := []string{}
	for _, issue := range issues {
		object := map[string]any{"message": issue.Message, "path": issue.Path, "code": string(issue.Code), "params": issue.Params, "schema": issue.Schema}
		if issue.Mutation != "" {
			object["mutation"] = issue.Mutation
		}
		texts = append(texts, canonical(object))
	}
	return sortedTexts(texts)
}

func objectTexts(objects []map[string]any) []string {
	texts := []string{}
	for _, object := range objects {
		texts = append(texts, canonical(object))
	}
	return sortedTexts(texts)
}

func TestBuiltDatafileReportsDiagnosticsAsJavaScriptDoes(t *testing.T) {
	expected := readBuiltExpectations(t).Diagnostics
	if len(expected.Cases) == 0 {
		t.Fatal("the fixture has no diagnostics")
	}
	for _, testCase := range expected.Cases {
		level := featurevisor.LogLevelDebug
		var mu sync.Mutex
		told := []map[string]any{}
		f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
			Datafile: string(expected.First), Context: expected.Context, LogLevel: &level,
			OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
				if strings.HasPrefix(diagnostic.Code, "schema_") {
					mu.Lock()
					defer mu.Unlock()
					told = append(told, map[string]any{"level": string(diagnostic.Level), "code": diagnostic.Code, "details": diagnostic.Details})
				}
			},
		})
		s := New(f)
		validate := func(step string, wanted []map[string]any) []Issue {
			mu.Lock()
			told = []map[string]any{}
			mu.Unlock()
			result := s.Validate(testCase.Schema, testCase.Value)
			mu.Lock()
			defer mu.Unlock()
			if actual, want := canonical(objectTexts(told)), canonical(objectTexts(wanted)); actual != want {
				t.Errorf("%s %s\nactual:   %s\nexpected: %s", testCase.Schema, step, actual, want)
			}
			return result.Issues
		}
		issues := validate("first", testCase.First)
		if actual, want := canonical(issueTexts(issues)), canonical(objectTexts(testCase.Issues)); actual != want {
			t.Errorf("%s issues\nactual:   %s\nexpected: %s", testCase.Schema, actual, want)
		}
		validate("again", testCase.Again)
		f.SetDatafile(string(expected.Second))
		validate("renewed", testCase.Renewed)
		f.Close()
	}
}

func constraintsMap(c FieldConstraints) map[string]any {
	object := map[string]any{}
	if c.Required {
		object["required"] = true
	}
	if c.MinLength != nil {
		object["minLength"] = *c.MinLength
	}
	if c.MaxLength != nil {
		object["maxLength"] = *c.MaxLength
	}
	if c.Min != nil {
		object["min"] = *c.Min
	}
	if c.Max != nil {
		object["max"] = *c.Max
	}
	if c.Step != nil {
		object["step"] = *c.Step
	}
	if c.Multiple {
		object["multiple"] = true
	}
	if c.MinItems != nil {
		object["minItems"] = *c.MinItems
	}
	if c.MaxItems != nil {
		object["maxItems"] = *c.MaxItems
	}
	return object
}

func optionsList(options []Option) []any {
	list := []any{}
	for _, option := range options {
		list = append(list, option.Fields)
	}
	return list
}

func TestBuiltDatafileDescribesFieldsAsJavaScriptDoes(t *testing.T) {
	members := readBuiltExpectations(t).Members
	s := New(builtInstance(t, nil))
	signUp := s.Get("signUp")
	business := signUp.WithInput(map[string]any{"accountType": "business"})
	bank := s.Get("payment").WithInput(map[string]any{"method": "bank", "amount": 5000, "cardToken": "a"})
	moving := s.Get("household").WithInput(map[string]any{"moving": true})
	membership := s.Get("membership").WithInput(map[string]any{
		"accountType": "personal", "companyName": "Acme", "nickname": "", "seats": nil, "password": "",
		"billing": map[string]any{"city": 5}, "guests": []any{map[string]any{"email": " "}},
	})
	memberBusiness := s.Get("membership").WithInput(map[string]any{
		"accountType": "business", "companyName": " Acme ", "nickname": "  ",
		"billing": map[string]any{"country": "nl"}, "guests": []any{map[string]any{"email": " "}},
	})
	booking := s.Get("booking")
	bookingStreet := booking.WithInput(map[string]any{"street": "Markt", "guests": []any{map[string]any{"idType": "passport"}, map[string]any{}}})
	order := s.Get("order")
	dutchOrder := order.WithInput(map[string]any{"country": "nl", "payment": "giftCard"}, ValidateOptions{Context: featurevisor.Context{"country": "nl", "depositLimit": 500}})
	handles := map[string]*Handle{
		"signUp": signUp, "accountType": signUp.Field("accountType"), "displayName": signUp.Field("displayName"),
		"taxId": signUp.Field("taxId"), "businessTaxId": business.Field("taxId"), "business": business,
		"newsletter": signUp.Field("newsletter"), "businessNewsletter": business.Field("newsletter"),
		"checkout": s.Get("checkout"), "register": s.Get("register"), "profile": s.Get("profile"),
		"delivery": s.Get("delivery"), "deliveryExpress": s.Get("delivery").WithInput(map[string]any{"country": "nl", "express": true}),
		"payment": s.Get("payment"), "paymentIban": s.Get("payment").Field("iban"), "paymentBank": bank, "paymentBankMethod": bank.Field("method"),
		"household": s.Get("household"), "householdHoliday": s.Get("household").Field("holiday"), "householdMoving": moving,
		"membership": membership, "membershipCompany": membership.Field("companyName"), "membershipBusiness": memberBusiness,
		"membershipBusinessCompany": memberBusiness.Field("companyName"), "membershipGuest": memberBusiness.Field("guests.0"),
		"booking": booking, "bookingCheckIn": booking.Field("checkIn"), "bookingStreet": bookingStreet,
		"bookingStreetCity": bookingStreet.Field("city"), "bookingStreetGuest": bookingStreet.Field("guests.0"),
		"subscription": s.Get("subscription"), "subscriptionReader": s.Get("subscription").Field("readers[]"),
		"subscriptionNotify": s.Get("subscription").Field("notify"),
		"order":              order, "dutchOrder": dutchOrder, "dutchOrderKind": dutchOrder.Field("documentKind"),
		"membershipBusinessBilling": memberBusiness.Field("billing").WithInput(map[string]any{"country": "nl", "city": 5}),
		"membershipBilling":         s.Get("membership").Field("billing").WithInput(map[string]any{"city": 5}),
		"orderInNl":                 New(builtInstance(t, featurevisor.Context{"country": "nl"})).Get("order"),
	}
	if len(handles) != len(members) {
		t.Fatalf("the fixture describes %d handles, and the test builds %d", len(members), len(handles))
	}
	for name, handle := range handles {
		wanted := members[name]
		if handle.Path() != wanted["path"] {
			t.Fatalf("%s path %q", name, handle.Path())
		}
		keys := []string{}
		for _, key := range wanted["fieldKeys"].([]any) {
			keys = append(keys, key.(string))
		}
		// Fields an order leaves out come in name order by code point, in every SDK.
		actualKeys := handle.fieldKeys()
		if canonical(actualKeys) != canonical(keys) {
			t.Fatalf("%s field keys %v, expected %v", name, actualKeys, keys)
		}
		renderAs := any(string(handle.RenderAs()))
		if handle.RenderAs() == "" {
			renderAs = nil
		}
		if canonical(renderAs) != canonical(wanted["renderAs"]) {
			t.Fatalf("%s renderAs %v, expected %v", name, renderAs, wanted["renderAs"])
		}
		if canonical(handle.Reads()) != canonical(wanted["reads"]) {
			t.Fatalf("%s reads %v, expected %v", name, handle.Reads(), wanted["reads"])
		}
		if canonical(handle.Annotations()) != canonical(wanted["annotations"]) {
			t.Fatalf("%s annotations %v, expected %v", name, handle.Annotations(), wanted["annotations"])
		}
		var constraints, options any
		if handle.RenderAs() == RenderAsObject {
			byField := map[string]any{}
			for field, value := range handle.FieldConstraints() {
				byField[field] = constraintsMap(value)
			}
			constraints = byField
			choices := map[string]any{}
			for field, list := range handle.FieldOptions() {
				choices[field] = optionsList(list)
			}
			options = choices
		} else {
			constraints = constraintsMap(handle.Constraints())
			options = optionsList(handle.Options())
		}
		if canonical(constraints) != canonical(wanted["constraints"]) {
			t.Fatalf("%s constraints %v, expected %v", name, canonical(constraints), canonical(wanted["constraints"]))
		}
		if canonical(options) != canonical(wanted["options"]) {
			t.Fatalf("%s options %v, expected %v", name, canonical(options), canonical(wanted["options"]))
		}
		var hash any
		if handle.Hash() != "" {
			hash = handle.Hash()
		}
		if canonical(hash) != canonical(wanted["hash"]) {
			t.Fatalf("%s hash %v, expected %v", name, hash, wanted["hash"])
		}
		dependents := map[string]any{}
		for _, read := range handle.Reads() {
			dependents[read] = sortedTexts(append([]string{}, handle.Dependents(read)...))
		}
		wantedDependents := map[string]any{}
		for read, list := range wanted["dependents"].(map[string]any) {
			texts := []string{}
			for _, item := range list.([]any) {
				texts = append(texts, item.(string))
			}
			wantedDependents[read] = sortedTexts(texts)
		}
		if canonical(dependents) != canonical(wantedDependents) {
			t.Fatalf("%s dependents %v, expected %v", name, canonical(dependents), canonical(wantedDependents))
		}
		progress := handle.Progress()
		if canonical(map[string]any{"required": progress.Required, "missing": progress.Missing}) != canonical(wanted["progress"]) {
			t.Fatalf("%s progress %v, expected %v", name, progress, wanted["progress"])
		}
		if handle.Excluded() != wanted["excluded"] {
			t.Fatalf("%s excluded %v, expected %v", name, handle.Excluded(), wanted["excluded"])
		}
		if canonical(handle.StartingValues(nil)) != canonical(wanted["startingValues"]) {
			t.Fatalf("%s starting values %v, expected %v", name, canonical(handle.StartingValues(nil)), canonical(wanted["startingValues"]))
		}
		if canonical(handle.Payload()) != canonical(wanted["payload"]) {
			t.Fatalf("%s payload %v, expected %v", name, canonical(handle.Payload()), canonical(wanted["payload"]))
		}
	}
}

func TestBuiltDatafileStartsFormsAsJavaScriptDoes(t *testing.T) {
	expected := readBuiltExpectations(t)
	for _, testCase := range expected.Starts {
		s := New(builtInstance(t, nil))
		var saved any
		var before string
		if testCase.Saved != nil {
			saved = testCase.Saved
			before = canonical(saved)
		}
		actual := s.Get(testCase.Schema).StartingValues(saved, ValidateOptions{Context: testCase.Context})
		if canonical(actual) != canonical(testCase.StartingValues) {
			t.Fatalf("%s %v starts with\nactual:   %v\nexpected: %v", testCase.Schema, before, canonical(actual), canonical(testCase.StartingValues))
		}
		if saved != nil && canonical(saved) != before {
			t.Fatalf("%s changed the saved value to %v", testCase.Schema, canonical(saved))
		}
	}
}

func TestBuiltDatafileReadsFormDataAsJavaScriptDoes(t *testing.T) {
	expected := readBuiltExpectations(t)
	for _, testCase := range expected.Forms {
		s := New(builtInstance(t, nil))
		data := url.Values{}
		for _, pair := range testCase.Data {
			data.Add(pair[0], pair[1])
		}
		actual := s.Get(testCase.Schema).FromFormData(data)
		if canonical(actual) != canonical(testCase.Value) {
			t.Fatalf("%s %v reads as\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Data, canonical(actual), canonical(testCase.Value))
		}
	}
}

func TestBuiltDatafileReadsFieldPathsAsJavaScriptDoes(t *testing.T) {
	expected := readBuiltExpectations(t)
	if len(expected.Paths) == 0 {
		t.Fatal("the fixture has no paths")
	}
	s := New(builtInstance(t, nil))
	for _, testCase := range expected.Paths {
		field := s.Get(testCase.Schema).Field(testCase.Field)
		if field.Path() != testCase.Path || field.Name() != testCase.Name {
			t.Fatalf("%s: path %q name %q, expected %q and %q", testCase.Field, field.Path(), field.Name(), testCase.Path, testCase.Name)
		}
	}
}
