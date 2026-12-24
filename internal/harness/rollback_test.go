package harness

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The stored document as v0.2.36-alpha declares it. Owners roll back, so this
// is what must still read a document written now. A new field takes two
// releases: one that reads it and does not write it yet adds it here, and only
// a later one writes it.
type (
	earlierDocument struct {
		Schema      int             `json:"schema"`
		Entries     []earlierEntry  `json:"entries"`
		Refinements json.RawMessage `json:"refinements,omitempty"`
		Goal        *earlierGoal    `json:"goal,omitempty"`
	}
	earlierEntry struct {
		ID             string    `json:"id"`
		Kind           string    `json:"kind"`
		Title          string    `json:"title"`
		Content        string    `json:"content,omitempty"`
		Path           string    `json:"path,omitempty"`
		SkillReference string    `json:"skillReference,omitempty"`
		Model          string    `json:"model,omitempty"`
		Thinking       string    `json:"thinking,omitempty"`
		CWD            string    `json:"cwd,omitempty"`
		Memory         string    `json:"memory,omitempty"`
		CacheRetention string    `json:"cacheRetention,omitempty"`
		Version        int       `json:"version"`
		CreatedAt      time.Time `json:"createdAt"`
		UpdatedAt      time.Time `json:"updatedAt"`
	}
	earlierGoal struct {
		ID          string     `json:"id"`
		Objective   string     `json:"objective"`
		TokenBudget int64      `json:"tokenBudget"`
		TokensUsed  int64      `json:"tokensUsed"`
		Turns       int64      `json:"turns"`
		Status      string     `json:"status"`
		CreatedAt   time.Time  `json:"createdAt"`
		CompletedAt *time.Time `json:"completedAt,omitempty"`
		CancelledAt *time.Time `json:"cancelledAt,omitempty"`
	}
)

// Every field is set, because omitempty hides a new one only until it is used.
// This covers names and JSON types of the fields in one document. It does not
// cover values that the earlier release refuses (a kind, a goal status, a
// schema number, a larger limit), a field that it needs and that is gone, a
// custom MarshalJSON, nor the other strictly read records.
func TestEarlierReleaseReadsTheDocument(t *testing.T) {
	var d document
	setAll(t, reflect.ValueOf(&d).Elem())
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&earlierDocument{}); err != nil {
		t.Fatalf("after a rollback the earlier release refuses the whole document: %v\nKeep new data in a record of its own (see AGENTS.md).\n%s", err, raw)
	}
}

// setAll gives v and everything in it a value that is not zero.
func setAll(t *testing.T, v reflect.Value) {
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
				setAll(t, v.Field(i))
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		setAll(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setAll(t, v.Index(0))
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Bool:
		v.SetBool(true)
	default:
		t.Fatalf("setAll needs a value for %s", v.Type())
	}
}
