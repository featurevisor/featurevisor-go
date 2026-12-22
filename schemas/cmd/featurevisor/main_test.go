package main

import (
	"encoding/json"
	"reflect"
	"testing"

	featurevisor "github.com/featurevisor/featurevisor-go/v4"
)

const excludedDatafile = `{"schemaVersion":"4","revision":"1","segments":{},"features":{},"variables":{},"schemas":{
  "signUp":{"hash":"s","type":"object","required":["type"],"properties":{
    "type":{"type":"string"},
    "taxId":{"type":"string","excluded":true},
    "address":{"type":"object","properties":{"city":{"type":"string"},"geo":{"type":"string","excluded":true}}},
    "invites":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"admin":{"type":"boolean","excluded":true}}}}
  },"mutations":[{"key":"business","conditions":[{"input":"type","operator":"equals","value":"business"}],
    "operations":[{"op":"set","path":["properties","taxId","excluded"],"value":false}]}]}}}`

func TestExcludedFieldsWalkTheViewOfAValue(t *testing.T) {
	level := featurevisor.LogLevelFatal
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: excludedDatafile, LogLevel: &level})
	var value interface{}
	_ = json.Unmarshal([]byte(`{"type":"personal","taxId":"x","address":{"city":"A","geo":"g"},"invites":[{"name":"a","admin":true},null,{"name":"b"}],"stray":{"a":1}}`), &value)
	checked := validate(f, "signUp", value, nil, true)
	got, _ := json.Marshal(checked.Excluded)
	if string(got) != `[["taxId"],["address","geo"],["invites",0,"admin"],["invites",2,"admin"]]` && !sameSet(checked.Excluded, `[["taxId"],["address","geo"],["invites",0,"admin"],["invites",2,"admin"]]`) {
		t.Fatalf("%s", got)
	}
	_ = json.Unmarshal([]byte(`{"type":"business","taxId":"x"}`), &value)
	if checked := validate(f, "signUp", value, nil, true); len(checked.Excluded) != 0 {
		t.Fatalf("%v", checked.Excluded)
	}
}

func sameSet(found [][]interface{}, wanted string) bool {
	var list [][]interface{}
	_ = json.Unmarshal([]byte(wanted), &list)
	texts := func(paths [][]interface{}) map[string]bool {
		set := map[string]bool{}
		for _, path := range paths {
			text, _ := json.Marshal(path)
			set[string(text)] = true
		}
		return set
	}
	return reflect.DeepEqual(texts(found), texts(list))
}

func TestAConstraintPathMustNameAField(t *testing.T) {
	level := featurevisor.LogLevelFatal
	datafile := `{"schemaVersion":"4","revision":"1","segments":{},"features":{},"variables":{},"schemas":{"order":{"hash":"o","type":"object","properties":{
		"name":{"type":"string"},"items":{"type":"array","items":{"type":"object","properties":{"note":{"type":"string"}}}},
		"labels":{"type":"object","additionalProperties":{"type":"string"}},"extras":{"type":"object","additionalProperties":true},
		"payment":{"type":"object","oneOf":[{"type":"object","properties":{"method":{"const":"card"},"cardToken":{"type":"string"}}},{"type":"object","properties":{"method":{"const":"bank"},"iban":{"type":"string"}}}]}}}}}`
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: datafile, LogLevel: &level})
	var value interface{}
	_ = json.Unmarshal([]byte(`{"name":"Ada","extras":{"colour":"red"},"payment":{"method":"card"}}`), &value)
	for text, named := range map[string]bool{
		`[]`: true, `["name"]`: true, `["items",7,"note"]`: true, `["labels","any"]`: true, `["extras","colour"]`: true,
		`["payment","cardToken"]`: true, `["payment","iban"]`: true,
		`["nmae"]`: false, `["items",7,"nte"]`: false, `["name",0]`: false, `["name","first"]`: false,
		`["items","note"]`: false, `["extras","size"]`: false, `["payment","nope"]`: false,
	} {
		var path []interface{}
		_ = json.Unmarshal([]byte(text), &path)
		if found := validate(f, "order", value, [][]interface{}{path}, false).Constraints; (found[0] != nil) != named {
			t.Errorf("%s names a field: %v", text, found[0] != nil)
		}
	}
}

func TestExcludedFieldsWalkTheRowsOfASchemaThatIsAList(t *testing.T) {
	level := featurevisor.LogLevelFatal
	datafile := `{"schemaVersion":"4","revision":"1","segments":{},"features":{},"variables":{},"schemas":{
		"guests":{"hash":"g","type":"array","items":{"type":"object","properties":{"kind":{"type":"string"},"age":{"type":"integer","excluded":true}},
			"mutations":[{"key":"child","conditions":[{"input":"kind","operator":"equals","value":"child"}],"operations":[{"op":"set","path":["properties","age","excluded"],"value":false}]}]}},
		"person":{"hash":"p","type":"object","properties":{"age":{"type":"integer","excluded":true}}}}}`
	f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{Datafile: datafile, LogLevel: &level})
	for _, each := range []struct{ schema, value, want string }{
		{"guests", `[{"kind":"child","age":7},{"kind":"adult"}]`, `[[1,"age"]]`},
		// The value itself is walked by its fields, whether or not it is an object.
		{"person", `null`, `[["age"]]`},
	} {
		var value interface{}
		_ = json.Unmarshal([]byte(each.value), &value)
		got, _ := json.Marshal(validate(f, each.schema, value, nil, true).Excluded)
		if string(got) != each.want {
			t.Errorf("%s %s: %s", each.schema, each.value, got)
		}
	}
}
