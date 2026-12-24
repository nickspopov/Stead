// Package rollbacktest is for tests of stored records that an earlier release
// reads strictly: one unknown field makes it refuse the whole record.
//
// A test keeps a frozen copy of the shape that the earlier release declares. A
// new field takes two releases: one that reads it and does not write it yet
// adds it to the copy, and only a later one writes it.
package rollbacktest

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Read fails when the earlier release, whose shape earlier points to, refuses
// written. It covers names and JSON types of fields. It does not cover values
// that the earlier release refuses (a status, a schema number, a larger limit),
// a field that it needs and that is gone, nor a custom MarshalJSON.
func Read(t *testing.T, written, earlier any) {
	t.Helper()
	raw, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(earlier); err != nil {
		t.Fatalf("after a rollback the earlier release refuses the whole record: %v\nKeep new data in a record or column of its own (see \"Owners roll back\" in AGENTS.md).\n%s", err, raw)
	}
}

// Fill gives everything in the value that p points to a value that is not zero,
// because omitempty hides a new field only until it is used.
func Fill(t *testing.T, p any) {
	t.Helper()
	fill(t, reflect.ValueOf(p).Elem())
}

func fill(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Type() {
	case reflect.TypeFor[time.Time]():
		v.Set(reflect.ValueOf(time.Unix(1, 0).UTC()))
		return
	case reflect.TypeFor[json.RawMessage]():
		v.SetBytes([]byte("[]"))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			if field := v.Type().Field(i); (field.IsExported() || field.Anonymous) && field.Tag.Get("json") != "-" {
				fill(t, v.Field(i))
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0))
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Bool:
		v.SetBool(true)
	default:
		t.Fatalf("Fill needs a value for %s", v.Type())
	}
}
