package featurevisor

import (
	"fmt"
	"reflect"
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
	return i.packageConditionsAreMatched(conditions, &dependencies, options.Readers, kind, options.Key)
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
			return i.packageConditionsAreMatched(conditions, &current, readers, request.Type, request.Key)
		},
	})
}

// packageConditionsAreMatched answers a package's conditions, such as a schema
// mutation's. Conditions written as JSON text, as Core writes them by default,
// are parsed once per text for the datafile, and a bare segment key stays a key.
// Conditions holding a construct neither this SDK nor the package's readers know
// do not match, even under not. Every leaf is answered by the instance's engine
// in the same session, the readers answering the leaves only the package knows,
// such as "input".
func (i *Featurevisor) packageConditionsAreMatched(
	conditions interface{},
	dependencies *evaluateDependencies,
	readers map[string]ConditionReader,
	kind string,
	key string,
) (matched bool) {
	provider := dependencies.instanceEvaluationDataProvider
	value, identity := conditions, packageConditionsIdentity{}
	switch raw := conditions.(type) {
	case string:
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "\"") {
			parsed, err := provider.parseExpression(trimmed)
			if err != nil {
				// Reported on every call, as JavaScript does, and never kept.
				provider.diagnostics.Error("Error parsing conditions", logDetails{"error": err, "conditions": raw})
				return false
			}
			value, identity.text = parsed, trimmed
		}
	case map[string]interface{}:
		identity.object = reflect.ValueOf(raw).Pointer()
	case []interface{}:
		identity.object, identity.length = reflect.ValueOf(raw).Pointer(), len(raw)
	}
	// Conditions built in code from Go types, such as a PlainCondition, are checked
	// and matched as they are, with no JSON round trip.
	if found, report := provider.packageConditionsUnsupported(value, identity, readers, kind, key); found != "" {
		if report {
			i.reportDiagnostic(unsupportedDiagnostic(kind, key, found, provider.featurevisorVersion), nil)
		}
		return false
	}
	dependencies.readers = readers
	defer func() {
		if recovered := recover(); recovered != nil {
			// A segment whose conditions fail closed fails the whole block.
			if _, invalid := recovered.(selectorParseFailure); !invalid {
				panic(recovered)
			}
			matched = false
		}
	}()
	return matchConditions(value, dependencies)
}

// packageConditionsIdentity names a package's conditions for the check cache:
// by their text, as Core writes them, or by the map or list given, as
// JavaScript keeps its check by object.
type packageConditionsIdentity struct {
	text   string
	object uintptr
	length int
}

type packageCheckKey struct {
	conditions packageConditionsIdentity
	readers    string
}

type packageCheck struct {
	found string
	// object keeps conditions given as a map or a list alive while their check
	// is kept, so their address names nothing else. With packageChecksLimit, the
	// cache pins up to 4,096 such objects, and lets them go when it starts over
	// or the next datafile is set.
	object interface{}
}

// packageReportKey is what a construct is reported once for: the package's
// entry, its readers and the construct, apart from the text that held it, so
// the reports kept stay as few as the entries and constructs.
type packageReportKey struct {
	kind, key, readers, construct string
}

// packageChecksLimit bounds the checks kept for conditions a package makes up
// at run time, and packageReportsLimit the constructs kept as reported. A memory
// that reaches its bound is cleared and starts over, as JavaScript's parse cache
// does, so a construct reports again at most once per cycle, and one not seen
// before always reports.
const (
	packageChecksLimit  = 4096
	packageReportsLimit = 1000
)

// packageConditionsUnsupported returns the first construct in a package's
// conditions that neither this SDK nor the package's readers know, and whether
// to report it, which happens once per entry, reader names and construct for
// the datafile, or once per cycle past packageReportsLimit. Conditions are
// checked once per set of reader names, and a check costs one lookup after
// that. Conditions with nothing to keep a check by, such as a segment key or
// conditions built from Go types, are checked on each call, and take no lock
// when they hold nothing unknown.
func (d *instanceEvaluationDataProvider) packageConditionsUnsupported(
	conditions interface{},
	identity packageConditionsIdentity,
	readers map[string]ConditionReader,
	kind string,
	key string,
) (string, bool) {
	cacheable := identity.text != "" || identity.object != 0
	found, checked := "", false
	var cacheKey packageCheckKey
	if cacheable {
		cacheKey = packageCheckKey{identity, readerNames(readers)}
		var check packageCheck
		d.packageChecksMu.RLock()
		check, checked = d.packageChecks[cacheKey]
		d.packageChecksMu.RUnlock()
		found = check.found
	}
	if !checked {
		found = findUnsupportedCondition(conditions, readers)
		if found == "" && !cacheable {
			return "", false
		}
	}
	if checked && found == "" {
		return "", false
	}
	if !cacheable {
		// Named only now, so conditions with nothing to keep a check by pay nothing for it.
		cacheKey.readers = readerNames(readers)
	}
	d.packageChecksMu.Lock()
	defer d.packageChecksMu.Unlock()
	if _, kept := d.packageChecks[cacheKey]; cacheable && !kept {
		if d.packageChecks == nil || len(d.packageChecks) >= packageChecksLimit {
			// Starting over lets go of the objects kept with the checks too.
			d.packageChecks = map[packageCheckKey]packageCheck{}
		}
		check := packageCheck{found: found}
		if identity.object != 0 {
			check.object = conditions
		}
		d.packageChecks[cacheKey] = check
	}
	if found == "" {
		return "", false
	}
	report := packageReportKey{kind, key, cacheKey.readers, found}
	if d.packageReports[report] {
		return found, false
	}
	if d.packageReports == nil || len(d.packageReports) >= packageReportsLimit {
		d.packageReports = map[packageReportKey]bool{}
	}
	d.packageReports[report] = true
	return found, true
}

// readerNames names the readers a package passes, apart from their order,
// without allocating for one reader.
func readerNames(readers map[string]ConditionReader) string {
	if len(readers) == 1 {
		for name, reader := range readers {
			if reader != nil {
				return name
			}
		}
		return ""
	}
	names := make([]string, 0, len(readers))
	for name, reader := range readers {
		if reader != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return strings.Join(names, "\x00")
}

// readerFor returns the key of a leaf, or of a valueFrom, that names one of a
// package's readers. The unknown check lets through no leaf or source with two.
func readerFor(leaf map[string]interface{}, readers map[string]ConditionReader) (string, ConditionReader) {
	if len(readers) < len(leaf) {
		for name, reader := range readers {
			if _, found := leaf[name]; found && reader != nil {
				return name, reader
			}
		}
		return "", nil
	}
	for key := range leaf {
		if reader := readers[key]; reader != nil {
			return key, reader
		}
	}
	return "", nil
}

// readerLeafIsMatched answers a leaf a package's reader reads, compared with a
// value, another of the package's reads, or an attribute, a global variable or
// a feature's variable.
func readerLeafIsMatched(
	leaf map[string]interface{},
	kind string,
	reader ConditionReader,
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
		source, _ := from.(map[string]interface{})
		otherKind, otherReader := readerFor(source, dependencies.readers)
		if otherReader == nil {
			// An attribute, a variable or a feature's variable is read as any comparison
			// reads them, with the safe rule for a missing side.
			read, present := reader(path)
			if !present {
				return false
			}
			other, otherPresent := readSide(source, dependencies)
			return readsAreMatched(read, present, other, otherPresent, Operator(operator))
		}
		// Two of a package's reads keep the answers they have had since 4.14. A pattern
		// read from a value is one nobody reviewed, so it never runs.
		otherPath, otherPathOK := source[otherKind].(string)
		if !otherPathOK || strings.HasSuffix(operator, "atches") {
			return false
		}
		compared, hasCompared = otherReader(otherPath)
	}
	// The read means what an attribute's read means, absent apart from null.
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
	var conditionValue *ConditionValue
	if hasCompared {
		value := ConditionValue(compared)
		conditionValue = &value
	}
	var regexFlags *string
	if flags, found := leaf["regexFlags"].(string); found {
		regexFlags = &flags
	}
	return valueIsMatched(read, present, Operator(operator), conditionValue, regexFlags, dependencies.instanceEvaluationDataProvider.getRegex)
}
