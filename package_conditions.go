package featurevisor

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// mergeSections merges sections by entry, as segments merge. A top level value
// that is not an object is replaced whole.
func mergeSections(existing map[string]interface{}, incoming map[string]interface{}) map[string]interface{} {
	if len(incoming) == 0 {
		return existing
	}
	merged := make(map[string]interface{}, len(existing)+len(incoming))
	for key, value := range existing {
		merged[key] = value
	}
	for key, value := range incoming {
		current, currentIsSection := merged[key].(map[string]interface{})
		next, nextIsSection := value.(map[string]interface{})
		if currentIsSection && nextIsSection {
			section := make(map[string]interface{}, len(current)+len(next))
			for entryKey, entry := range current {
				section[entryKey] = entry
			}
			for entryKey, entry := range next {
				section[entryKey] = entry
			}
			merged[key] = section
			continue
		}
		merged[key] = value
	}
	return merged
}

// changedSections returns the changed entries of every section in either
// datafile, by hash: added, changed or, on replace, removed. The first
// datafile reports every entry.
func changedSections(previous DatafileContent, next DatafileContent) map[string][]string {
	names := map[string]bool{}
	for key := range previous.Sections {
		if previous.Section(key) != nil {
			names[key] = true
		}
	}
	for key := range next.Sections {
		if next.Section(key) != nil {
			names[key] = true
		}
	}
	sections := map[string][]string{}
	for name := range names {
		before := previous.Section(name)
		after := next.Section(name)
		keys := []string{}
		if len(before) == 0 {
			for key := range after {
				keys = append(keys, key)
			}
		} else {
			for key, entry := range before {
				nextEntry, found := after[key]
				previousHash, nextHash := entryHash(entry), entryHash(nextEntry)
				if !found || previousHash == "" || nextHash == "" || previousHash != nextHash {
					keys = append(keys, key)
				}
			}
			for key := range after {
				if _, found := before[key]; !found {
					keys = append(keys, key)
				}
			}
		}
		sort.Strings(keys)
		sections[name] = keys
	}
	return sections
}

func entryHash(entry interface{}) string {
	fields, _ := entry.(map[string]interface{})
	hash, _ := fields["hash"].(string)
	return hash
}

// matchPackageConditions answers a package's conditions in one dependency
// session of their own, whose feature and variable leaves read as dependencies
// of the package's entry.
func (i *Featurevisor) matchPackageConditions(
	conditions interface{},
	context Context,
	options MatchConditionsOptions,
	module *FeaturevisorModule,
) (matched bool) {
	kind := options.Type
	if kind == "" && module != nil {
		kind = module.Name
	}
	if kind == "" {
		kind = "package"
	}
	dependencies := i.getEvaluationDependencies(context, OverrideOptions{})
	dependencies.session = &evaluationSession{}
	dependencies.currentEvaluation = EvaluationDependency{Type: EvaluationType(kind), Key: options.Key}
	defer func() {
		if recovered := recover(); recovered != nil {
			details := logDetails{"type": kind}
			if options.Key != "" {
				details["key"] = options.Key
			}
			i.reportDiagnostic(FeaturevisorDiagnostic{
				Level:         LogLevelError,
				Code:          "evaluation_error",
				Message:       "matchConditions failed",
				OriginalError: fmt.Errorf("%v", recovered),
				Details:       details,
				Module:        getModuleName(module),
			}, module)
			matched = false
		}
	}()
	return packageConditionsAreMatched(conditions, &dependencies, options.Readers)
}

// evaluatePackage evaluates a package's own entry with the module phases a
// getter runs before evaluating, and gives the body a scope whose conditions
// answer in one dependency session.
func (i *Featurevisor) evaluatePackage(
	request PackageEvaluationRequest,
	body func(scope PackageEvaluationScope),
	module *FeaturevisorModule,
) {
	kind := EvaluationType(request.Type)
	identity := EvaluationDependency{Type: kind, Key: request.Key}
	dependencies := i.getEvaluationDependencies(request.Context, OverrideOptions{})
	// One session for every condition the package answers in this evaluation.
	session := &evaluationSession{}
	dependencies.session = session
	dependencies.currentEvaluation = identity
	options := EvaluateOptions{
		evaluateParams:       evaluateParams{Type: kind, Key: request.Key},
		evaluateDependencies: dependencies,
	}
	report := func(message string, recovered interface{}) {
		details := logDetails{"type": request.Type}
		if request.Key != "" {
			details["key"] = request.Key
		}
		i.reportDiagnostic(FeaturevisorDiagnostic{
			Level:         LogLevelError,
			Code:          "evaluation_error",
			Message:       message,
			OriginalError: fmt.Errorf("%v", recovered),
			Details:       details,
			Module:        getModuleName(module),
		}, module)
	}
	evaluated := func() (result EvaluateOptions) {
		defer func() {
			if recovered := recover(); recovered != nil {
				report("beforeEvaluation failed", recovered)
				result = options
			}
		}()
		return beforeModules(options, options.modulesManager.GetAll())
	}()
	evaluated.currentEvaluation = identity
	scoped := evaluated.evaluateDependencies
	body(PackageEvaluationScope{
		Context: evaluated.Context,
		match: func(conditions interface{}, readers map[string]ConditionReader) (matched bool) {
			defer func() {
				if recovered := recover(); recovered != nil {
					// A condition that fails leaves nothing behind for the next one.
					*session = evaluationSession{}
					report("matchConditions failed", recovered)
					matched = false
				}
			}()
			current := scoped
			return packageConditionsAreMatched(conditions, &current, readers)
		},
	})
}

// packageConditionsAreMatched walks a package's conditions, such as a schema
// mutation's. Groups, JSON text and leaves only the package knows, such as
// "input", are answered here, and every other leaf by the instance's engine,
// in the same session.
func packageConditionsAreMatched(value interface{}, dependencies *evaluateDependencies, readers map[string]ConditionReader) bool {
	switch v := value.(type) {
	case string:
		if v == "*" {
			return true
		}
		// Conditions written as JSON text, as Core writes them by default, parsed once
		// per text for the datafile. A bare segment key stays a key.
		trimmed := strings.TrimSpace(v)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "\"") {
			provider := dependencies.instanceEvaluationDataProvider
			var parsed interface{}
			var err error
			if provider != nil {
				parsed, err = provider.parseExpression(trimmed)
			} else {
				err = json.Unmarshal([]byte(trimmed), &parsed)
			}
			if err != nil {
				// Reported on every call, as JavaScript does, and never kept.
				if provider != nil {
					provider.diagnostics.Error("Error parsing conditions", logDetails{"error": err, "conditions": v})
				}
				return false
			}
			return packageConditionsAreMatched(parsed, dependencies, readers)
		}
		return conditionsAreMatched(v, *dependencies)
	case []interface{}:
		if len(v) == 0 {
			return false
		}
		for _, child := range v {
			if !packageConditionsAreMatched(child, dependencies, readers) {
				return false
			}
		}
		return true
	case map[string]interface{}:
		for _, own := range []string{"attribute", "variable", "feature"} {
			if _, found := v[own]; found {
				return conditionsAreMatched(v, *dependencies)
			}
		}
		// A leaf only a package knows, such as "input", is read through the package's reader.
		if kind, reader := readerFor(v, readers); reader != nil {
			return readerLeafIsMatched(v, kind, reader, readers, dependencies)
		}
		if children, found := v["and"]; found {
			list, ok := children.([]interface{})
			return ok && packageConditionsAreMatched(list, dependencies, readers)
		}
		if children, found := v["or"]; found {
			list, ok := children.([]interface{})
			if !ok {
				return false
			}
			for _, child := range list {
				if packageConditionsAreMatched(child, dependencies, readers) {
					return true
				}
			}
			return false
		}
		if children, found := v["not"]; found {
			list, ok := children.([]interface{})
			return ok && len(list) > 0 && !packageConditionsAreMatched(list, dependencies, readers)
		}
		return false
	case nil:
		return false
	default:
		return conditionsAreMatched(value, *dependencies)
	}
}

// readerFor returns the first of a leaf's keys, in key order, that names a reader.
func readerFor(leaf map[string]interface{}, readers map[string]ConditionReader) (string, ConditionReader) {
	if len(readers) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(leaf))
	for key := range leaf {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if reader, found := readers[key]; found && reader != nil {
			return key, reader
		}
	}
	return "", nil
}

func readerLeafIsMatched(
	leaf map[string]interface{},
	kind string,
	reader ConditionReader,
	readers map[string]ConditionReader,
	dependencies *evaluateDependencies,
) bool {
	operator, ok := leaf["operator"].(string)
	path, pathOK := leaf[kind].(string)
	if !ok || !pathOK {
		return false
	}
	// "value" is always a value. "valueFrom" reads the other side, such as another input.
	compared, hasCompared := leaf["value"]
	if from, found := leaf["valueFrom"]; found {
		source, isObject := from.(map[string]interface{})
		otherKind, otherReader := readerFor(source, readers)
		otherPath, otherPathOK := source[otherKind].(string)
		// A source no reader answers matches nothing, and a pattern read from a
		// value is one nobody reviewed, so it never runs.
		if !isObject || otherReader == nil || !otherPathOK || strings.HasSuffix(operator, "atches") {
			return false
		}
		compared, hasCompared = otherReader(otherPath)
	}
	// The read value sits in a context of its own, so a reader leaf means what an attribute leaf means.
	read, present := reader(path)
	if !hasCompared {
		// Without a value to compare, JavaScript compares with undefined, which only an absent read equals.
		if operator == "equals" {
			return !present
		}
		if operator == "notEquals" {
			return present
		}
	}
	context := Context{}
	if present {
		context["value"] = read
	}
	condition := PlainCondition{Attribute: "value", Operator: Operator(operator)}
	if hasCompared {
		value := ConditionValue(compared)
		condition.Value = &value
	}
	if flags, found := leaf["regexFlags"].(string); found {
		condition.RegexFlags = &flags
	}
	return conditionIsMatched(condition, context, dependencies.instanceEvaluationDataProvider.getRegex)
}
