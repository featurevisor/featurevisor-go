package featurevisor

func conditionsAreMatched(value interface{}, dependencies evaluateDependencies) (matched bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, invalid := recovered.(selectorParseFailure); !invalid {
				panic(recovered)
			}
			matched = false
		}
	}()
	return matchConditions(value, &dependencies)
}

func matchConditions(value interface{}, dependencies *evaluateDependencies) bool {
	if _, invalid := value.(invalidSelector); invalid {
		panic(selectorParseFailure{})
	}
	d := dependencies.instanceEvaluationDataProvider
	switch v := value.(type) {
	case string:
		if v == "*" {
			return true
		}
		local := *dependencies
		dependencies = &local
		if dependencies.refreshState != nil {
			dependencies.refreshState(dependencies)
			d = dependencies.instanceEvaluationDataProvider
		}
		segment := d.getSegmentForEvaluation(v)
		if segment == nil {
			return false
		}
		if _, invalid := segment.Conditions.(invalidSelector); invalid {
			panic(selectorParseFailure{})
		}
		if attributeOnly(segment.Conditions) {
			return d.AllConditionsAreMatched(segment.Conditions, dependencies.Context)
		}
		if dependencies.session == nil {
			dependencies.session = &evaluationSession{}
		}
		session := dependencies.session
		if session.segments == nil {
			session.segments = map[string]bool{}
		}
		if session.segments[v] {
			panic(errVariableRequirementCycle)
		}
		if session.depth+len(session.segments) >= 257 {
			panic(dependencyError{message: "Evaluation dependency depth exceeded"})
		}
		session.segments[v] = true
		defer delete(session.segments, v)
		return matchConditions(segment.Conditions, dependencies)
	case []interface{}:
		if len(v) == 0 {
			return false
		}
		for _, child := range v {
			if !matchConditions(child, dependencies) {
				return false
			}
		}
		return true
	case map[string]interface{}:
		// Attributes first, since nothing else sits beside an attribute in a comparison.
		if _, attribute := v["attribute"]; attribute {
			// An attribute compared with a literal or another attribute needs no dependency session.
			if from, found := v["valueFrom"]; found && !readsAttribute(from) {
				return comparedReadsAreMatched(v, from, dependencies)
			}
			return d.AllConditionsAreMatched(v, dependencies.Context)
		}
		if _, variable := v["variable"]; variable {
			if from, found := v["valueFrom"]; found {
				return comparedReadsAreMatched(v, from, dependencies)
			}
			return requiredVariablesAreMatched([]RequiredVariable{v}, *dependencies)
		}
		if _, feature := v["feature"]; feature {
			return requiredFeaturesAreMatched([]RequiredFeature{v}, *dependencies)
		}
		// A leaf only a package knows, such as "input", is read through the package's reader.
		if dependencies.readers != nil {
			if kind, reader := readerFor(v, dependencies.readers); reader != nil {
				return readerLeafIsMatched(v, kind, reader, dependencies)
			}
		}
		for _, op := range []string{"and", "or", "not"} {
			if children, exists := v[op]; exists {
				list, ok := children.([]interface{})
				if !ok || len(list) == 0 {
					return false
				}
				if op == "or" {
					for _, child := range list {
						if matchConditions(child, dependencies) {
							return true
						}
					}
					return false
				}
				result := matchConditions(list, dependencies)
				if op == "not" {
					return !result
				}
				return result
			}
		}
	case PlainCondition:
		return conditionIsMatched(v, dependencies.Context, d.getRegex)
	case nil:
		return false
	default:
		converted := expressionValue(value)
		switch converted.(type) {
		case string, []interface{}, map[string]interface{}, invalidSelector:
			return matchConditions(converted, dependencies)
		}
		return false
	}
	return false
}

// readsAttribute says whether a valueFrom reads an attribute, which the context
// answers without a dependency session.
func readsAttribute(from interface{}) bool {
	source, _ := from.(map[string]interface{})
	_, attribute := source["attribute"].(string)
	return attribute
}

// comparedReadsAreMatched answers an attribute, a variable or a feature's
// variable compared with what its valueFrom reads, with the safe rule for a
// missing side. Nothing on the other side is read when the left side is
// missing, since nothing can match.
func comparedReadsAreMatched(leaf map[string]interface{}, from interface{}, dependencies *evaluateDependencies) bool {
	operator, _ := leaf["operator"].(string)
	var value interface{}
	var present bool
	if attribute, ok := leaf["attribute"].(string); ok {
		value, present = readContext(dependencies.Context, attribute)
	} else {
		value, present = readVariable(leaf, dependencies)
	}
	if !present {
		return false
	}
	source, _ := from.(map[string]interface{})
	other, otherPresent := readSide(source, dependencies)
	return readsAreMatched(value, present, other, otherPresent, Operator(operator))
}

// readSide reads what a valueFrom names: an attribute from the context, a key a
// package's reader answers, or a global or feature's variable through the
// dependency session, with its compiled path. It says false when there is
// nothing to read, as for a variable with no value.
func readSide(source map[string]interface{}, dependencies *evaluateDependencies) (interface{}, bool) {
	if attribute, ok := source["attribute"].(string); ok {
		return readContext(dependencies.Context, attribute)
	}
	if dependencies.readers != nil {
		if kind, reader := readerFor(source, dependencies.readers); reader != nil {
			path, _ := source[kind].(string)
			return reader(path)
		}
	}
	return readVariable(source, dependencies)
}

// readVariable reads a global variable, or a feature's with "feature", as a
// dependency, then its compiled path.
func readVariable(source map[string]interface{}, dependencies *evaluateDependencies) (interface{}, bool) {
	variable, ok := source["variable"].(string)
	if !ok {
		return nil, false
	}
	required := RequiredVariableOptions{Variable: variable}
	if feature, ok := source["feature"].(string); ok {
		required.Feature = &feature
	}
	value, present := evaluateRequiredVariable(required, *dependencies)
	return requiredVariableValueAtPath(value, present, source["path"])
}

func attributeOnly(value interface{}) bool {
	switch v := value.(type) {
	case PlainCondition:
		return true
	case []interface{}:
		for _, child := range v {
			if !attributeOnly(child) {
				return false
			}
		}
		return true
	case map[string]interface{}:
		if _, attribute := v["attribute"]; attribute {
			// A comparison whose other side reads a variable or a feature needs the dependency session.
			from, found := v["valueFrom"]
			return !found || readsAttribute(from)
		}
		if _, variable := v["variable"]; variable {
			return false
		}
		if _, feature := v["feature"]; feature {
			return false
		}
		for _, op := range []string{"and", "or", "not"} {
			if children, exists := v[op]; exists {
				return attributeOnly(children)
			}
		}
		return true
	}
	return false
}

func matchedTrafficForEvaluation(traffic []Traffic, dependencies evaluateDependencies) *Traffic {
	for _, entry := range traffic {
		if entry.Conditions != nil && conditionsAreMatched(entry.Conditions, dependencies) {
			return &entry
		}
	}
	return nil
}

func matchedForce(feature *Feature, dependencies evaluateDependencies) forceResult {
	for index, entry := range feature.Force {
		if entry.Conditions != nil && conditionsAreMatched(entry.Conditions, dependencies) {
			return forceResult{Force: &entry, ForceIndex: &index}
		}
	}
	return forceResult{}
}

// ComposeEntry names one literal output property and an ordinary getter source.
type ComposeEntry struct {
	Key       string `json:"key"`
	Feature   string `json:"feature,omitempty"`
	Variable  string `json:"variable,omitempty"`
	Variation bool   `json:"variation,omitempty"`
}

func compositionSource(entry ComposeEntry, dependencies evaluateDependencies) interface{} {
	clean := cleanRequiredFeatureDependencies(dependencies)
	clean.DependencyPurpose = "composition"
	params := evaluateParams{Type: EvaluationTypeFlag, FeatureKey: entry.Feature}
	if entry.Variable != "" {
		params.Type = EvaluationTypeVariable
		params.VariableKey = &entry.Variable
		params.GlobalVariable = entry.Feature == ""
	} else if entry.Variation {
		params.Type = EvaluationTypeVariation
	}
	evaluation := evaluateWithModules(EvaluateOptions{evaluateParams: params, evaluateDependencies: clean})
	propagateRequirementError(evaluation)
	if params.Type == EvaluationTypeFlag {
		return evaluation.Enabled != nil && *evaluation.Enabled
	}
	if params.Type == EvaluationTypeVariation {
		if evaluation.VariationValue != nil {
			return *evaluation.VariationValue
		}
		if evaluation.Variation != nil {
			return evaluation.Variation.Value
		}
		return nil
	}
	return normalizedGetterValue(evaluation, dependencies.diagnosticReporter)
}

func composeValue(compose interface{}, dependencies evaluateDependencies) interface{} {
	if alias, ok := compose.(string); ok {
		return compositionSource(ComposeEntry{Variable: alias}, dependencies)
	}
	entries := expressionValue(compose)
	list, ok := entries.([]interface{})
	if !ok || len(list) == 0 {
		panic("Invalid variable composition")
	}
	result := make(map[string]interface{}, len(list))
	for _, raw := range list {
		entry, ok := raw.(map[string]interface{})
		if !ok {
			panic("Invalid variable composition entry")
		}
		key, _ := entry["key"].(string)
		if key == "" || unsafeMutationKeys[key] {
			panic(dependencyError{message: "Invalid variable composition property"})
		}
		feature, _ := entry["feature"].(string)
		variable, _ := entry["variable"].(string)
		variation, _ := entry["variation"].(bool)
		if feature == "" && variable == "" {
			panic("Invalid variable composition source")
		}
		result[key] = compositionSource(ComposeEntry{Key: key, Feature: feature, Variable: variable, Variation: variation}, dependencies)
	}
	return result
}

func freshComposedValue(variable *GlobalVariable, value interface{}) interface{} {
	if variable.Compose != nil {
		if _, alias := variable.Compose.(string); !alias {
			if result, ok := variableObjectCopy(value); ok {
				return result
			}
		}
	}
	return value
}
