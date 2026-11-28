package featurevisor

import (
	"reflect"
	"time"
)

// attributeValueDepth bounds how deep two context values are compared. A value
// nested deeper, such as one that contains itself, counts as changed.
const attributeValueDepth = 64

// changedContextKeys lists the top level keys whose values differ between the
// previous context and the next, compared by value. A merge passes only the
// incoming context as next, since it can change only the keys it carries. A
// replace passes the whole next context, and can change any key of either.
// Null is a value, so a key set to nil where it was absent has changed.
func changedContextKeys(previous, next Context, merge bool) []string {
	keys := []string{}
	for key, after := range next {
		before, existed := previous[key]
		if !existed || !sameAttributeValue(before, after, 0) {
			keys = append(keys, key)
		}
	}
	if !merge {
		for key := range previous {
			if _, kept := next[key]; !kept {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// sameAttributeValue reports whether an attribute keeps its value. Numbers
// compare by numeric value, so an int and a float64 holding 30 are the same,
// maps key by key and slices item by item. A map or slice given again as the
// same one counts as changed, since it may have been changed in place. Unlike
// sameContextValue, which sessions use and which holds types apart, this
// compares as an application reads its context.
func sameAttributeValue(before, after interface{}, depth int) bool {
	if before == nil || after == nil {
		return before == nil && after == nil
	}
	if depth > attributeValueDepth {
		return false
	}
	if x, ok := numericValue(before); ok {
		y, ok := numericValue(after)
		return ok && x == y
	}
	switch x := before.(type) {
	case string:
		y, ok := after.(string)
		return ok && x == y
	case bool:
		y, ok := after.(bool)
		return ok && x == y
	case time.Time:
		y, ok := after.(time.Time)
		return ok && x.Equal(y)
	}

	left, right := reflect.ValueOf(before), reflect.ValueOf(after)
	switch left.Kind() {
	case reflect.Map:
		if right.Kind() != reflect.Map || left.Len() != right.Len() || left.Type().Key() != right.Type().Key() {
			return false
		}
		if left.Pointer() != 0 && left.Pointer() == right.Pointer() {
			return false
		}
		entries := left.MapRange()
		for entries.Next() {
			other := right.MapIndex(entries.Key())
			if !other.IsValid() || !sameAttributeValue(entries.Value().Interface(), other.Interface(), depth+1) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if (right.Kind() != reflect.Slice && right.Kind() != reflect.Array) || left.Len() != right.Len() {
			return false
		}
		if left.Kind() == reflect.Slice && right.Kind() == reflect.Slice && left.Len() > 0 && left.Pointer() == right.Pointer() {
			return false
		}
		for index := 0; index < left.Len(); index++ {
			if !sameAttributeValue(left.Index(index).Interface(), right.Index(index).Interface(), depth+1) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(before, after)
}
