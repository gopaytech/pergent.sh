package knowledge

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/mcp"
)

func TestChoose(t *testing.T) {
	t.Parallel()
	const schema = `{"properties":{"filter":{"properties":{"tags":{"type":"array"}},"type":"object"}},"type":"object"}`
	// It reads no link and it takes a list: a model writes the arguments.
	search := mcp.Tool{
		Name: "search", Description: "Finds issues.", ReadOnly: true, Schema: json.RawMessage(schema),
		Inputs: []mcp.Input{{Name: "filter", Type: "object", Required: true}},
	}
	got, err := Choose(search, false)
	want := Tool{Name: "search", Description: "Finds issues.", Schema: json.RawMessage(schema)}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Choose = %+v, %v; want %+v", got, err, want)
	}

	// v0.38.0 reads what is stored: it finds no pattern and reads no doc.
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Name        string           `json:"name"`
		Description string           `json:"description"`
		Patterns    []string         `json:"patterns"`
		Inputs      map[string]Input `json:"inputs"`
		Checked     bool             `json:"checked"`
	}
	if err := json.Unmarshal(b, &old); err != nil || old.Name != "search" || old.Description != "Finds issues." ||
		len(old.Patterns) != 0 || len(old.Inputs) != 0 || old.Checked {
		t.Errorf("as v0.38.0 reads %s: %+v, %v", b, old, err)
	}

	writes := search
	writes.ReadOnly = false
	if got, err := Choose(writes, true); err != nil || !got.Checked {
		t.Errorf("a ticked tool: %+v, %v", got, err)
	}

	destructive, broken := search, search
	destructive.Destructive = true
	broken.Problem = "its inputs are described in more than 16 KiB"
	for name, c := range map[string]struct {
		tool    mcp.Tool
		checked bool
		want    string
	}{
		"destructive":       {destructive, true, "this tool can change or delete data"},
		"a problem":         {broken, true, "its inputs are described in more than 16 KiB"},
		"no read-only hint": {writes, false, `tick "I checked that this tool only reads"`},
	} {
		if got, err := Choose(c.tool, c.checked); err == nil || err.Error() != c.want || !reflect.DeepEqual(got, Tool{}) {
			t.Errorf("%s: %+v, %v; want %q", name, got, err, c.want)
		}
	}
}

func TestToolReady(t *testing.T) {
	t.Parallel()
	const v0380 = `{"name":"getIssue","description":"Reads one issue.","patterns":["https://a.example/browse/{key}"],` +
		`"inputs":{"issue":{"text":"{key}","type":"string"}}}`
	var old Tool
	if err := json.Unmarshal([]byte(v0380), &old); err != nil || len(old.Patterns) != 1 || old.Ready() {
		t.Errorf("a tool of v0.38.0: %+v, ready %v, %v", old, old.Ready(), err)
	}

	// A tool with no inputs has the schema {}, and is ready after a round trip.
	chosen, err := Choose(mcp.Tool{Name: "list", ReadOnly: true, Schema: json.RawMessage(`{}`)}, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(chosen)
	if err != nil {
		t.Fatal(err)
	}
	var stored Tool
	if err := json.Unmarshal(b, &stored); err != nil || !stored.Ready() {
		t.Errorf("a stored tool %s: ready %v, %v", b, stored.Ready(), err)
	}
}
