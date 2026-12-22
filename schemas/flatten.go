package schemas

import (
	"sort"
	"strconv"
)

// Flattened groups the issues by field, for showing them next to inputs or in an error response.
func (result Result) Flattened() FlattenedIssues { return flatten(result.Issues) }

// FlattenedIssues are issues' messages grouped by field, in the shape of Zod's flattenError.
type FlattenedIssues struct {
	// FormErrors are messages about the value as a whole.
	FormErrors []string `json:"formErrors"`
	// FieldErrors are messages by field name with dots, such as "displayName" or "items.0.name".
	FieldErrors map[string][]string `json:"fieldErrors"`
}

// FlattenIssues groups any list of issues by field, such as the schema's issues merged with the
// application's own, "That email is registered" among them, built as Issue{Path: ..., Code: ..., Message: ...}.
func FlattenIssues(issues []Issue) FlattenedIssues { return flatten(issues) }

func flatten(issues []Issue) FlattenedIssues {
	flattened := FlattenedIssues{FormErrors: []string{}, FieldErrors: map[string][]string{}}
	for _, issue := range issues {
		if len(issue.Path) == 0 {
			flattened.FormErrors = append(flattened.FormErrors, issue.Message)
		} else {
			flattened.FieldErrors[issue.Field()] = append(flattened.FieldErrors[issue.Field()], issue.Message)
		}
	}
	return flattened
}

// maxRank stands for a place past every field the schema describes.
const maxRank = 1<<53 - 1

// OrderIssues puts issues in the order a person reads the form, for an error summary or for focusing
// the first field with an issue: issues about the whole value first, then by the handle's fields in
// their order, depth first, rows by index, with a key the schema does not describe after those it
// does. Give it the handle WithInput makes for the value, when mutations or a choice bring some of
// the fields. Issues at one place keep the order they came in. Validation itself promises no order,
// since each platform walks a value in its own. It returns a new list.
func OrderIssues(issues []Issue, handle *Handle) []Issue {
	names := map[*Handle][]string{}
	namesOf := func(at *Handle) []string {
		list, found := names[at]
		if !found {
			list = at.fieldKeys()
			names[at] = list
		}
		return list
	}
	rankOf := func(issue Issue) []int {
		rank := make([]int, 0, len(issue.Path))
		at := handle
		for _, part := range issue.Path {
			if position, isNumber := number(part); isNumber {
				rank = append(rank, int(position))
				if at != nil {
					at = at.Field(strconv.Itoa(int(position)))
				}
				continue
			}
			position := -1
			if at != nil {
				for index, name := range namesOf(at) {
					if name == partText(part) {
						position = index
						break
					}
				}
			}
			if position == -1 {
				// Past every field the schema describes, and nothing below it is ordered.
				rank = append(rank, maxRank)
				at = nil
			} else {
				rank = append(rank, position)
				at = at.child(namesOf(at)[position])
			}
		}
		return rank
	}
	type ranked struct {
		issue Issue
		rank  []int
	}
	list := make([]ranked, len(issues))
	for index, issue := range issues {
		list[index] = ranked{issue: issue, rank: rankOf(issue)}
	}
	sort.SliceStable(list, func(first int, second int) bool {
		a, b := list[first].rank, list[second].rank
		for index := 0; index < len(a) && index < len(b); index++ {
			if a[index] != b[index] {
				return a[index] < b[index]
			}
		}
		// A place before the places inside it, and otherwise the order they came in.
		return len(a) < len(b)
	})
	ordered := make([]Issue, len(list))
	for index, each := range list {
		ordered[index] = each.issue
	}
	return ordered
}
