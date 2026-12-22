# Featurevisor Go SDK <!-- omit in toc -->

The Featurevisor Go SDK evaluates flags, variations and variables in Go applications, from a datafile it holds in memory.

See the [Go example application](https://github.com/featurevisor/featurevisor-example-go).

## Table of contents <!-- omit in toc -->

- [Install](#install)
- [Create an instance](#create-an-instance)
  - [Concurrency](#concurrency)
- [Context](#context)
- [Check a flag](#check-a-flag)
- [Get a variation](#get-a-variation)
- [Get a variable](#get-a-variable)
  - [Typed methods](#typed-methods)
  - [Composed variables](#composed-variables)
- [Default values](#default-values)
- [Evaluate everything at once](#evaluate-everything-at-once)
  - [Hand results from server to client](#hand-results-from-server-to-client)
- [Sticky values](#sticky-values)
- [Update the datafile](#update-the-datafile)
  - [Merge or replace](#merge-or-replace)
  - [Refresh on an interval](#refresh-on-an-interval)
- [Child instances](#child-instances)
- [Events](#events)
  - [`datafile_set`](#datafile_set)
  - [`context_set`](#context_set)
  - [`sticky_features_set`](#sticky_features_set)
  - [`sticky_variables_set`](#sticky_variables_set)
  - [`error`](#error)
- [Diagnostics](#diagnostics)
  - [Evaluation errors](#evaluation-errors)
- [Evaluation details](#evaluation-details)
  - [Evaluation reasons](#evaluation-reasons)
- [Modules](#modules)
  - [Dependency evaluations](#dependency-evaluations)
  - [Register a module](#register-a-module)
  - [Read the datafile from a module](#read-the-datafile-from-a-module)
- [Schemas](#schemas)
  - [Create a schemas instance](#create-a-schemas-instance)
  - [Validate a value](#validate-a-value)
  - [Read the issues](#read-the-issues)
  - [Get a handle](#get-a-handle)
  - [Read constraints and choices](#read-constraints-and-choices)
  - [Read annotations](#read-annotations)
  - [Start a form](#start-a-form)
  - [Follow the values typed so far](#follow-the-values-typed-so-far)
  - [Leave out what does not apply](#leave-out-what-does-not-apply)
  - [Show what is left](#show-what-is-left)
  - [Validate again at the right time](#validate-again-at-the-right-time)
  - [Choose the messages](#choose-the-messages)
  - [Check in code](#check-in-code)
  - [Options from your application](#options-from-your-application)
  - [Read form data](#read-form-data)
  - [Validate on the server](#validate-on-the-server)
  - [Listen for changes](#listen-for-changes)
  - [Values in other shapes](#values-in-other-shapes)
  - [Patterns](#patterns)
  - [When validation fails closed](#when-validation-fails-closed)
- [Close](#close)
- [OpenFeature](#openfeature)
- [CLI usage](#cli-usage)
  - [Test](#test)
  - [Benchmark](#benchmark)
  - [Assess distribution](#assess-distribution)
- [GitHub repositories](#github-repositories)
- [Development of this package](#development-of-this-package)
  - [Setting up](#setting-up)
  - [Running tests](#running-tests)
  - [Releasing](#releasing)
- [License](#license)

<!-- FEATUREVISOR_DOCS_BEGIN -->

## Install

```bash
go get github.com/featurevisor/featurevisor-go/v4
```

The SDK supports Go 1.21 and later. Upgrading an existing application? Follow the [Go migration guide](https://featurevisor.com/docs/migrations/v4/go/).

## Create an instance

Fetch a [datafile](https://featurevisor.com/docs/building-datafiles/) and create an instance with it:

```go
package main

import (
    "fmt"
    "io"
    "net/http"

    "github.com/featurevisor/featurevisor-go/v4"
)

func main() {
    datafileURL := "https://cdn.example.com/featurevisor-all.json"

    resp, err := http.Get(datafileURL)
    if err != nil {
        panic(err)
    }
    defer resp.Body.Close()
    if resp.StatusCode < 200 || resp.StatusCode >= 300 {
        panic(fmt.Errorf("datafile request failed: %s", resp.Status))
    }

    datafileBytes, err := io.ReadAll(resp.Body)
    if err != nil {
        panic(err)
    }

    var datafileContent featurevisor.DatafileContent
    if err := datafileContent.FromJSON(string(datafileBytes)); err != nil {
        panic(err)
    }

    f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
        Datafile: datafileContent,
    })
    defer f.Close()

    fmt.Println(f.IsEnabled("checkout", featurevisor.Context{"userId": "user-4"}))
}
```

`Datafile` takes parsed `featurevisor.DatafileContent` or a JSON string. Every option is optional, so an instance can start without a datafile and [receive one later](#update-the-datafile):

| Option                              | Sets                             |
| ----------------------------------- | -------------------------------- |
| `Datafile`                          | The datafile to evaluate         |
| `Context`                           | The [instance context](#context) |
| `StickyFeatures`, `StickyVariables` | [Sticky values](#sticky-values)  |
| `LogLevel`, `OnDiagnostic`          | [Diagnostics](#diagnostics)      |
| `Modules`                           | [Modules](#modules)              |

Create one instance and reuse it. On a server that handles many users, give each request a [child instance](#child-instances).

### Concurrency

Evaluations are safe from many goroutines once an instance is set up. A package evaluation's scope is the exception: its conditions answer in one dependency session, so use it only on the goroutine that runs its body. Apply changes, such as `SetDatafile`, `SetContext`, `SetStickyFeatures`, `SetStickyVariables`, `AddModule`, `RemoveModule` and `Close`, from one goroutine at a time, never during evaluations. Module, event and diagnostic callbacks synchronize any state of their own.

## Context

Context is a plain map of [attribute](https://featurevisor.com/docs/attributes/) values. The instance keeps a context of its own, and each evaluation can add to it.

Set it when creating the instance:

```go
f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
    Datafile: datafileContent,
    Context: featurevisor.Context{
        "country": "nl",
    },
})
```

Add to it later with `SetContext`, or replace it by passing `true` as the second argument:

```go
f.SetContext(featurevisor.Context{
    "userId": "user-4",
})

f.SetContext(featurevisor.Context{
    "userId":  "user-2",
    "country": "nl",
}, true)
```

Context passed to an evaluation is merged over the instance context for that call only:

```go
context := featurevisor.Context{
    "userId":  "user-4",
    "country": "nl",
}

f.IsEnabled("checkout", context)
```

`GetContext(nil)` returns the instance context, and `GetContext(featurevisor.Context{"country": "de"})` shows it merged with extra values without storing them.

Dates compare as portable timestamp strings or `time.Time`. Offsets stay within 14 hours, years within 0001 and 9999, and fractions are truncated to milliseconds. The zero `time.Time{}` is a valid instant in the year 0001, not a missing date, so leave an unknown date out or use a nil pointer. `before` and `after` also read a date alone, such as `2026-12-24`, on either side, as midnight UTC of that day. A day that does not exist, such as `2026-02-30`, never matches.

## Check a flag

`IsEnabled` reads a [flag](https://featurevisor.com/docs/flags/). Dutch users have the new `checkout`:

```go
context := featurevisor.Context{
    "userId":  "user-4",
    "country": "nl",
}

if f.IsEnabled("checkout", context) {
    // show the new checkout
}
```

## Get a variation

`GetVariation` returns the [variation](https://featurevisor.com/docs/variations/) of a feature, or `nil` if the feature is disabled or has none:

```go
variation := f.GetVariation("pricing", context)

if variation != nil && *variation == "treatment" {
    // show the new pricing
}
```

For `user-4` it returns `"control"`, and for `user-2` it returns `"treatment"`.

## Get a variable

`GetVariable` reads a [feature variable](https://featurevisor.com/docs/variables/#feature-variables) with a feature key and a variable key. For `user-4`, the `netherlands` rule sets the buy button's label to `"Nu kopen"`:

```go
label := f.GetVariable("buyButton", "label", context)
```

`GetGlobalVariable` reads a [global variable](https://featurevisor.com/docs/variables/#global-variables) instead, since Go has no overloading. `supportEmail` returns `"support-nl@example.com"` for `user-4`:

```go
email := f.GetGlobalVariable("supportEmail", context)
```

Treat returned maps and slices as read only. The SDK can share them with its datafile rather than copy them on every evaluation, so copy a value before changing it, and never change a datafile after passing it to the instance.

### Typed methods

Each typed method returns `nil` when the value has a different type, and never converts it. `GetVariableInteger` returns `nil` for the string `"1"`, and `GetVariableBoolean` returns `nil` for `"true"`.

| Method               | Returns                  |
| -------------------- | ------------------------ |
| `GetVariableBoolean` | `*bool`                  |
| `GetVariableString`  | `*string`                |
| `GetVariableInteger` | `*int`                   |
| `GetVariableDouble`  | `*float64`               |
| `GetVariableArray`   | `[]string`               |
| `GetVariableObject`  | `map[string]interface{}` |
| `GetVariableJSON`    | `interface{}`            |

Each has a global form, such as `GetGlobalVariableString`. For a typed array or object, give the `Into` methods a pointer:

```go
type CheckoutSettings struct {
    Currency       string   `json:"currency"`
    PaymentMethods []string `json:"paymentMethods"`
}

var settings CheckoutSettings
err := f.GetGlobalVariableObjectInto("checkoutSettings", context, &settings)
// {Currency: "EUR", PaymentMethods: [card]}
```

`GetVariableArrayInto` and `GetVariableObjectInto` do the same for feature variables. A context and `OverrideOptions` can come before the pointer.

### Composed variables

Read a [composed global variable](https://featurevisor.com/docs/variables/#compose-values) like any other global variable. For a string `compose` alias, choose the getter for the source's type, such as `GetGlobalVariableString` for an alias of `supportEmail`. It returns what the source's own getter returns, including decoded JSON and `nil`, with no wrapper or copy.

A composition is evaluated in this order:

1. A sticky value for the whole variable, which skips everything after it.
2. Root `conditions`. When they miss, no source is read and no override runs. The result is `disabledValue` when supplied, otherwise `nil`, with reason `conditions_unmet`.
3. The sources, with their own sticky values, the context and modules taking part as usual.
4. The [overrides](https://featurevisor.com/docs/variables/#override-composed-values), which run as they do for any global variable.

Compositions have no `defaultValue` or `useDefaultWhenDisabled`. With no override match, the reason is `variable_composed`, and a match reports `variable_override_rule`, with `VariableOverridePaths` listing every override that changed the value. Only the outer map of a composition is fresh, so treat what it holds as read only.

## Default values

Pass `DefaultVariationValue` or `DefaultVariableValue` in `OverrideOptions` for when an evaluation produces no value, such as a feature missing from the datafile:

```go
label := f.GetVariable("buyButton", "label", context, featurevisor.OverrideOptions{
    DefaultVariableValue:    "Buy",
    DefaultVariableValueSet: true,
})
```

`DefaultVariableValueSet` says a default is given, so `""`, `0`, `false` and `nil` are all valid defaults. `DefaultVariationValue` is a pointer, so any non nil value counts.

A failed variation or variable gives the default too, whatever failed. The detailed evaluation carries it with reason `error`.

## Evaluate everything at once

`GetFeatureEvaluations` evaluates every loaded feature, or only the keys you pass:

```go
evaluations := f.GetFeatureEvaluations(context, []string{
    "checkout",
    "pricing",
    "buyButton",
}, featurevisor.OverrideOptions{})
// checkout:  {Enabled: true}
// pricing:   {Enabled: true, Variation: "control"}
// buyButton: {Enabled: true, Variation: "treatment", Variables: {label: "Nu kopen"}}
```

`GetVariableEvaluations` does the same for global variables:

```go
variables := f.GetVariableEvaluations(context, []string{
    "supportEmail",
    "checkoutSettings",
}, featurevisor.OverrideOptions{})
```

Pass `nil` as the keys to evaluate them all. To see what is loaded without evaluating anything:

- `GetFeatureKeys()` lists every feature in the datafile, enabled or not.
- `GetGlobalVariableKeys()` lists global variables, and `GetVariableKeys("buyButton")` lists that feature's variables.
- `HasVariations("pricing")` is `true` when a feature has variations, and `false` for an unknown feature.

### Hand results from server to client

Both results have the shape [sticky values](#sticky-values) take. A server can evaluate once per request and pass the results to its client, so the first render matches what the server saw. The JavaScript SDK's [sticky values](https://featurevisor.com/docs/sdks/javascript/#hand-results-from-server-to-client) read them in a browser.

## Sticky values

Sticky values take precedence over the datafile. Use them to keep a user's result fixed, to answer before a datafile has loaded, or in unit tests:

```go
treatment := featurevisor.VariationValue("treatment")

f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
    StickyFeatures: &featurevisor.StickyFeatures{
        "checkout": {Enabled: true},
        "pricing":  {Enabled: true, Variation: &treatment},
    },
    StickyVariables: &featurevisor.StickyVariables{
        "supportEmail": "support@example.com",
    },
})
```

A sticky feature can also set `Variables`. Change sticky values later with `SetStickyFeatures` and `SetStickyVariables`. Both merge by default, and replace the whole map when the second argument is `true`:

```go
f.SetStickyFeatures(featurevisor.StickyFeatures{
    "checkout": {Enabled: false},
}, true)
```

Treat sticky maps as read only once given to an instance, and change them only through these methods.

## Update the datafile

`SetDatafile` gives the instance a newer datafile, parsed or as a JSON string:

```go
accepted := f.SetDatafile(datafileContent)
```

It returns `true` when the datafile is accepted, even if nothing changed, and `false` when it is rejected or the instance is closed. A rejected datafile leaves the previous one in place and is reported through [diagnostics](#diagnostics).

### Merge or replace

By default, the new datafile is merged into the current one:

- Its features, segments and global variables replace those with the same keys.
- Definitions it does not contain are kept.
- Its `Revision`, `SchemaVersion` and `FeaturevisorVersion` are taken.

Pass `true` to replace the current datafile entirely. Do this when refreshing a complete datafile, so definitions removed from it do not linger:

```go
f.SetDatafile(datafileContent, true)
```

Merging is what lets one instance hold datafiles for several [targets](https://featurevisor.com/docs/targets/), loaded as each part of the application needs them. See [Loading datafiles on demand](https://featurevisor.com/docs/use-cases/on-demand-datafiles/).

### Refresh on an interval

Fetch the datafile again every few minutes, from one goroutine:

```go
func refreshDatafile(f *featurevisor.Featurevisor, datafileURL string, stop <-chan struct{}) {
    client := &http.Client{Timeout: 10 * time.Second}
    ticker := time.NewTicker(5 * time.Minute)
    defer ticker.Stop()

    for {
        select {
        case <-stop:
            return
        case <-ticker.C:
            resp, err := client.Get(datafileURL)
            if err != nil {
                continue
            }
            datafileBytes, err := io.ReadAll(resp.Body)
            resp.Body.Close()
            if err != nil || resp.StatusCode != http.StatusOK {
                continue
            }

            f.SetDatafile(string(datafileBytes), true)
        }
    }
}
```

A failed fetch keeps the previous datafile. `SetDatafile` does not panic for an invalid datafile, it reports it through diagnostics. Close `stop` when you stop, since `Close()` does not stop your goroutines. Each accepted update emits [`datafile_set`](#datafile-set).

## Child instances

A server handles many users at once, so give each request a child with its own context:

```go
child := f.Spawn(featurevisor.Context{
    "userId":  "user-4",
    "country": "nl",
})

child.IsEnabled("checkout")
```

- The child copies the parent's context keys when it is spawned, and its own values win. Keys the parent adds later still reach it.
- Sticky values are not inherited. Pass `featurevisor.SpawnOptions{StickyFeatures: ...}` after the context when the child needs some.
- A child has the parent's evaluation methods, plus `GetContext`, `SetContext`, `SetStickyFeatures`, `SetStickyVariables`, `On` and `Close`.
- `Close()` removes the child's listeners, including the ones it registered on its parent.

## Events

`On` subscribes to an event and returns a function that unsubscribes.

### `datafile_set`

Emitted for every accepted datafile:

```go
unsubscribe := f.On(featurevisor.EventNameDatafileSet, func(details featurevisor.EventDetails) {
    revision := details["revision"]
    previousRevision := details["previousRevision"]
    revisionChanged := details["revisionChanged"]
    replaced := details["replaced"]
    features := details["features"]
    variables := details["variables"]
    segments := details["segments"]

    // evaluate the listed features and variables again
})

unsubscribe()
```

`replaced` says whether the datafile replaced the previous one or merged into it. `features` and `variables` list the keys whose results may have changed: those added, updated or removed, and those that depend on them through conditions, segments and composition sources, however indirectly. Evaluate those again and you have everything that changed.

`segments` lists the segments whose definitions were added, changed or, on a replace, removed. If a new datafile has the `netherlands` segment take Belgium too, `segments` is `[]string{"netherlands"}`, and `features` and `variables` include `checkout` and `supportEmail`, whose conditions read it. The first datafile lists every feature, global variable and segment. `sections` lists the changed entries of each [datafile section](#read-the-datafile-from-a-module), such as `schemas`.

### `context_set`

Emitted by `SetContext`:

```go
f.On(featurevisor.EventNameContextSet, func(details featurevisor.EventDetails) {
    context := details["context"] // the new instance context
    keys := details["keys"]       // the top level keys whose values changed
})
```

`keys` compares values, so a key set again to the value it already holds is not listed. Starting from the instance context `{"userId": "user-4", "country": "nl"}`:

```go
f.SetContext(featurevisor.Context{
    "country": "de",
})
// keys: []string{"country"}

f.SetContext(featurevisor.Context{
    "country": "de",
    "plan":    "paid",
})
// keys: []string{"plan"}

f.SetContext(featurevisor.Context{
    "userId":  "user-4",
    "country": "de",
}, true)
// keys: []string{"plan"}
```

A replace also lists the keys it removed, as `plan` above. Maps and slices compare item by item, and numbers by value, so `30` and `30.0` are the same, but a map or slice given again as the same one counts as changed, since it may have been changed in place.

### `sticky_features_set`

Emitted by `SetStickyFeatures`, with `features`, every feature that had a sticky value before the call or has one after it, and `replaced`:

```go
f.On(featurevisor.EventNameStickyFeaturesSet, func(details featurevisor.EventDetails) {
    features := details["features"]
})
```

### `sticky_variables_set`

Emitted by `SetStickyVariables`, with `variables` and `replaced`:

```go
f.On(featurevisor.EventNameStickyVariablesSet, func(details featurevisor.EventDetails) {
    variables := details["variables"]
})
```

### `error`

Emitted for every diagnostic at `error`:

```go
f.On(featurevisor.EventNameError, func(details featurevisor.EventDetails) {
    diagnostic := details["diagnostic"]
})
```

## Diagnostics

The SDK reports what happens during evaluation as diagnostics, at one of five levels: `fatal`, `error`, `warn`, `info` and `debug`. By default, those at `info` and above go to the console with a `[Featurevisor]` prefix.

`debug` shows how each value was evaluated, which helps when a result surprises you. Set the level when creating the instance, or later:

```go
logLevel := featurevisor.LogLevelDebug

f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
    LogLevel: &logLevel,
})

f.SetLogLevel(featurevisor.LogLevelWarn)
```

The Go SDK does not report `condition_read_missing`, the optional `debug` diagnostic for a comparison that [reads its other side](https://featurevisor.com/docs/conditions/#compare-with-another-value) and finds nothing on one side.

To send diagnostics somewhere other than the console, pass a handler:

```go
f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
    OnDiagnostic: func(diagnostic featurevisor.FeaturevisorDiagnostic) {
        // send diagnostic.Level, Code, Message and Details to your observability system
    },
})
```

Every diagnostic has `Level`, `Code`, `Message` and a `Details` map. Values about an evaluation, such as `featureKey`, `variableKey`, `reason` and `evaluation`, are in `Details`. `Module`, `ModuleName` and `OriginalError` say where an error came from, when known. A handler that panics stops neither other handlers nor evaluations.

### Evaluation errors

`conditions_parse_error` is an `error` diagnostic for malformed stringified conditions. It fires once per selector per datafile load, on first read for v4 datafiles and during `SetDatafile` for v3 datafiles. Its `Details` contain `conditions` with the raw string, `entityType` and `entityKey`.

Replacing an entity, either in a full replacement or a partial merge, allows its diagnostic to fire again. Retained entities do not repeat it.

The whole malformed selector evaluates to `false`, even under `not`, while other entities keep working and `SetDatafile` returns `true` for an otherwise valid datafile. A malformed root gate is unmet and reports `conditions_unmet`.

`condition_unsupported` is a `warn` diagnostic for conditions written for a newer release than the SDK, such as an operator or a `valueFrom` source it does not know. Its `Details` contain `entityType`, `entityKey`, `construct`, naming what the SDK did not know, and the datafile's `featurevisorVersion`. It fires once per definition and datafile, and a package's conditions, such as a schema's, report it too. The whole conditions block that holds the construct evaluates to `false`, even under `not`, as a parse failure does. Upgrade the SDK, or keep the construct out of the datafile with [`engines`](https://featurevisor.com/docs/targets/#applications-on-older-sdks) on its target.

Dependency cycles, and chains of more than 256 dependencies, fail the whole evaluation with reason `error`. SDK evaluation errors return the ordinary false or nil result, and other entities keep working.

## Evaluation details

The `Evaluate` methods return how a value was reached, not only the value:

```go
f.EvaluateFlag("checkout", context)
f.EvaluateVariation("pricing", context)
f.EvaluateVariable("buyButton", "label", context)
f.EvaluateGlobalVariable("supportEmail", context)
```

For `user-4`, `EvaluateFlag` returns an `Evaluation` with these fields set:

| Field         | Value               |
| ------------- | ------------------- |
| `Type`        | `"flag"`            |
| `Key`         | `"checkout"`        |
| `FeatureKey`  | `"checkout"`        |
| `Reason`      | `"rule"`            |
| `BucketKey`   | `"user-4.checkout"` |
| `BucketValue` | `89312`             |
| `RuleKey`     | `"netherlands"`     |
| `Enabled`     | `true`              |

Every evaluation has a `Type`, a `Key` and a `Reason`. `Key` names what was read: the feature's key for flags, variations and a feature's variables, the feature a [module](#modules) redirected to when it changed `FeatureKey`, and a global variable's own key. The others are set only when they apply, and nil otherwise:

- `FeatureKey`, an empty string for global variables
- `BucketKey` and `BucketValue`, from 0 to 100,000, and the `RuleKey` that matched
- `Enabled`, `Variation` and `VariationValue`
- `VariableKey`, `VariableValue`, `VariableSchema` and `GlobalVariable`
- `VariableOverrideKey` and `VariableOverrideIndex` when a keyed override matched, and `VariableOverridePath` for a nested one
- `VariableOverridePaths`, every override path matched in order, for [accumulating overrides](https://featurevisor.com/docs/mutations/#accumulate-overrides). The singular fields describe the last match
- `Conditions` when a [root gate](https://featurevisor.com/docs/conditions/) stopped the evaluation, and `Force` with `ForceIndex` when a force entry decided it
- `StickyFeature` when a sticky value supplied the result
- `Error` when evaluation failed
- `Details`, a package's own answer, in an evaluation whose `Type` is the package's, such as a [schema](#schemas) validation's

### Evaluation reasons

[Test specs](https://featurevisor.com/docs/testing/) can assert them.

| Reason                        | Meaning                                                                          |
| ----------------------------- | -------------------------------------------------------------------------------- |
| `feature_not_found`           | The feature is not in the datafile                                               |
| `disabled`                    | The feature is disabled                                                          |
| `no_variations`               | A variation was requested from a feature without variations                      |
| `variation_disabled`          | A disabled feature returned its `disabledVariationValue`                         |
| `variable_not_found`          | The feature variable or global variable is not in the datafile                   |
| `variable_default`            | The variable returned its default value                                          |
| `variable_composed`           | A global variable read its composition sources with no override match            |
| `variable_disabled`           | A disabled feature returned the variable's disabled value                        |
| `variable_override_variation` | A feature variable override matched inside a variation                           |
| `variable_override_rule`      | A feature variable override or global variable override matched                  |
| `conditions_unmet`            | Root conditions did not match. See `Conditions`                                  |
| `no_match`                    | No rule, allocation or variation matched, or the bucket fell outside the rollout |
| `forced`                      | A `force` entry supplied the result                                              |
| `sticky`                      | A sticky value supplied the result                                               |
| `rule`                        | A matching rule supplied the result                                              |
| `allocated`                   | Bucketing allocated the result                                                   |
| `error`                       | Evaluation failed. See `Error`                                                   |

## Modules

A module hooks into evaluation. It can change the context before an evaluation, change the result after it, see every result the caller gets, or decide how users are bucketed. Every part is optional:

```go
auditModule := &featurevisor.FeaturevisorModule{
    Name: "audit",

    Setup: func(api featurevisor.FeaturevisorModuleApi) {
        api.ReportDiagnostic(featurevisor.FeaturevisorModuleReportedDiagnostic{
            Level:   featurevisor.LogLevelInfo,
            Code:    "module_ready",
            Message: "Ready for revision " + api.GetRevision(),
        })
    },

    BeforeEvaluation: func(options featurevisor.EvaluateOptions) featurevisor.EvaluateOptions {
        // Type, FeatureKey, VariableKey and Context
        context := featurevisor.Context{}
        for key, value := range options.Context {
            context[key] = value
        }
        context["plan"] = "paid"
        options.Context = context
        return options
    },

    AfterEvaluation: func(evaluation featurevisor.Evaluation, options featurevisor.EvaluateOptions) featurevisor.Evaluation {
        if evaluation.Type == featurevisor.EvaluationTypeFlag && evaluation.Reason == "rule" {
            // change the result
        }
        return evaluation
    },

    ObserveEvaluation: func(evaluation featurevisor.Evaluation, options featurevisor.ObserveEvaluationOptions) {
        // count evaluation.Type, Key and Reason, and options.Source
    },

    BucketKey: func(options featurevisor.ConfigureBucketKeyOptions) featurevisor.BucketKey {
        return options.BucketKey
    },

    BucketValue: func(options featurevisor.ConfigureBucketValueOptions) featurevisor.BucketValue {
        // between 0 and 100,000
        return options.BucketValue
    },

    Close: func() {
        // clean up when the instance closes
    },
}
```

Every evaluation runs four phases, once each: every module's `BeforeEvaluation` in registration order, the evaluation itself, every module's `AfterEvaluation`, then every module's `ObserveEvaluation`. That holds for flags, variations, both kinds of variable and a package's evaluations, such as a [schema](#schemas) validation, whose `Type` is `schema` and whose `Key` is the schema's, with no `FeatureKey`. A variable evaluation without a `FeatureKey` is a global one. Check `Type` before reading or changing the rest.

- `BeforeEvaluation` can change the options by returning them changed, with a new `Context` map when it changes the context, as above, never by writing into the map it gets: one call's evaluations may share a context. When one module panics, none of the phase's changes apply, and the evaluation fails with reason `error`, named as asked. One that returns no options, the zero `EvaluateOptions`, fails the evaluation as a panic does, naming the module.
- `AfterEvaluation` can replace the result by returning a changed copy, never by writing into the maps or slices of the one it gets, since a package may share its `Details` between evaluations. A new evaluation without a `Key` gets the evaluation's. It runs only for an evaluation that completes, so it never gets one that failed, in a module's phase or while evaluating, such as when a module's `BucketKey` panics, though the call's default still applies to that one. One that returns the zero `Evaluation` fails the evaluation.
- `ObserveEvaluation` sees what the caller gets, errors included, once the evaluation and its dependencies are done. `options.Source` is `EvaluationSourceApplication`, `EvaluationSourceDependency` for a read another evaluation asked for, or `EvaluationSourceBulk` for the reads `GetFeatureEvaluations` and `GetVariableEvaluations` make, and `options.Context` is the context after every `BeforeEvaluation`. The evaluation and the context are the caller's own and shared: keep them, and read them from any goroutine, but never change them. A panic in it changes nothing and is reported once per module and datafile as `module_observer_error`, at `error`. Set it before adding the module. An observer that calls a getter observes that read too, so guard against reading again from inside it.

The before evaluation and after evaluation phases each use the module membership at the start of that phase, and the bucket key and bucket value phases each use their own. Adding or removing a module during a phase does not change the iteration already in progress.

`ObserveEvaluation` is read when a module is added, so one set on the module afterwards never runs: remove the module and add it again instead. The other hooks are read from the module on every evaluation, so set every hook before adding it.

A panic in a module's code fails the evaluation in any phase, whatever it carries. Only what Go cannot recover passes through, such as `runtime.Goexit` and a fatal runtime error.

If `Setup` panics, the module is not registered. The SDK removes the diagnostic subscriptions it made, reports `module_setup_error`, and calls its `Close` if it has one.

### Dependency evaluations

[Conditions](https://featurevisor.com/docs/conditions/) and [composition members](https://featurevisor.com/docs/variables/#compose-values) are evaluated through modules too. Their options include `DependencyOf`, naming the requesting evaluation by `Type`, `FeatureKey` and `VariableKey`. `DependencyPurpose` is `condition` for an eligibility check and `composition` for a consumed member value. Direct calls have neither.

When tracking consumed evaluations, skip eligibility checks, not every read with `DependencyOf`, since a variation read through a composition can be an experiment exposure. Within one call, repeated reads with the same inputs and purpose are memoized, so callbacks can run fewer times than there are reads. Return the same result for the same input during one evaluation, and pass values that change through the context. A context of more than 10,000 values, or one holding a value the SDK cannot copy, such as a function, is not memoized, so its repeated reads run every phase each time. It is not memoized either when the datafile, the context or the sticky values change while a read is evaluated, on another goroutine or from a callback such as a module's. A dependency is then evaluated, and so seen by modules, twice. The answers are always right.

A dependency is observed as an evaluation of its own, with `EvaluationSourceDependency`, before the evaluation that asked for it, and once for each evaluation that reads it, since a module may answer it differently for each. One that fails is not observed, since its failure fails the evaluation that asked for it.

### Register a module

Pass modules when creating the instance, or add them later:

```go
f := featurevisor.CreateFeaturevisor(featurevisor.FeaturevisorOptions{
    Modules: []*featurevisor.FeaturevisorModule{auditModule},
})

remove := f.AddModule(trackingModule)

// later
remove()
f.RemoveModule("audit")
```

### Read the datafile from a module

A package, such as [schemas](#schemas), reads the datafile through the API `Setup` receives:

- `GetGeneration()` counts what evaluations read: the number grows with every new datafile, context, sticky value and module, before any listener hears of the change. A package that keeps what it worked out keeps this number beside it, and works it out again once the number is another.
- `GetEntry(section, key)` returns an entry of a section, a top level key besides Featurevisor's own whose value is an object, such as `schemas`. Treat it as read only. `GetEntryKeys(section)` lists a section's keys.
- `MatchConditions(conditions, context, options)` answers the package's own conditions with the instance's engine, segments and feature leaves included. `MatchConditionsOptions.Readers` answer leaves only the package knows, such as `input`. [`valueFrom`](https://featurevisor.com/docs/conditions/#compare-with-another-value) reads either side from them, `{"input": "email"}`, or from the context and variables as any comparison does, so an attribute compares with a field, and a field with a global variable. A condition that cannot be answered does not match and reports `condition_match_error` or `evaluation_error`, and one the SDK does not know reports `condition_unsupported`.
- `Evaluate(PackageEvaluationRequest{Type, Key, Context}, callback)` answers for the package's own entry as a getter answers for a flag, through every phase. Every module's `BeforeEvaluation` runs first, with `Type` and `Key` naming the entry, and the conditions the callback answers with `scope.MatchConditions(conditions, readers)` read the context the modules leave, in one dependency session. The callback returns a `PackageAnswer{Reason, Details}`, or an error to fail. The SDK builds an `Evaluation` named by the request's `Type` and `Key`, whatever a module's options say, runs `AfterEvaluation` on it, hands it to observers and returns it, so build the package's result from what comes back. `scope.Context` is shared with the evaluation, so never change it.
- A panic in any phase, an error the callback returns, or a condition that cannot be answered, such as a dependency cycle, answers reason `error` with the `Error` and one `evaluation_error` [diagnostic](#diagnostics). Once a condition has failed, every later one does not match and `scope.Err()` returns the failure, so the callback can stop. The answer is `error` whatever it returns then, and so is one with no reason, or one answering `error` instead of returning the error.
- `scope.Read(source)` gives what a condition's `valueFrom` reads, in the same session and with the entry as what asked for it: an attribute as `{"attribute": "country"}`, or a global variable, or a feature's variable with `feature`, with its `path`. It says `false` for a source with no value, which differs from a null one. A read that fails, such as a variable that reads itself, fails the whole of `Evaluate`, and only itself in `Read`, as a condition does.
- `Read(PackageEvaluationRequest{Type, Key, Context}, body)` reads the entry without answering for it, such as describing a form field: `BeforeEvaluation` and the scope as `Evaluate` has them, but no `AfterEvaluation` and nothing observed. A condition that fails there fails only itself. `Read` is what `Evaluate` was before 4.3.0.

Feature and variable leaves reach modules as dependencies, with `DependencyOf` naming the package's entry. A module with no evaluation callbacks, such as a package's, costs evaluations nothing.

Package evaluations are experimental, so this API may change in a minor release.

## Schemas

The schemas package validates data against the [schemas](https://featurevisor.com/docs/schemas/#validate-application-data) your datafiles deliver, with the instance you already have, and the same rules, messages and conditions as `@featurevisor/schemas` in JavaScript. A schema's handle takes the place of a Standard Schema here, so form libraries and routers in Go validate with its `Validate`, `IsValid` and `Parse`.

The package is experimental, so a minor release can change its API. [What stays the same](https://featurevisor.com/docs/schemas/#what-stays-the-same) lists what only a major release changes.

The examples validate `signUp` as [Test the rules](https://featurevisor.com/docs/schemas/mutations/#test-the-rules) shows it whole. It words a few issues itself and gives no field a title. Where an example reads annotations or choices, it adds those of [Schema annotations](https://featurevisor.com/docs/schemas/annotations/), and says so.

### Create a schemas instance

The schemas package is a separate Go module, released with the same version as the SDK and supporting Go 1.21 like it:

```bash
go get github.com/featurevisor/featurevisor-go/schemas/v4
```

Create it from the SDK instance. Call it `s`, as the SDK instance is `f`:

```go
import (
    featurevisor "github.com/featurevisor/featurevisor-go/v4"
    "github.com/featurevisor/featurevisor-go/schemas/v4"
)

s := schemas.New(f)
```

It holds no copy of the schemas. Every call reads the datafile `f` has now, so a [new datafile](#update-the-datafile) applies at the next validation. Validate once `f` has its datafile, as you would evaluate flags. Compiled schemas are kept until a datafile changes them, and an instance and its handles are safe to use from many goroutines. The maps and slices a handle gives, such as its annotations and choices, are shared by every caller, so never change them.

### Validate a value

```go
value := map[string]any{
    "email":        "user-1@example.com",
    "confirmEmail": "user-1@example.com",
    "displayName":  "A",
    "country":      "nl",
    "accountType":  "personal",
}

result := s.Validate("signUp", value)

if !result.Valid() {
    // show result.Issues beside the form's fields
} else {
    // send or store result.Value
}
```

- `s.Validate(key, value)` returns a `schemas.Result` with its `Issues` and its `Value`. It never coerces, fills defaults or strips keys the schema allows.
- `Value` is [what was checked](https://featurevisor.com/docs/schemas/#send-what-was-checked), the value as the rules [read it](https://featurevisor.com/docs/schemas/#read-what-people-enter): without what is empty or left out, and with text trimmed. A value they read as it is comes back as it was given, a request struct included. One they change comes back as the maps and slices the package works with, and the value you gave never changes. A result with issues holds the value you gave.
- `s.IsValid(key, value)` returns a boolean, where you need no value back.
- `s.Parse(key, value)` returns that same `Value`, or a `*schemas.Error`, for a handler that wants a value or a stop.
- `schemas.ParseAs[SignUp](handle, value)` validates as `Parse` does, then decodes the value `Parse` answers with, never the input, into your own type through `encoding/json`. It returns the `*schemas.Error` when the value fails, and a `*schemas.DecodeError` when it passes and does not fit the type, so a handler never casts a map that is a struct on one request and a map on the next.
- All of them take `schemas.ValidateOptions{Context: ...}` last, merged over the instance's context, for the [conditions](https://featurevisor.com/docs/schemas/mutations/#read-the-context) a schema's rules read.
- A validation runs as the schema's own evaluation, through every [module](#modules) phase, with `Type` `schema` and the schema's `Key`. Context a module adds reaches every condition, as it does for flags. Its `Reason` is `valid`, `invalid` or `schema_not_found`, and its `Details` a `schemas.EvaluationDetails`: `Valid`, the schema's `Hash` and each issue by `Path`, `Code` and `Mutation`, never a value or a message. The validation follows what `AfterEvaluation` returns: `valid` passes the value, and `error`, or `invalid` with no issues, fails it closed with one `refineError`. A condition that fails, such as one reading a dependency cycle, fails the value closed too. Describing a field, its constraints and choices, is a read that nothing observes.
- `s.Keys()` lists the schemas the datafile has, in name order by code point, and `s.Has(key)` says whether it has one.

A result writes the JSON Standard Schema does: `{"value": ...}` when it passes and `{"issues": [...]}` when it fails, and nothing else.

A key the datafile does not have [fails closed](https://featurevisor.com/docs/schemas/#when-validation-fails-closed): every value fails, with one `schemaNotFound` issue, and a `schema_not_found` [diagnostic](#diagnostics) at `warn`, once per key. A target that forgot to deliver a schema is noticed rather than letting everything through. A field the schema lacks gives the same issue, with its `field`, but no diagnostic, since the schema is there.

A `*schemas.Error` has the schema's key in `Schema`, its `Issues`, and `Flattened()`, the issues by field, so one handler answers every bad request, as [Validate on the server](#validate-on-the-server) shows.

### Read the issues

Every issue has a `Message`, a `Path` of object keys and slice indices, the `Code` of the rule that failed, its `Params`, and the `Schema` validated. It writes the JSON JavaScript's issue does:

```json
{
  "message": "Use at least 2 characters",
  "path": ["displayName"],
  "code": "minLength",
  "params": { "minLength": 2, "length": 1 },
  "schema": "signUp"
}
```

A validation's evaluation shares each issue's `Path` slice with the modules that see it, so never change one. `issue.Field()` gives the path as a form names a field, such as `items.0.name`.

Validation reports every issue it finds, so a form can mark every field at once. This message is the schema's own, from its [messages](https://featurevisor.com/docs/schemas/#word-the-issues). An issue the schema does not word has a default message in English. It names the path and what it found, such as `Value at "displayName" must be at most 40 characters long (got 41).`, or the field's [title](https://featurevisor.com/docs/schemas/annotations/#title-the-fields) where it has one, `Display name must be at most 40 characters long.`, with the title in `Params["title"]` too. An issue whose rule a [mutation](https://featurevisor.com/docs/schemas/mutations/) set names that in `Mutation`, which is empty when none did and left out of the JSON.

| Code                                   | Raised when                                                                          | Params                                                                                                      |
| -------------------------------------- | ------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------- |
| `type`                                 | The value has another type                                                           | `type`, `received`                                                                                          |
| `const`, `enum`                        | The value is not one allowed                                                         | `const`, or `options` and `titles`, or `optionSource`                                                       |
| `minimum`, `maximum`                   | A number is out of range                                                             | The limit and `value`                                                                                       |
| `exclusiveMinimum`, `exclusiveMaximum` | A number is at or past a limit it must stay within                                   | The limit and `value`                                                                                       |
| `multipleOf`                           | An integer is not a whole multiple                                                   | `multipleOf` and `value`                                                                                    |
| `minLength`, `maxLength`               | A string is too short or too long                                                    | The limit and `length`                                                                                      |
| `pattern`, `format`                    | A string has the wrong shape                                                         | `pattern` or `format`                                                                                       |
| `minItems`, `maxItems`                 | A slice has too few or too many items                                                | The limit and `count`                                                                                       |
| `uniqueItems`                          | A slice repeats an item                                                              | `index` of the first repeat                                                                                 |
| `required`, `additionalProperties`     | A key is missing, or there is one it does not allow                                  | `key`, and `dependentOn`, the key that [brings it](https://featurevisor.com/docs/schemas/#require-keys-together) |
| `oneOf`                                | No branch matches, or more than one does                                             | `matches`                                                                                                   |
| `refine`                               | An `issues` entry matches, or a [check in code](#check-in-code) fails                | `refine`, the entry's key, and the entry's own `params`                                                     |
| `refineError`                          | A check in code fails, a limit has no value, or the schema itself cannot be applied | `refine`, for a check in code                                                                               |
| `schemaNotFound`                       | The datafile has no such schema or field                                             | `schema`, and `field`                                                                                       |

Each code is a constant too, such as `schemas.CodeRequired`, and each kind a field renders as, such as `schemas.RenderAsSelect`. Where several keys bring a `required` issue, the first by name, in order of code points, is named. An item of a list without a title of its own takes the list's in its `Params["title"]` and its default message, the nearest list's where lists nest, in a whole value, a field's handle and a check's issue alike. A row's own fields keep their own, or none.

A `required` issue's path is the missing key's, and an `additionalProperties` issue's is the extra key's, so a form shows both beside the field they are about.

`schemas.FlattenIssues` groups the messages by field, in the shape of Zod's `flattenError`, for showing them without a form library. `result.Flattened()` does the same for a result's own issues:

```go
schemas.FlattenIssues(result.Issues)
// {"formErrors": [], "fieldErrors": {"displayName": ["Use at least 2 characters"]}}
```

Validation promises no order. `schemas.OrderIssues` sorts issues as people read the form, by a handle's fields in their [order](#read-annotations), for a summary at the top or for focusing the first field with one. It returns a new list, and issues at one place keep the order they came in:

```go
ordered := schemas.OrderIssues(result.Issues, s.Get("signUp"))

first := ordered[0].Field()
```

Both take any `schemas.Issue`, so one your server answers with, under a code of its own, goes beside its field like the rest. A server often adds issues of its own, such as "That email is registered" from a unique index. Build one as a struct literal, and put it with the schema's issues:

```go
taken := schemas.Issue{Path: []any{"email"}, Code: "taken", Message: "That email is registered"}

issues := append([]schemas.Issue{taken}, result.Issues...)
flattened := schemas.FlattenIssues(schemas.OrderIssues(issues, signUp.WithInput(value)))
```

`issue.Field()`, `FieldConstraints.Attributes()`, `CheckInfo.Read(path)`, `Result.Flattened()` and `Option.Title()` are this SDK's conveniences, which JavaScript does not have.

### Get a handle

A handle is one schema as a value your code holds: it validates, and describes the schema's fields, constraints, choices and annotations for a form. `s.Get(key)` gives one:

```go
signUp := s.Get("signUp")

result := signUp.Validate(value)
// the same result as s.Validate("signUp", value)
```

A handle is stable and reads the current datafile whenever it is used. `s.Get(key)` answers the same handle for the same key, so keep one for the life of the application. A handle with options, as [Choose the messages](#choose-the-messages) gives, is made again on every call.

| Member                                         | What it is                                                                                                                 |
| ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `Validate`, `IsValid`, `Parse`                 | As on `s`, without the key                                                                                                 |
| `ValidateContext`                              | Validation with your [checks in code](#check-in-code), under a `context.Context`                                           |
| `Field(path)`                                  | The handle of one field, such as `Field("displayName")`                                                                    |
| `Fields()`                                     | An object's fields' handles, in [order](#read-annotations), each with its `Name()`                                         |
| `Constraints()`, `FieldConstraints()`          | HTML validation attributes, `FieldConstraints()` by field path, [below](#read-constraints-and-choices)                     |
| `Options()`, `FieldOptions()`, `Option(value)` | Its choices, `FieldOptions()` by field path, and one choice by value                                                       |
| `RenderAs()`                                   | What its rules say the field renders as, such as `schemas.RenderAsSelect`                                                  |
| `Annotations()`                                | Its [annotations](#read-annotations)                                                                                       |
| `StartingValues(saved)`                        | The values [a form starts with](#start-a-form)                                                                             |
| `FromFormData(data)`                           | A value read from [form data](#read-form-data)                                                                             |
| `WithInput(input)`                             | The same handle with an [input](#follow-the-values-typed-so-far), such as the values typed so far                          |
| `Excluded()`                                   | Whether the field [does not apply](#leave-out-what-does-not-apply) now                                                     |
| `Payload()`                                    | With an input, that input [as the rules read it](#leave-out-what-does-not-apply)                                           |
| `Progress()`                                   | The fields required now, and those [without a value](#show-what-is-left)                                                   |
| `Reads()`                                      | The fields its rules and checks in code read                                                                               |
| `Dependents(path)`                             | The fields to [validate again](#validate-again-at-the-right-time) when one changes                                         |
| `Version()`                                    | Text that changes when the same value could [validate otherwise](#validate-again-at-the-right-time)                        |
| `Subscribe(listener)`                          | A call when `Version()` [changes](#listen-for-changes)                                                                     |
| `Hash()`                                       | Text the build writes, which changes with the schema or what its conditions read                                           |
| `Key()`, `Path()`, `Name()`                    | The schema's key, and the field's path and own name                                                                        |

`Field` takes a field name as form libraries write it: `address.city`, `items.0.name` or `items[0].name`, and `items[].name` for every item alike. A key a path would read otherwise, one that holds a dot or a bracket, is empty or `*`, or is digits that read as an index, is quoted in brackets, `labels["member.joined"]`, and every path the package writes, such as an issue's `Params["field"]`, flattened keys, `Reads()`, `Dependents`, progress, constraints and form messages, writes it so. It follows references, and goes into a nullable object and the [branches one field tells apart](https://featurevisor.com/docs/schemas/#tell-objects-apart). It stops at any other `oneOf`. A field's handle reports issues with paths relative to the field, and a path the schema lacks fails closed with `schemaNotFound`.

A field of a view, such as `signUp.WithInput(values).Field("confirmPassword")`, runs the `issues` entries of the objects around it that are about it: an entry whose `path` is the field, or lies inside it, judges the view's whole input with the value in the field's place, and reports at a path that starts at the field. An entry about another field reports nothing there. A field handle outside a view has no input to judge one on. `WithInput` on a field of a view keeps the view's whole input and places the value at the field, so the mutations around it still see the rest.

A handle outside a view applies the mutations whose conditions read no input, answered with the instance's context, so `Constraints()` and `Fields()` follow a `country` the context holds.

Form libraries validate an empty field by passing no value, as JavaScript's `undefined` is, and a field's handle reads `nil` as a missing field. Go's `nil` is also JSON `null`, so a field that says `blank: value` reads a `null` given to it alone as missing too, where the other SDKs report its `type`. `signUp.Field("taxId").Validate(nil)` passes, and `signUp.Field("displayName").Validate(nil)` reports `required`, since `signUp` requires a display name. `required` holds for every key it lists, whether or not `properties` lists it. A `type` the package does not know fails every value with a `type` issue.

Before the datafile has arrived, or when its target does not deliver the schema, `Hash()` is an empty string, so a form can wait for it. A schema's own hash is never empty.

### Read constraints and choices

`Constraints()` gives a `schemas.FieldConstraints`, named after HTML attributes, so a template can print them:

```go
signUp.FieldConstraints()
// displayName: {Required: true, MinLength: 2, MaxLength: 40}
// email: {Required: true}
// password: {MinLength: 8}
// country: {Required: true}
// taxId: {}
// invites: {Multiple: true}, and so on for the other fields

signUp.Field("displayName").Constraints()
// {Required: true, MinLength: 2, MaxLength: 40}

signUp.Field("displayName").Constraints().Attributes()
// map[maxlength:40 minlength:2 required:true]
```

- `Required`, when the key is required, so an input left empty fails
- `MinLength` and `MaxLength`, from the same rules on a string, as `*int` that is `nil` when unset
- `Min` and `Max`, from a number's limits, so an `integer` with `exclusiveMinimum: 0` has `Min` of 1
- `Step`, for an `integer`: its `multipleOf`, or 1. A `number` has none, and a number input without one takes whole steps, so write `step="any"` before the attributes
- `Multiple`, for a slice, such as a multiple select, with `MinItems` and `MaxItems` from its limits, so an add button can stop at the limit and a counter say "3 of 20"

An input left empty fails only some fields. A nullable field reads it as `nil`, an unchecked box as `false` and a slice with nothing chosen as an empty slice, so those leave `Required` out. `pattern` is left out too, since browsers compile patterns their own way, and validation still checks it.

`Options()` lists a field's choices in the order of its rules, each with what its [annotations](https://featurevisor.com/docs/schemas/annotations/#label-the-choices) say, and `Option(value)` finds one, for showing a value saved earlier. With the choices that [Give choices their own fields](https://featurevisor.com/docs/schemas/annotations/#give-choices-their-own-fields) gives `country`:

```go
country := signUp.Field("country")

country.Options()
// {value: nl, title: Netherlands, flag: nl, region: benelux}
// {value: de, title: Germany, flag: de, region: dach}
// {value: be, title: Belgium, hidden: true}

option, _ := country.Option("nl")
option.Title() // "Netherlands"

_, found := country.Option("fr") // false
```

A field without choices has none, and a schema the datafile lacks has no constraints and no choices, so a form renders before its datafile arrives. An option writes its fields as JSON members, with its `value`.

`RenderAs()` answers the switch every generic form writes, from the field's rules alone:

| `RenderAs()`                                | From                                              |
| ------------------------------------------- | ------------------------------------------------- |
| `RenderAsText`                              | `type: string`, or a nullable one                 |
| `RenderAsDate`, `RenderAsDateTime`          | A string with that `format`                       |
| `RenderAsVersion`                           | A string with `format: semver`                    |
| `RenderAsNumber`                            | `type: integer` or `type: number`                 |
| `RenderAsBoolean`                           | `type: boolean`, or `const: true`                 |
| `RenderAsSelect`                            | Any other `enum`, `const` or `oneOf` of constants |
| `RenderAsMultiselect`                       | A slice whose items are choices                   |
| `RenderAsObject`, `RenderAsList`            | An object, or any other slice                     |

Any other `oneOf` has no kind, and `RenderAs()` answers an empty string. Your own annotation, such as `input: select`, still wins over it.

### Read annotations

A handle's `Annotations()` are its node's own, and `Fields()` gives an object's fields in its `order`. With the annotations of [Schema annotations](https://featurevisor.com/docs/schemas/annotations/):

```go
signUp.Annotations()["title"]                      // "Create your account"
signUp.Field("email").Annotations()["placeholder"] // "user-1@example.com"
signUp.Field("country").Annotations()["default"]   // "nl"

for _, field := range signUp.Fields() {
    field.Path() // displayName, email, country, accountType, address, ...
}
```

`readOnly` on an object makes the annotations of every field inside it say `readOnly` too, as `excluded` reaches them. The three fields `order` lists come first, and the rest follow in name order by code point, as in every SDK. Each field from `Fields()` is the handle `Field` gives, with its own `Name()` and its `Path()`, the name form libraries and issues all use. An object field's `Fields()` follow its own [`order`](https://featurevisor.com/docs/schemas/annotations/#order-nested-fields), a referenced schema's included, and a handle from `WithInput` follows the mutations that [change it](https://featurevisor.com/docs/schemas/annotations/#change-the-order-by-condition). A field or schema the datafile lacks has no annotations.

### Start a form

`StartingValues` gives the values a form starts with, each field's [`default`](https://featurevisor.com/docs/schemas/annotations/#start-a-field-with-a-value), and `StartingValues(saved)` puts a saved record's own values over them:

```go
signUp.StartingValues(nil)
// map[country:nl]

signUp.StartingValues(map[string]any{
    "id":          7,
    "displayName": "Ada",
    "accountType": nil,
})
// map[country:nl displayName:Ada]
```

- A key the schema does not have is left out, such as the record's `id`, since it would fail the whole form.
- A field saved as `nil` starts empty, never from its default, so nobody's cleared answer comes back. A record that is `nil` itself is no record, and starts from the defaults.
- A default follows the [mutations](https://featurevisor.com/docs/schemas/mutations/) that match, in the context and for the values the form starts with. Pass `schemas.ValidateOptions{Context: ...}` second for another context.
- An object nothing was saved for starts only where the object around it requires it, so an optional address stays absent. A saved optional object that holds no value at all, empty or with only blank values, starts as one nothing was saved for, and one that holds only an excluded field's value starts from it.
- `signUp.Field("invites[]").StartingValues(nil)` is what a new row of a list starts with.

It checks nothing and changes nothing you give it. Before the datafile has arrived it gives an empty map.

### Follow the values typed so far

Without an input, a handle's constraints and choices apply only the mutations whose conditions read none, answered with the instance's context. `WithInput(input)` gives the same handle with an input, such as a form's values, and the [mutations](https://featurevisor.com/docs/schemas/mutations/) that match it applied. A tax ID then shows as required once a business account is chosen, before anything is sent:

```go
values := map[string]any{
    "accountType": "business",
    "country":     "nl",
}

signUp.Field("taxId").Constraints().Required                   // false
signUp.WithInput(values).Field("taxId").Constraints().Required // true
```

Every member follows the input, at every depth: `Constraints`, `Options`, `RenderAs`, `Annotations`, `Fields` and `Field`. Make one where you render rather than keeping one, since it answers for the input as it is now. A view follows the instance's context too, so after `f.SetContext` with a `plan` of `paid` its constraints give the display name a `MaxLength` of 80, from the `longerNames` mutation. `Reads()` lists the fields that the conditions of a handle's mutations and issues read, so a form can render again only when one of them changes. For `signUp`, that is `accountType`, `country`, `confirmEmail`, `email`, `displayName` and `invites[].admin`.

### Leave out what does not apply

A field the schema [excludes](https://featurevisor.com/docs/schemas/#leave-out-what-does-not-apply) stays in `Fields()`, so your form chooses whether to hide it or keep its place. `Excluded()` says which, and `Payload()` is the input as the rules read it. `signUp` leaves the tax ID out of a personal account:

```go
view := signUp.WithInput(map[string]any{
    "email":       "user-1@example.com",
    "displayName": "Ada",
    "accountType": "personal",
    "taxId":       "NL123456789B01",
})

for _, field := range view.Fields() {
    if !field.Excluded() {
        fmt.Println(field.Path()) // every field but taxId
    }
}

view.Payload()
// map[accountType:personal displayName:Ada email:user-1@example.com]
```

`Payload()` also leaves out what is empty and trims what the schema trims, and the fields of a variant the input has not chosen. It validates nothing, so it suits a draft, or a form library that submits its own copy of the values. It is `nil` outside a view.

To send or store a value, use what `Validate` or `Parse` returns, which leaves out the same and passed every rule, as [Send what was checked](https://featurevisor.com/docs/schemas/#send-what-was-checked) explains. Nothing checks an excluded field, and a request can hold anything in one, so never store the body itself.

### Show what is left

`Progress()` lists every field required now, and those of them without a value, for "2 of 6 filled" or a list of what is missing. It follows the values, inside the objects and rows they hold, and validates nothing:

```go
progress := signUp.WithInput(map[string]any{
    "accountType": "business",
    "displayName": "Ada",
}).Progress()

progress.Required // [email confirmEmail displayName country accountType taxId]
progress.Missing  // [email confirmEmail country taxId]
```

A required object is no field to fill, so its own required fields are counted, even when nothing was entered for it. An empty list counts as missing, and so does a value that is no longer one of its field's choices, such as one a lookup by another field took away. Within an object, the fields come in the order `required` lists them, then those `dependentRequired` brings, then what the fields hold, by field name in order of code points, and rows by index. It writes the JSON `{"required": [...], "missing": [...]}`.

### Validate again at the right time

One field's change can make another wrong. `Dependents` gives the fields to validate again when a field changes, whether or not the rules that read it match now, so a form checks those and no others:

```go
signUp.Dependents("accountType")    // [taxId]
signUp.Dependents("email")          // [confirmEmail displayName]
signUp.Dependents("invites.2.admin") // [invites.2.name]
```

What a [check in code](#check-in-code) or an [option source](#options-from-your-application) says it reads is in `Reads()` too, and the field it checks is one of their dependents. So a city looked up by country is looked up again when the country changes.

`Dependents` keeps one promise: validate the field that changed and those it names, and every issue is right again. Some of the names can surprise:

| When this changes                    | This is a dependent                           | Why                                                 |
| ------------------------------------ | --------------------------------------------- | --------------------------------------------------- |
| `lines.0.qty`                        | The field of a check that reads `lines`       | What is inside a list or a group is part of it      |
| `other.city`                         | A field required while `other` exists         | Filling in the city makes the group exist           |
| `address.city`, in an optional group | `address.zip`, which the group requires       | A group nobody filled in requires nothing           |
| `tags.0`                             | `tags`, when its items may not repeat         | The list holds that issue, not the item             |
| `country`, which sets postcode rules | The field of a check that reads the postcode  | A check waits while a field it reads is malformed   |
| `invites.0.email`                    | `invites[].email`, checked for a unique email | A check's field keeps its `[]`, for every other row |
| Any field                            | `""`, when a check has no path                | It judges the whole value                           |

It names what reads the field itself first, then what reads the groups around it, the nearest first, then what reads the fields inside it, and last the fields of checks in code. It leaves out the fields at or inside the one that changed, since validating it covers them.

The rules can change while a form is open too. `Version()` changes when the same value could validate otherwise: with a datafile that changes the schema, and with what its rules read outside the value in the handle's context, such as a limit your application fetched late. It is the schema's hash and a digest of those answers, so a context change that changes none of them, such as a locale nothing reads, keeps it, and it holds no attribute's value in clear. Validate again when it does:

```go
order := s.Get("order")
before := order.Version()

f.SetContext(featurevisor.Context{"depositLimit": 500})

order.Version() == before // false
```

`Hash()` is the hash the build wrote for the schema, or an empty string for one the datafile lacks. A datafile set with the revision of the last still changes `Version()` when it changes a segment, a flag or a variable the rules read.

### Choose the messages

`Messages` on `schemas.Options` words every schema's issues, per code, as a template or a function of the params:

```go
s := schemas.New(f, schemas.Options{
    Messages: map[schemas.Code]schemas.Message{
        schemas.CodeRequired: schemas.Template("This field is required"),
        schemas.CodeMaxLength: schemas.MessageFunc(func(params map[string]any, info *schemas.MessageInfo) string {
            return fmt.Sprintf("%v of %v characters", params["length"], params["maxLength"])
        }),
    },
})
```

A second argument to `s.Get` words one form, in the shape a schema's [messages](https://featurevisor.com/docs/schemas/#word-the-issues) take. Define it once, since a handle with options is made again on every call:

```go
leaderboard := schemas.HandleOptions{
    Messages: map[string]any{
        "displayName": map[string]any{
            "maxLength": "Names on the leaderboard fit {maxLength} characters",
        },
    },
}

leaderboardSignUp := s.Get("signUp", leaderboard)
```

A key that holds a map is a field's path, as [`Field`](#get-a-handle) reads one, so `"address.city": map[string]any{"required": "Which city?"}` words the same field as `"address": map[string]any{"city": map[string]any{"required": "Which city?"}}`, and an item is `[]` at any index. A key that holds a message, a string, a `schemas.Template` or a `schemas.MessageFunc`, is an issue code. A `map[schemas.Code]schemas.Message` is read as codes too.

For each issue, the first of these that words it wins:

1. A check in code's own message, then the form's.
2. The schema's own, and then the `message` of its [issues](https://featurevisor.com/docs/schemas/#issues) entry.
3. The application's, from `Messages` on `schemas.Options`.
4. The default, in English.

`Translate` on `schemas.Options` gets each issue, with the message chosen and a `*schemas.MessageInfo` whose `Context()` is the instance's context with the call's merged over it, and returns what the issue says, or an empty string to keep it. It is the last step for every issue.

With translations, `Messages` holds keys, such as `errors.required`, and `Translate` turns each into text:

```go
s := schemas.New(f, schemas.Options{
    Messages: map[schemas.Code]schemas.Message{
        schemas.CodeRequired: schemas.Template("errors.required"),
        schemas.CodePattern:  schemas.Template("errors.pattern"),
    },
    Translate: func(issue schemas.Issue, info *schemas.MessageInfo) string {
        return t(issue.Message, issue.Params, info.Context()["locale"])
    },
})
```

`t` is your translation function. A project writes every message as text or every one as a key. A key reaches `Translate` as written, since the package fills a message's `{placeholders}` and changes nothing else, and the last step hands a key on unchanged when `Translate` answers an empty string. Titles and choices' titles can be keys too, which your components translate as they render them, as [Rendering forms](https://featurevisor.com/docs/use-cases/rendering-forms/#use-translation-keys) shows. An issue's `Params["title"]` and `Params["titles"]` hold them as written, so translate those keys before a message names them.

### Check in code

Some checks need your application, such as whether a display name is taken. Give them to a handle in `Refine`, each with a `Key` and a `Check`, and the `Path` it checks, a `Message` and `Reads` as it needs them:

```go
signUp := s.Get("signUp", schemas.HandleOptions{
    Refine: []schemas.Refinement{{
        Key:     "nameAvailable",
        Path:    "displayName",
        Message: "That display name is taken",
        Check: func(ctx context.Context, value any, info schemas.CheckInfo) (bool, error) {
            return names.Available(ctx, value.(string))
        },
    }},
})

result, err := signUp.ValidateContext(ctx, value)
```

- `Check` gets the value at its path, and a `CheckInfo` with the whole `Input` and the `Context`. It returns `true` when the value passes. Both values are as the rules [read them](https://featurevisor.com/docs/schemas/#read-what-people-enter), so a check never sees an empty or excluded field. `info.Read("path")` reads another field of the input.
- `Input` is the whole value on the schema's handle, and the field's own value on a field's handle, such as `signUp.Field("displayName")`. A field's handle from [`WithInput`](#follow-the-values-typed-so-far) is the exception: its checks get the whole input, with the field's value in its place.
- It runs after the schema's rules, and only when nothing at or inside its path has an issue already, so a name that is too short never reaches your database.
- A field's handle runs a check with `Reads` only when every field it reads is inside that field, since the handle holds nothing else. A check of `emergencyContacts` that reads `emergencyContacts[].primary` runs on `signUp.Field("emergencyContacts")`. On the handle of one row, `[]` names the other rows, so it does not. A check that reads another field runs on the schema's handle, and on a field's handle from [`WithInput`](#follow-the-values-typed-so-far), which holds the whole input.
- Without a `Path`, the check gets the whole value, and runs only when the value has no issue at all. `Reads` names other fields whose issues hold it back too, such as `items` for a check of an order's total.
- A check passes with `true` and fails with `false`. Give `Verify` instead of `Check` to fail with params, `return false, map[string]any{"taken": name}, nil`, which join the issue's and fill its message, never over `refine` or `title`.
- A check runs only for a field the value's rules have now, under the mutations that match, so none runs for a field of a variant the context does not offer, as none runs behind a rule issue. The params `Verify` gives hold JSON values only, and anything else, such as a function, a `time.Time` or `NaN`, fails the check closed with `refineError` and `schema_check_error`. A `ValidateContext` whose context is already cancelled calls no check and returns the context's error.
- Checks on one place run in order, an option source's lookups first and then the refinements, and stop at the first that fails, so a typo the first finds is never sent to the service the second asks. Places run side by side.
- On the schema's handle, a field a check or an option source names in its `Reads` is in `Reads()` too, and has the field the check is for among its `Dependents`. A check that reads its own field across rows, such as a unique email, makes `invites[].email` a dependent of each row's email. A check's issue on a field only a mutation adds has that field's title.
- Its issue has code `refine` and `Params["refine"]` `"nameAvailable"`, with the field's title. A check that panics or returns an error gives `refineError`, and validation fails closed, with a [`schema_check_error`](#when-validation-fails-closed) diagnostic that carries the error.
- Checks on different places run concurrently, each place in its own goroutine, and get `ctx`, so they must return when it is done. `ValidateContext` waits for every check, then returns the context's error if it ended. `Validate` waits without a deadline. A panic in your own `Translate` or message function reaches the caller as a panic, as any panic in your code does.

A check runs once for every row or value its path reaches, and the calls are made at the same time, so a list of 1,000 rows makes 1,000 calls at once. A check that calls your service can keep its answers by value, or limit how many calls it makes at once, and a `maxItems` on the list keeps a request from asking for more.

### Options from your application

Some lists only your application can answer for, such as cities for a `city` field, as [Rendering forms](https://featurevisor.com/docs/use-cases/rendering-forms/#suggest-choices-from-your-api) adds. Give a handle an option source in `OptionSources`, with a `Key`, a `Path`, and a `Search`, a `Lookup` or both:

```go
signUp := s.Get("signUp", schemas.HandleOptions{
    OptionSources: []schemas.OptionSource{{
        Key:     "cities",
        Path:    "city",
        Reads:   []string{"country"},
        Message: "Choose a city from the list",
        Search: func(ctx context.Context, query string, info schemas.CheckInfo) ([]any, error) {
            return cities.Search(ctx, info.Read("country"), query)
        },
        Lookup: func(ctx context.Context, value any, info schemas.CheckInfo) (any, error) {
            return cities.Find(ctx, info.Read("country"), value.(string))
        },
    }},
})

city := signUp.WithInput(map[string]any{"country": "nl"}).Field("city")

suggestions, err := city.Search(ctx, "am")
// [{Value: Amsterdam} {Value: Amersfoort}]

option, found, err := city.Lookup(ctx, "Utrecht")
// {Value: Utrecht, Title: Utrecht}
```

- `Search` returns values alone, maps with a `value` and what to show, or `schemas.Option` values, such as `Options()` gives. A handle's `Search` passes it the values given to `WithInput`, so the cities follow the country. `CanSearch()` says whether a field has a source that searches.
- `Lookup` returns the choice for a value, as a map or a `schemas.Option` for what it says about it, `true` when it carries nothing more, or `nil` when there is none. A handle's `Lookup` returns the schema's own choice first, then the source's, for showing a value saved earlier.
- Validation runs `Lookup` as a [check in code](#check-in-code): after the schema's rules, only for a value that is there, and not while a field `Reads` names has an issue. A field's handle from `WithInput`, such as `signUp.WithInput(values).Field("city")`, runs it with the whole input. A value it cannot find has code `enum` and `Params["optionSource"]` `"cities"`, worded by `Message`, and otherwise `Value at "city" is not one of its choices.` A lookup that fails gives `refineError` and `schema_check_error`, as a check does.
- Sources that only search change nothing, and suit a field that takes any text but suggests some.
- `Search` and `Lookup` on a handle take the `context.Context` first, and return its error when it ends.

A field whose schema lists its own choices validates against them first, so a lookup only sees a value they allow.

### Read form data

A form posted to a server arrives as text. Validation never coerces, so read it by the schema's types first. `FromFormData` reads three shapes: what `net/http` parsed (`r.PostForm`, a `url.Values`, or a `map[string][]string`), the raw `application/x-www-form-urlencoded` body as a string or `[]byte`, and an ordered list of pairs, `[][2]string` or `[]schemas.FormPair`. Any other type panics with a message that names the types it reads:

```go
form := signUp.FromFormData(r.PostForm)
result := signUp.Validate(form)

body, _ := io.ReadAll(r.Body)
form = signUp.FromFormData(string(body))
```

| Form data                                      | Value                                                  |
| ---------------------------------------------- | ------------------------------------------------------ |
| Names such as `address.city` or `items.0.name` | Nested maps and slices                                 |
| A name given several times, or `tags[]`        | A slice, for a list field                              |
| An empty string                                | Missing, or `nil` for a nullable field that is no list |
| An `integer` or `number` field                 | The number its text spells, or the text                |
| A number too large to hold, such as an ID      | The text, which the field's type refuses               |
| `on` or `true` in a `boolean` field            | `true`                                                 |
| `false`, or a box left unchecked               | `false`, as a checkbox sends nothing                   |
| A name the schema does not describe            | Left out, such as a submit button's                    |
| A required list with nothing chosen            | An empty slice                                         |
| A row of objects with every input empty        | An empty map, so later rows keep their indices         |
| An index not below the number of entries       | Left out                                               |

```go
signUp.FromFormData(url.Values{
    "email":           {"user-1@example.com"},
    "accountType":     {"business"},
    "invites.0.name":  {"Grace"},
    "invites.0.admin": {"on"},
    "invites.1.name":  {""},
    "submit":          {"Sign up"},
})
// map[accountType:business email:user-1@example.com invites:[map[admin:true name:Grace] map[admin:false]]]
```

Unchecked boxes and empty required lists read this way at every depth, inside a required object no input names too. An optional object no input names stays absent, whatever it requires, as a form that never opened it leaves it. So a form that sends nothing for the `notifications` of [Rendering forms](https://featurevisor.com/docs/use-cases/rendering-forms/#add-a-group-and-a-list) has no `notifications`, and one that ticks a box in it reads the other as `false`. Text a field cannot take, such as `yes` for a boolean, stays text, and validation reports its `type`. An index must be below the number of entries the form data holds. A form of three entries that names `invites.5000.email` reads no such row, so one field cannot build a list of thousands.

A list's rows come in index order and are numbered from 0, so a form that removed a row reads the rest in order, a far index is one row, and every row posted stays: a row whose inputs were all empty is an empty map, and an empty text named by its index in a list of values is an empty string. Text for an `integer` is one when it is a sign and digits, white space around them aside, and for a `number` when it is a decimal with a point and an exponent, so `55.000` or `1e3` in an integer field stay text its type refuses. A name with a `__proto__`, `prototype` or `constructor` step is left out, and a key that holds a dot is quoted in brackets, `labels["member.joined"]`. Where the schema has mutations or variants, `FromFormData` reads again under a view of what it read, with the context passed to it, until a reading comes back and ten times at most, from the handle's own place with no input. So each row and each open value is read under the mutations its own value brings, a field several variants share is read by the variant the value chooses, so `0042` stays text for a bank and is 42 for a card, and the fields a mutation brings, such as a variant it appends, are read: `signUp.FromFormData(body, schemas.ValidateOptions{Context: ctx})`. Only a box reads a missing answer as `false`, a yes or no question with both `true` and `false` as choices stays missing, an all empty row of nullable objects is kept, and the keys of an object that allows any value, `additionalProperties: true`, read as text.

`url.Values` keeps no order across names, so they are read in name order, and the values of one name in the order they were posted. A raw body and pairs are read in the order posted, as `URLSearchParams` does, with `+` as a space, a `%` that no two hex digits follow kept as it is, bytes that are not UTF-8 read as U+FFFD, and an empty pair naming no field.

### Validate on the server

`Parse` answers a request with the value as the rules read it, or a `*schemas.Error`, whose `Flattened()` gives the issues by field. Give it the request's context, so a schema whose conditions read who is asking, such as `longerNames` reading `plan`, validates as that user:

```go
func signUpHandler(w http.ResponseWriter, r *http.Request) {
    var body map[string]any
    if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
        http.Error(w, "invalid JSON", http.StatusBadRequest)
        return
    }

    value, err := s.Parse("signUp", body, schemas.ValidateOptions{
        Context: featurevisor.Context{"plan": planOf(r)},
    })
    var invalid *schemas.Error
    if errors.As(err, &invalid) {
        w.WriteHeader(http.StatusBadRequest)
        json.NewEncoder(w).Encode(invalid.Flattened())
        return
    }

    createAccount(value)
}
```

The handler answers `{"formErrors": [...], "fieldErrors": {...}}`, which a JavaScript front end reads as it reads Zod's. To decode into your own type, use `schemas.ParseAs[SignUp](signUp, body)`. A rule changed in your project reaches the browser and the server at their next datafile, so the two never disagree.

### Listen for changes

`Subscribe` calls back when `Version()` changes, and returns a function that stops it: with a new datafile that changes the schema, through a schema it references too, and with a change of the context or the sticky values its rules read. A change to a segment, flag or global variable its conditions read counts too, since a schema's `Hash()` covers them:

```go
country := s.Get("signUp").Field("country")

stop := country.Subscribe(func() {
    render(country.Options())
})
```

A datafile that changes none of these calls nothing. `s.Close()` stops every listener the instance started and removes its module from the Featurevisor instance.

### Values in other shapes

A value can be maps, slices and primitives as `encoding/json` decodes them, `json.RawMessage`, or anything `encoding/json` encodes, such as a request struct, whose `json` tags and `omitempty` apply. A number that is `NaN` reads as an empty one. A struct goes through `encoding/json`, so a field without `omitempty` that is a nil slice is `null`, which a list field refuses, and two fields that encode to one name drop out as `encoding/json` drops them. Rules read numbers as doubles, as in JavaScript, so a `json.Number` too large for one is not finite and fails `type`. What validating gives back holds `float64`, and a `json.Number` for a whole number a `float64` would change, so a large id comes back as it was sent. Text that is not valid UTF-8 counts each bad byte as one character and matches no pattern.

### Patterns

Schema patterns are JavaScript regular expressions with the `u` flag, and they mean the same here: `$` is the end of the value, `\s` is JavaScript's whitespace, and `.` reads an emoji as one character, as lengths do. Trimming and blank text use the same white space `\s` matches, which `unicode.IsSpace` does not: it leaves out U+FEFF and takes U+0085. A pattern that does not compile with `u`, such as `[a-z\_]`, fails every value with one `schema_pattern_unsupported` diagnostic. Go's engine, RE2, reads no lookahead or lookbehind, backreference or named group written as `(?<name>...)`, so a pattern with one fails closed the same way.

### When validation fails closed

A schema that cannot be applied fails the values it applies to closed, and so does a node whose mutations or `issues` entries hold conditions with a construct this SDK does not know, since they would never match and a rule that tightens what the node accepts would let through what it refuses. A mutation whose operation reaches nothing, such as a `set` under a missing field or a `remove` past the end of a list, fails its node closed with `schema_mutation_error` too, and operations apply in order, each against the rules as the earlier ones left them. A `set` may add a key to an object or an item at a list's end. Each fails with a `refineError` issue and a diagnostic, rather than letting values through. A schemas instance reports through the same [diagnostics](#diagnostics), so a schema that fails values closed shows up where flags' errors do:

| Code                         | Reported when                                                                                                                                           |
| ---------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `schema_not_found`           | A key the datafile does not have is validated, at `warn`                                                                                                |
| `schema_pattern_unsupported` | A pattern does not compile                                                                                                                              |
| `schema_mutation_error`      | A mutation cannot be applied                                                                                                                            |
| `schema_reference_depth`     | A value nests a schema's references to itself more than 128 deep                                                                                        |
| `schema_check_error`         | A [check in code](#check-in-code) or a lookup fails, with its error as `OriginalError`, and `Details` `schemaKey`, `check` and `path`                   |
| `schema_read_missing`        | A [limit read from elsewhere](https://featurevisor.com/docs/schemas/mutations/#read-limits-from-elsewhere) has no value, and no `ifMissing`             |
| `schema_read_invalid`        | A limit reads a value it cannot use, such as text for a `maximum`                                                                                       |
| `schema_keyword_unsupported` | The schema has a rule or a `format` this release of the package does not know, or conditions with a construct this SDK does not know, named in `construct` under `keyword` `conditions`, so an old SDK that meets a newer datafile says so |
| `schema_read_skipped`        | `ifMissing: skip` let a value pass without its limit, at `debug`                                                                                        |

Each but the last fails the value closed, with the issue [Read the issues](#read-the-issues) lists for it. They are reported once until the next datafile, for each schema and what went wrong in it. `schema_read_skipped` is reported every time, so telemetry can count what passed without its limit. `schema_pattern_unsupported` holds only the `pattern` and is reported once for each pattern. A validation whose context was cancelled reports no `schema_check_error`.

What a request names is bounded, so none of it can make validation do unbounded work:

- A form name or a field's path takes at most 256 steps. A longer name is left out, and a field with a longer path is judged on its own and has no dependents. A name longer than 256 characters is read once and not kept.
- A branch of a `oneOf` judges a value once in a validation, so a schema whose branches lead back to it takes as long as the value is big. A node keeps the rules of at most 256 combinations of its mutations, since a value chooses the combination.
- An index in a field path more than 1,024 past the end of its list is judged on its own, so a field's handle for `invites.999999999.name` costs no more than one for `invites.5.name`.
- A value nested more than 128 references deep fails closed with `schema_reference_depth`, and one nested more than 100,000 levels deep fails with a `refineError` issue before anything walks it. Values of types `encoding/json` encodes are not checked for depth first, so convert one nested deeper than your stack allows yourself.
- A handle keeps at most 1,024 field handles and the instance reports at most 1,024 missing keys, then both start again.

## Close

`Close()` removes event listeners and closes modules, on the instance and on a child:

```go
f.Close()
```

## OpenFeature

The [OpenFeature](https://openfeature.dev) provider is a separate Go module, so applications that do not use OpenFeature do not receive its dependencies. It requires Go 1.26 or later, as the OpenFeature Go SDK 1.19.0 it uses does, while the core SDK still supports Go 1.21:

```bash
go get github.com/featurevisor/featurevisor-go/openfeature/v4
```

```go
import (
    "context"

    featurevisor "github.com/featurevisor/featurevisor-go/v4"
    featurevisorof "github.com/featurevisor/featurevisor-go/openfeature/v4"
    of "github.com/open-feature/go-sdk/openfeature"
)

provider := featurevisorof.NewProvider(featurevisorof.Options{
    FeaturevisorOptions: featurevisor.FeaturevisorOptions{
        Datafile: datafileContent,
    },
})

if err := of.SetProviderAndWait(provider); err != nil {
    panic(err)
}

client := of.NewClient("")
enabled, err := client.BooleanValue(
    context.Background(),
    "checkout",
    false,
    of.NewEvaluationContext("user-4", map[string]any{"country": "nl"}),
)
```

Use `checkout` for a flag, `checkout:variation` for its variation, `buyButton:label` for a feature variable, and `variable:supportEmail` for a global variable. Boolean variables use the boolean resolver, and arrays, objects and JSON variables the object resolver.

OpenFeature's targeting key maps to `userId` by default. `TargetingKeyField`, `KeySeparator`, `VariationKey` and `GlobalVariablePrefix` change the mapping, and the global prefix, `variable` by default, cannot contain the separator. The upstream Go client leaves an empty targeting key out when it flattens an `EvaluationContext`, so to override an existing field with an empty key through the client, include `"targetingKey": ""` in its attributes.

Root `conditions_unmet` outcomes map to OpenFeature `DISABLED`, and composed values and matched overrides to `TARGETING_MATCH`. The provider does not decode composed JSON values again.

Reuse an existing Featurevisor instance:

```go
provider := featurevisorof.NewProvider(featurevisorof.Options{
    Featurevisor: f,
})
```

You own an instance passed this way, so the provider's shutdown does not close it. When the provider creates the instance from `FeaturevisorOptions`, it owns and closes it, and `Featurevisor` wins when both are given. An invalid initial datafile in an owned instance makes `SetProviderAndWait` return a parse error, and a valid update clears it.

See the [OpenFeature provider guide](https://featurevisor.com/docs/sdks/openfeature/) for resolution reasons, errors, metadata, tracking, lifecycle, and providers for other languages.

## CLI usage

Build the executable from this SDK repository's schemas module, so schema specs validate their values with the [schemas](#schemas) module, as the JavaScript CLI does:

```bash
cd schemas
GOWORK=off go build -o ../featurevisor ./cmd/featurevisor
```

A schema spec may list `expectedExcluded`, every field the view of its value leaves out, each by its path, and `expectedConstraints` may name `minItems` and `maxItems` for a list. `go build -o featurevisor ./cmd` at the root builds the same CLI without the schemas module, where each schema spec case fails asking for it.

The native test runner requires Node.js 24 or later. Install the Node.js CLI in your Featurevisor project:

```bash
npm install --save-dev @featurevisor/cli@^4.0.0
```

The native CLI supports `test`, `benchmark` and `assess-distribution`. Node.js still parses definitions, lists tests through the execution protocol, expands matrices and builds datafiles through `npx featurevisor`, and evaluations run through this Go SDK. Use the Node.js CLI directly for authoring commands such as `init`, `lint` and `build`. The SDK itself has no Node.js dependency.

Options use kebab case, such as `--project-directory-path`. The camelCase forms from earlier releases still work, and `--root-directory-path` is an alias for `--project-directory-path`. Pass values as `--name=value` or `--name value`, and repeat `--target` to select several targets in order. Run `<command> --help` to list every option.

### Test

```bash
./featurevisor test \
  --project-directory-path=/path/to/featurevisor-project \
  --only-failures
```

See [Testing](https://featurevisor.com/docs/testing/) for writing specs and [Checks](https://featurevisor.com/docs/testing/#checks) for check syntax and operators. Testing does not run lint for you.

- `--key-pattern=<pattern>` and `--assertion-pattern=<pattern>` filter tests.
- `--entity-type=scenario` selects scenarios, and `--entity-type=schema` schema specs. `--set=<set>` selects one project set, and leaving it out runs every set.
- `--case=<id>` reruns one expanded case. Copy the ID or the rerun command from a failure report.
- `--json --pretty` writes an indented JSON report.
- `--coverage` reports the rules and overrides observed, and `--uncovered` lists features and global variables without specs.
- `--only-failures`, `--quiet`, `--verbose` and `--show-datafile` control the output.

### Benchmark

```bash
./featurevisor benchmark \
  --project-directory-path=/path/to/featurevisor-project \
  --feature=checkout \
  --context='{"country":"nl"}' \
  --n=1000
```

Use `--variation` for a variation or `--variable=<key>` for a feature variable, and leave `--feature` out to benchmark a global variable. Add `--environment=<name>` when your project has environments, and `--set` or `--target` as for testing. See [Benchmarking](https://featurevisor.com/docs/cli/#benchmarking).

### Assess distribution

```bash
./featurevisor assess-distribution \
  --project-directory-path=/path/to/featurevisor-project \
  --feature=checkout \
  --populate-uuid=userId \
  --n=1000
```

Repeat `--populate-uuid=<key>` to generate UUIDs for several attributes. `--n` defaults to 1000 evaluations. See [Assess distribution](https://featurevisor.com/docs/cli/#assess-distribution).

## GitHub repositories

- SDK: [featurevisor/featurevisor-go](https://github.com/featurevisor/featurevisor-go)
- Example application: [featurevisor/featurevisor-example-go](https://github.com/featurevisor/featurevisor-example-go)

<!-- FEATUREVISOR_DOCS_END -->

<a id="getting-all-evaluations"></a>
<a id="getting-evaluations"></a>

The aggregate evaluation reference has moved to [Evaluate everything at once](#evaluate-everything-at-once).

<a id="sticky-features-and-variables"></a>
<a id="sticky"></a>

The sticky state reference has moved to [Sticky values](#sticky-values).

## Development of this package

### Setting up

Clone the repository, and install the dependencies using Go modules:

```bash
go mod download
```

### Running tests

```bash
make check
make test-example-1
```

The native tests cover runtime conformance and project integration.

Run `go test -run TestReadmeInitialization .` to compile and run the README's "Create an instance" snippet against a local HTTP fixture. This check also runs in the ordinary SDK suite and CI.

### Releasing

- Tag the core SDK as `v4.x.y`.
- Tag the provider module separately as `openfeature/v4.x.y`, and the schemas module as `schemas/v4.x.y`.
- Release the core SDK before the modules that depend on it. Make `schemas/go.mod` require the new core version, tag core, wait until the module proxy serves it, and only then tag `schemas/v4.x.y`. The `replace => ../` stays for development, since Go ignores a dependency's `replace` for its consumers. The provider module follows the same steps when it changed.
- Schemas from 4.4.0 need the SDK's `GetGeneration`, `FindUnsupportedCondition` and the scope's `Read`, so `schemas/go.mod` must require `v4.4.0` of the SDK or later before `schemas/v4.4.0` is tagged.
- Run `make verify-packages` before creating a release.
- Create the matching releases on [GitHub](https://github.com/featurevisor/featurevisor-go/releases).

Each release's notes are in [RELEASE_NOTES.md](RELEASE_NOTES.md).

## License

MIT © [Fahad Heylaal](https://fahad19.com)
