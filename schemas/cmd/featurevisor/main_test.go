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
