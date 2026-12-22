package schemas

import (
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// jsonOf writes a value as JSON and reads it back, so shapes compare as JavaScript's JSON.stringify gives them.
func jsonOf(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestIssuesSerialiseAsJavaScriptDoes(t *testing.T) {
	expected := readBuiltExpectations(t)
	checked := 0
	for _, testCase := range expected.Cases {
		if len(testCase.Issues) == 0 {
			continue
		}
		s := New(builtInstance(t, testCase.Context))
		result := s.Validate(testCase.Schema, testCase.Value)
		actual := jsonOf(t, result.Issues).([]any)
		if len(actual) != len(testCase.Issues) {
			t.Fatalf("%s: %d issues, expected %d", testCase.Schema, len(actual), len(testCase.Issues))
		}
		for _, wanted := range testCase.Issues {
			found := false
			for _, got := range actual {
				if canonical(got) == canonical(wanted) {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s: no issue as %v in %v", testCase.Schema, canonical(wanted), canonical(actual))
			}
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no failing case")
	}
}

func TestFailingSignUpSerialisesAsJavaScriptDoes(t *testing.T) {
	s := New(builtInstance(t, nil))
	result := s.Validate("signUp", map[string]any{"accountType": "business", "displayName": "A"})
	flat := jsonOf(t, result.Flattened()).(map[string]any)
	fieldErrors := flat["fieldErrors"].(map[string]any)
	if canonical(flat["formErrors"]) != `[]` || canonical(fieldErrors["displayName"]) != `["Use at least 2 characters"]` || fieldErrors["taxId"] == nil {
		t.Fatalf("flattened %v", canonical(flat))
	}
	if _, found := flat["FormErrors"]; found {
		t.Fatal("Go names")
	}
	issue := jsonOf(t, Issue{Message: "m", Code: "c"}).(map[string]any)
	if canonical(issue) != canonical(map[string]any{"message": "m", "path": []any{}, "code": "c", "params": map[string]any{}, "schema": ""}) {
		t.Fatalf("a bare issue is %v", canonical(issue))
	}
	one, two, step := 2, 40, 0.5
	if got := canonical(jsonOf(t, FieldConstraints{Required: true, MinLength: &one, MaxLength: &two, Step: &step})); got != `{"maxLength":40,"minLength":2,"required":true,"step":0.5}` {
		t.Fatalf("constraints %s", got)
	}
	if got := canonical(jsonOf(t, FieldConstraints{})); got != `{}` {
		t.Fatalf("empty constraints %s", got)
	}
	if got := canonical(jsonOf(t, Progress{Required: []string{"a"}, Missing: []string{}})); got != `{"missing":[],"required":["a"]}` {
		t.Fatalf("progress %s", got)
	}
	options := s.Get("signUp").Field("accountType").Options()
	if got := canonical(jsonOf(t, options)); !strings.Contains(got, `"title":"Personal"`) || !strings.Contains(got, `"value":"personal"`) || strings.Contains(got, "Fields") {
		t.Fatalf("options %s", got)
	}
}

func TestFlattenIssuesTakesAnyList(t *testing.T) {
	s := New(builtInstance(t, nil))
	handle := s.Get("signUp")
	result := handle.Validate(map[string]any{"accountType": "personal"})
	merged := append([]Issue{{Path: []any{"email"}, Code: "unique", Message: "That email is registered"}, {Code: "x", Message: "Whole form"}}, result.Issues...)
	ordered := OrderIssues(merged, handle)
	if ordered[0].Message != "Whole form" {
		t.Fatalf("ordered %v", ordered)
	}
	flat := FlattenIssues(ordered)
	if flat.FormErrors[0] != "Whole form" || flat.FieldErrors["email"][0] != "That email is registered" {
		t.Fatalf("flat %v", flat)
	}
}

type signUpRequest struct {
	AccountType string `json:"accountType"`
	DisplayName string `json:"displayName"`
	TaxID       string `json:"taxId,omitempty"`
}

func TestParseAsDecodesWhatParseAnswersWith(t *testing.T) {
	s := New(builtInstance(t, nil))
	handle := s.Get("signUp")
	got, err := ParseAs[signUpRequest](handle, signUpRequest{AccountType: "personal", DisplayName: "Ada"})
	if err != nil || got.DisplayName != "Ada" || got.AccountType != "personal" {
		t.Fatalf("%v %v", got, err)
	}
	// A blank value is left out by the rules, so the answer is a map, still decoded into the struct.
	got, err = ParseAs[signUpRequest](handle, map[string]any{"accountType": "personal", "displayName": " Ada ", "taxId": ""})
	if err != nil || got.DisplayName == "" || got.TaxID != "" {
		t.Fatalf("%v %v", got, err)
	}
	_, err = ParseAs[signUpRequest](handle, map[string]any{"accountType": "personal"})
	var invalid *Error
	if !errors.As(err, &invalid) {
		t.Fatalf("%v", err)
	}
	type wrong struct {
		DisplayName int `json:"displayName"`
	}
	_, err = ParseAs[wrong](handle, map[string]any{"accountType": "personal", "displayName": "Ada"})
	var decode *DecodeError
	if !errors.As(err, &decode) {
		t.Fatalf("%v", err)
	}
}

func TestFromFormDataTakesTheRawBodyInTheOrderPosted(t *testing.T) {
	expected := readBuiltExpectations(t)
	for _, testCase := range expected.Forms {
		s := New(builtInstance(t, nil))
		pairs := make([]string, 0, len(testCase.Data))
		for _, pair := range testCase.Data {
			pairs = append(pairs, url.QueryEscape(pair[0])+"="+url.QueryEscape(pair[1]))
		}
		handle := s.Get(testCase.Schema)
		for _, data := range []any{strings.Join(pairs, "&"), []byte(strings.Join(pairs, "&"))} {
			if actual := handle.FromFormData(data); canonical(actual) != canonical(testCase.Value) {
				t.Fatalf("%s %v reads as\nactual:   %v\nexpected: %v", testCase.Schema, testCase.Data, canonical(actual), canonical(testCase.Value))
			}
		}
	}
	if pairs := bodyEntries("a=1&&b=%zz+x&c&d=%41%2"); len(pairs) != 4 || pairs[1].raw != "%zz x" || pairs[2].raw != "" || pairs[3].raw != "A%2" {
		t.Fatalf("pairs %v", pairs)
	}
	if got := New(builtInstance(t, nil)).Get("signUp").FromFormData(map[string][]string{"displayName": {"Ada"}}); canonical(child(got, "displayName")) != `"Ada"` {
		t.Fatalf("%v", canonical(got))
	}
}

func TestUnknownKeysKeepNothing(t *testing.T) {
	s := New(builtInstance(t, nil))
	for index := 0; index < 5000; index++ {
		key := "nothing" + strconv.Itoa(index)
		if result := s.Validate(key, map[string]any{}); result.Valid() {
			t.Fatal("an unknown schema passed")
		}
		s.Get(key).Field("a.b").Options()
		s.Get(key).WithInput(map[string]any{}).Payload()
	}
	s.store.factsMu.RLock()
	facts := len(s.store.facts)
	s.store.factsMu.RUnlock()
	s.mu.Lock()
	handles := len(s.handles)
	s.mu.Unlock()
	s.store.mu.Lock()
	reported := len(s.store.reported)
	s.store.mu.Unlock()
	if facts != 0 || handles != 0 || reported > maxReported {
		t.Fatalf("kept %d facts, %d handles, %d reports", facts, handles, reported)
	}
}
