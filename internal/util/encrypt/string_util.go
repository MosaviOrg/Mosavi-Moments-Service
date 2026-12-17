package encrypt

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

func Object2StringMap[T any](p T) map[string]string {
	v := reflect.ValueOf(p)
	t := v.Type()

	// Store the field names and the corresponding values
	fieldMap := make(map[string]string)

	for i := range v.NumField() {
		fieldName := t.Field(i).Name
		fieldValue := v.Field(i).Interface()

		// Convert the field names and values to strings and store them
		fieldMap[fieldName] = fmt.Sprintf("%v", fieldValue)
	}

	return fieldMap
}

func Object2SortedString[T any](p T) string {
	return Object2SortedStringWithSep(p, "&", true)
}

// Object2SortedStringWithSep is a generic function; T stands for any struct type
func Object2SortedStringWithSep[T any](p T, sep string, isIncludeKey bool) string {
	jsonBytes, err := json.Marshal(p)
	if err != nil {
		return ""
	}

	var m map[string]interface{}
	if err := json.Unmarshal(jsonBytes, &m); err != nil {
		return ""
	}

	keys := make([]string, 0, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok && s == "" {
			continue
		}
		keys = append(keys, k)
	}

	sort.Strings(keys)

	var parts []string
	for _, key := range keys {
		val := fmt.Sprintf("%v", m[key])
		if isIncludeKey {
			parts = append(parts, fmt.Sprintf("%s=%s", key, val))
		} else {
			parts = append(parts, val)
		}
	}

	return strings.Join(parts, sep)
}

// Object2SortedStringWithSepExcludeEmptyString is a generic function; T stands for any struct type
func Object2SortedStringWithSepExcludeEmptyString[T any](p T, sep string, isIncludeKey bool) string {
	v := reflect.ValueOf(p)
	t := v.Type()

	// Store the field names and the corresponding values
	fieldMap := make(map[string]string)
	sortedFields := make([]string, 0, v.NumField())

	for i := range v.NumField() {
		fieldName := t.Field(i).Name
		fieldVal := v.Field(i)
		if fieldVal.Kind() == reflect.String && fieldVal.String() == "" {
			continue
		}
		fieldValue := fieldVal.Interface()
		if isIncludeKey {
			fieldMap[fieldName] = fmt.Sprintf("%v=%v", fieldName, fieldValue)
		} else {
			fieldMap[fieldName] = fmt.Sprintf("%v", fieldValue)
		}
		sortedFields = append(sortedFields, fieldName)
	}
	sort.Strings(sortedFields)

	resultStr := fieldMap[sortedFields[0]]
	for i := 1; i < len(sortedFields); i++ {
		resultStr += sep
		resultStr += fieldMap[sortedFields[i]]
	}
	return resultStr
}

func StringMap2SortedString(paramsMap map[string]string) string {
	return StringMap2SortedStringWithSep(paramsMap, "")
}

// StringMap2SortedStringWithSep is a generic function; T stands for any struct type
func StringMap2SortedStringWithSep(paramsMap map[string]string, sep string) string {
	keys := make([]string, 0, len(paramsMap))
	for key := range paramsMap {
		keys = append(keys, key)
	}
	sort.Strings(keys) // sort the keys

	paramsList := make([]string, 0, len(keys))
	for _, key := range keys {
		paramsList = append(paramsList, fmt.Sprintf("%s=%s", key, paramsMap[key]))
	}
	return strings.Join(paramsList, sep)
}
