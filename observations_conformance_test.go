package featurevisor

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sync"
	"testing"
)

// observationsCase is one case of conformance/sdk-observations.json.
type observationsCase struct {
	Name           string                       `json:"name"`
	Modules        []map[string]json.RawMessage `json:"modules"`
	ObserveContext []string                     `json:"observeContext"`
	Calls          []struct {
		Method   string               `json:"method"`
		Args     []interface{}        `json:"args"`
		Child    Context              `json:"child"`
		Revision string               `json:"revision"`
		Entry    *observedEntry       `json:"entry"`
		Options  *observationsOptions `json:"options"`
		Value    json.RawMessage      `json:"value"`
	} `json:"calls"`
	Observations    json.RawMessage `json:"observations"`
	AfterEvaluation json.RawMessage `json:"afterEvaluation"`
	Diagnostics     []string        `json:"diagnostics"`
}

// observationsOptions are the getter options a call passes, after its keys and its context.
type observationsOptions struct {
	DefaultVariationValue *string          `json:"defaultVariationValue"`
	DefaultVariableValue  *json.RawMessage `json:"defaultVariableValue"`
}

func (o *observationsOptions) overrides(t *testing.T) OverrideOptions {
	t.Helper()
	options := OverrideOptions{}
	if o == nil {
		return options
	}
	if o.DefaultVariationValue != nil {
		value := VariationValue(*o.DefaultVariationValue)
		options.DefaultVariationValue = &value
	}
	if o.DefaultVariableValue != nil {
		options.DefaultVariableValue = rawJSON(t, *o.DefaultVariableValue)
		options.DefaultVariableValueSet = true
	}
	return options
}

type observedEntry struct {
	Type       string          `json:"type"`
	Key        string          `json:"key"`
	Conditions interface{}     `json:"conditions"`
	Catch      bool            `json:"catch"`
	Then       json.RawMessage `json:"then"`
}

// observationsModuleParts are the phases and parts a case's module can name, so
// a fixture that grows fails clearly rather than as a module the runner built wrong.
var observationsModuleParts = map[string][]string{
	"beforeEvaluation":  {"context", "throwFor", "featureKey"},
	"afterEvaluation":   {"type", "set", "throwFor"},
	"bucketKey":         {"throws"},
	"observeEvaluation": {"throws"},
}

// observationsModuleSpec is what a case's module does, read whole before any module is added.
type observationsModuleSpec struct {
	BeforeEvaluation *struct {
		Context  Context `json:"context"`
		ThrowFor *struct {
			Type string `json:"type"`
			Key  string `json:"key"`
		} `json:"throwFor"`
		FeatureKey map[string]string `json:"featureKey"`
	} `json:"beforeEvaluation"`
	AfterEvaluation *struct {
		Type     string                     `json:"type"`
		Set      map[string]json.RawMessage `json:"set"`
		ThrowFor *struct {
			Type string `json:"type"`
			Key  string `json:"key"`
		} `json:"throwFor"`
	} `json:"afterEvaluation"`
	BucketKey *struct {
		Throws bool `json:"throws"`
	} `json:"bucketKey"`
	ObserveEvaluation *struct {
		Throws bool `json:"throws"`
	} `json:"observeEvaluation"`
}

func readObservationsModule(t *testing.T, raw map[string]json.RawMessage) observationsModuleSpec {
	t.Helper()
	for phase, parts := range raw {
		known, found := observationsModuleParts[phase]
		if !found {
			t.Fatalf("unknown module phase %s", phase)
		}
		var named map[string]json.RawMessage
		if err := json.Unmarshal(parts, &named); err != nil {
			t.Fatal(err)
		}
		for part := range named {
			ok := false
			for _, name := range known {
				ok = ok || name == part
			}
			if !ok {
				t.Fatalf("unknown %s part %s", phase, part)
			}
		}
	}
	encoded, _ := json.Marshal(raw)
	var spec observationsModuleSpec
	if err := json.Unmarshal(encoded, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.AfterEvaluation != nil {
		for field := range spec.AfterEvaluation.Set {
			if field != "enabled" && field != "reason" {
				t.Fatalf("the runner cannot set %s", field)
			}
		}
	}
	return spec
}

// observationsModule builds a module that behaves as the fixture describes it.
func observationsModule(index int, spec observationsModuleSpec) *FeaturevisorModule {
	module := &FeaturevisorModule{Name: fmt.Sprintf("case-module-%d", index)}
	if before := spec.BeforeEvaluation; before != nil {
		module.BeforeEvaluation = func(options EvaluateOptions) EvaluateOptions {
			key := string(options.FeatureKey)
			if key == "" {
				key = options.Key
			}
			if key == "" && options.GlobalVariable && options.VariableKey != nil {
				key = string(*options.VariableKey)
			}
			if before.ThrowFor != nil && string(options.Type) == before.ThrowFor.Type && key == before.ThrowFor.Key {
				panic("module failed")
			}
			if before.Context != nil {
				merged := Context{}
				for name, value := range options.Context {
					merged[name] = value
				}
				for name, value := range before.Context {
					merged[name] = value
				}
				options.Context = merged
			}
			if redirect, found := before.FeatureKey[string(options.FeatureKey)]; found && options.FeatureKey != "" {
				options.FeatureKey = FeatureKey(redirect)
			}
			return options
		}
	}
	if after := spec.AfterEvaluation; after != nil {
		module.AfterEvaluation = func(evaluation Evaluation, options EvaluateOptions) Evaluation {
			if after.ThrowFor != nil && string(evaluation.Type) == after.ThrowFor.Type && evaluation.Key == after.ThrowFor.Key {
				panic("module failed")
			}
			if after.Type == "" || string(evaluation.Type) != after.Type {
				return evaluation
			}
			for field, raw := range after.Set {
				switch field {
				case "enabled":
					var enabled bool
					_ = json.Unmarshal(raw, &enabled)
					evaluation.Enabled = &enabled
				case "reason":
					var reason string
					_ = json.Unmarshal(raw, &reason)
					evaluation.Reason = EvaluationReason(reason)
				}
			}
			return evaluation
		}
	}
	if spec.BucketKey != nil && spec.BucketKey.Throws {
		module.BucketKey = func(ConfigureBucketKeyOptions) BucketKey {
			panic("bucket key failed")
		}
	}
	if spec.ObserveEvaluation != nil && spec.ObserveEvaluation.Throws {
		module.ObserveEvaluation = func(Evaluation, ObserveEvaluationOptions) {
			panic("observer failed")
		}
	}
	return module
}

// observedValue is what an observation records as its value: enabled for a flag,
// the variation's value, the variable's value, or a package's details.
func observedValue(evaluation Evaluation) (interface{}, bool) {
	switch evaluation.Type {
	case EvaluationTypeFlag:
		if evaluation.Enabled == nil {
			return nil, false
		}
		return *evaluation.Enabled, true
	case EvaluationTypeVariation:
		if evaluation.VariationValue != nil {
			return *evaluation.VariationValue, true
		}
		if evaluation.Variation != nil {
			return evaluation.Variation.Value, true
		}
		return nil, false
	case EvaluationTypeVariable:
		if evaluation.VariableValue == nil {
			return nil, false
		}
		return evaluation.VariableValue, true
	}
	if evaluation.Details == nil {
		return nil, false
	}
	return evaluation.Details, true
}

// asJSON gives a value as encoding/json reads it back, so numbers compare as JSON's.
func asJSON(t *testing.T, value interface{}) interface{} {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded interface{}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func rawJSON(t *testing.T, raw json.RawMessage) interface{} {
	t.Helper()
	var decoded interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

// TestObservationsConformance runs conformance/sdk-observations.json: every
// evaluation runs BeforeEvaluation, the evaluation, AfterEvaluation and
// ObserveEvaluation once each, and an observer sees what the caller gets.
func TestObservationsConformance(t *testing.T) {
	data, err := os.ReadFile("conformance/sdk-observations.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind          string             `json:"kind"`
		SchemaVersion int                `json:"schemaVersion"`
		Datafile      json.RawMessage    `json:"datafile"`
		Context       Context            `json:"context"`
		Cases         []observationsCase `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Kind != "featurevisor.sdk-observations" || fixture.SchemaVersion != 1 {
		t.Fatalf("unsupported fixture %s %d", fixture.Kind, fixture.SchemaVersion)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("the fixture has no cases")
	}
	for _, testCase := range fixture.Cases {
		testCase := testCase
		t.Run(testCase.Name, func(t *testing.T) {
			// Every module the case describes is read before any is added.
			specs := make([]observationsModuleSpec, len(testCase.Modules))
			for index, raw := range testCase.Modules {
				specs[index] = readObservationsModule(t, raw)
			}
			var mu sync.Mutex
			observations := []interface{}{}
			afterEvaluation := []interface{}{}
			diagnostics := []string{}
			level := LogLevelError
			f := CreateFeaturevisor(FeaturevisorOptions{
				Datafile: string(fixture.Datafile),
				Context:  fixture.Context,
				LogLevel: &level,
				OnDiagnostic: func(diagnostic FeaturevisorDiagnostic) {
					if diagnostic.Level == LogLevelError {
						mu.Lock()
						diagnostics = append(diagnostics, diagnostic.Code)
						mu.Unlock()
					}
				},
			})
			defer f.Close()
			for index, spec := range specs {
				if f.AddModule(observationsModule(index, spec)) == nil {
					t.Fatalf("module %d was not added", index)
				}
			}
			f.AddModule(&FeaturevisorModule{
				Name: "recorder",
				AfterEvaluation: func(evaluation Evaluation, options EvaluateOptions) Evaluation {
					mu.Lock()
					afterEvaluation = append(afterEvaluation, map[string]interface{}{"type": string(evaluation.Type), "key": evaluation.Key})
					mu.Unlock()
					return evaluation
				},
				ObserveEvaluation: func(evaluation Evaluation, options ObserveEvaluationOptions) {
					record := map[string]interface{}{
						"type":   string(evaluation.Type),
						"key":    evaluation.Key,
						"source": string(options.Source),
						"reason": string(evaluation.Reason),
					}
					if value, present := observedValue(evaluation); present {
						record["value"] = value
					}
					// An absent observeContext stays absent.
					if testCase.ObserveContext != nil {
						context := map[string]interface{}{}
						for _, key := range testCase.ObserveContext {
							if value, present := options.Context[key]; present {
								context[key] = value
							}
						}
						record["context"] = context
					}
					mu.Lock()
					observations = append(observations, record)
					mu.Unlock()
				},
			})
			var api FeaturevisorModuleApi
			f.AddModule(&FeaturevisorModule{Name: "package", Setup: func(moduleApi FeaturevisorModuleApi) { api = moduleApi }})

			for index, call := range testCase.Calls {
				step := fmt.Sprintf("call %d, %s", index, call.Method)
				var value interface{}
				switch call.Method {
				case "setDatafile":
					var datafile map[string]interface{}
					if err := json.Unmarshal(fixture.Datafile, &datafile); err != nil {
						t.Fatal(err)
					}
					datafile["revision"] = call.Revision
					encoded, _ := json.Marshal(datafile)
					if !f.SetDatafile(string(encoded), true) {
						t.Fatalf("%s: the datafile was refused", step)
					}
					continue
				case "read":
					entry := call.Entry
					api.Read(PackageEvaluationRequest{Type: entry.Type, Key: entry.Key}, func(scope PackageEvaluationScope) {
						value = scope.MatchConditions(entry.Conditions, nil)
					})
				case "evaluate":
					entry := call.Entry
					evaluation := api.Evaluate(PackageEvaluationRequest{Type: entry.Type, Key: entry.Key}, func(scope PackageEvaluationScope) (PackageAnswer, error) {
						matched := scope.MatchConditions(entry.Conditions, nil)
						if entry.Catch && len(entry.Then) > 0 {
							// The callback goes on after a failure, and still cannot answer in part.
							scope.MatchConditions(rawJSON(t, entry.Then), nil)
						}
						details := map[string]interface{}{"matched": matched}
						if region, present := scope.Context["region"]; present {
							details["region"] = region
						}
						return PackageAnswer{Reason: "answered", Details: details}, nil
					})
					answer := map[string]interface{}{"type": string(evaluation.Type), "key": evaluation.Key, "reason": string(evaluation.Reason)}
					if evaluation.Reason != EvaluationReasonError {
						answer["details"] = evaluation.Details
					}
					value = answer
				default:
					value = observationsGetterCall(t, f, call.Method, call.Args, call.Child, call.Options.overrides(t))
				}
				if len(call.Value) > 0 {
					if got, want := asJSON(t, value), rawJSON(t, call.Value); !reflect.DeepEqual(got, want) {
						t.Fatalf("%s: expected %v, got %v", step, want, got)
					}
				}
			}

			mu.Lock()
			defer mu.Unlock()
			if got, want := asJSON(t, observations), rawJSON(t, testCase.Observations); !reflect.DeepEqual(got, want) {
				gotText, _ := json.Marshal(got)
				wantText, _ := json.Marshal(want)
				t.Fatalf("observations:\n expected %s\n got      %s", wantText, gotText)
			}
			if len(testCase.AfterEvaluation) > 0 {
				if got, want := asJSON(t, afterEvaluation), rawJSON(t, testCase.AfterEvaluation); !reflect.DeepEqual(got, want) {
					t.Fatalf("afterEvaluation: expected %v, got %v", want, got)
				}
			}
			expected := testCase.Diagnostics
			if expected == nil {
				expected = []string{}
			}
			if !reflect.DeepEqual(diagnostics, expected) {
				t.Fatalf("diagnostics: expected %v, got %v", expected, diagnostics)
			}
		})
	}
}

// observationsGetterCall makes a getter call of the fixture, on a child spawned
// with its context when the call gives one.
func observationsGetterCall(t *testing.T, f *Featurevisor, method string, args []interface{}, child Context, options OverrideOptions) interface{} {
	t.Helper()
	text := func(index int) string {
		value, _ := args[index].(string)
		return value
	}
	bulk := func() (Context, []string) {
		context := Context{}
		if object, isObject := args[0].(map[string]interface{}); isObject {
			context = Context(object)
		}
		keys := []string{}
		if list, isList := args[1].([]interface{}); isList {
			for _, key := range list {
				keys = append(keys, key.(string))
			}
		}
		// In the order the call gives them.
		return context, keys
	}
	// A call's options come after its keys and its context, an empty context when args give none.
	if child != nil {
		c := f.Spawn(child)
		defer c.Close()
		switch method {
		case "isEnabled":
			return c.IsEnabled(text(0))
		case "getVariation":
			return c.GetVariation(text(0), Context{}, options)
		case "getVariable":
			if len(args) == 1 {
				return c.GetGlobalVariable(text(0), Context{}, options)
			}
			return c.GetVariable(text(0), text(1), Context{}, options)
		case "getFeatureEvaluations":
			context, keys := bulk()
			return c.GetFeatureEvaluations(context, keys, OverrideOptions{})
		case "getVariableEvaluations":
			context, keys := bulk()
			return c.GetVariableEvaluations(context, keys, OverrideOptions{})
		}
	} else {
		switch method {
		case "isEnabled":
			return f.IsEnabled(text(0))
		case "getVariation":
			return f.GetVariation(text(0), Context{}, options)
		case "getVariable":
			if len(args) == 1 {
				return f.GetGlobalVariable(text(0), Context{}, options)
			}
			return f.GetVariable(text(0), text(1), Context{}, options)
		case "getFeatureEvaluations":
			context, keys := bulk()
			return f.GetFeatureEvaluations(context, keys, OverrideOptions{})
		case "getVariableEvaluations":
			context, keys := bulk()
			return f.GetVariableEvaluations(context, keys, OverrideOptions{})
		}
	}
	t.Fatalf("unknown method %s", method)
	return nil
}
