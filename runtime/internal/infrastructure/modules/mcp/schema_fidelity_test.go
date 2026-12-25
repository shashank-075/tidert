package mcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func TestServerSchemas_ReachTheModelWhole(t *testing.T) {
	const raw = `{"type":"object","required":["lines"],"properties":{
		"rate":{"type":["number","null"],"minimum":0,"maximum":100},
		"template":{"anyOf":[{"type":"object","properties":{"subject":{"type":"string"},"body":{"type":"string"}}},{"type":"null"}]},
		"lines":{"type":"array","minItems":1,"items":{"type":"object","required":["label"],"properties":{"label":{"type":"string"},"amount":{"type":"number"}}}},
		"name":{"type":"string","description":"A name.","pattern":"^[a-z]+$"},
		"status":{"type":"string","enum":["open","closed"]}}}`
	var in map[string]any
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	spec := tool.Spec{Name: "t", Params: schemaToParams(in)}
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var carried tool.Spec
	if err := json.Unmarshal(b, &carried); err != nil {
		t.Fatal(err)
	}
	got := carried.ToJSONSchema()["parameters"].(map[string]any)["properties"].(map[string]any)
	for name, want := range in["properties"].(map[string]any) {
		if !reflect.DeepEqual(got[name], want) {
			t.Errorf("%s: the model reads %v, the server declared %v", name, got[name], want)
		}
	}
	got["rate"].(map[string]any)["type"] = "changed"
	again := carried.ToJSONSchema()["parameters"].(map[string]any)["properties"].(map[string]any)
	if reflect.DeepEqual(again["rate"], got["rate"]) {
		t.Error("changing one tool list changed the next one")
	}
}

func sentToTheModel(t *testing.T, raw string) map[string]any {
	t.Helper()
	var in map[string]any
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	spec := tool.Spec{Name: "t", Params: schemaToParams(in)}
	b, err := json.Marshal(spec.ToJSONSchema()["parameters"].(map[string]any)["properties"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"$ref":"`) {
		t.Fatalf("a reference reached the model alone: %s", b)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestServerSchemas_SharedDefinitionsReachTheModel(t *testing.T) {
	got := sentToTheModel(t, `{"type":"object",
		"$defs":{
			"Price":{"type":"object","required":["amount"],"properties":{"amount":{"type":"number"},"currency":{"type":"string"}}},
			"Line":{"type":"object","properties":{"label":{"type":"string"},"price":{"$ref":"#/$defs/Price"}}}},
		"properties":{
			"total":{"$ref":"#/$defs/Price","description":"What the client pays."},
			"lines":{"type":"array","items":{"$ref":"#/$defs/Line"}},
			"deposit":{"anyOf":[{"$ref":"#/$defs/Price"},{"type":"null"}]}}}`)
	price := map[string]any{"type": "object", "required": []any{"amount"}, "properties": map[string]any{
		"amount": map[string]any{"type": "number"}, "currency": map[string]any{"type": "string"}}}
	total := maps.Clone(price)
	total["description"] = "What the client pays."
	want := map[string]any{
		"total": total,
		"lines": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
			"label": map[string]any{"type": "string"}, "price": price}}},
		"deposit": map[string]any{"anyOf": []any{price, map[string]any{"type": "null"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the model reads\n%v\nthe server declared\n%v", got, want)
	}
}

func TestServerSchemas_ADefinitionThatContainsItselfStops(t *testing.T) {
	got := sentToTheModel(t, `{"type":"object",
		"definitions":{"Folder":{"type":"object","properties":{"name":{"type":"string"},"inside":{"type":"array","items":{"$ref":"#/definitions/Folder"}}}}},
		"properties":{"folder":{"$ref":"#/definitions/Folder"}}}`)
	want := map[string]any{"folder": map[string]any{"type": "object", "properties": map[string]any{
		"name":   map[string]any{"type": "string"},
		"inside": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestServerSchemas_AReferenceThatCannotBeFollowedKeepsTheSimpleForm(t *testing.T) {
	defs := []string{`"D0":{"type":"object"}`}
	for i := 1; i < 40; i++ {
		defs = append(defs, fmt.Sprintf(`"D%d":{"type":"object","properties":{"a":{"$ref":"#/$defs/D%d"},"b":{"$ref":"#/$defs/D%d"}}}`, i, i-1, i-1))
	}
	got := sentToTheModel(t, `{"type":"object","$defs":{`+strings.Join(defs, ",")+`},
		"properties":{
			"elsewhere":{"type":"array","items":{"$ref":"https://example.com/line.json"}},
			"nowhere":{"type":"object","properties":{"x":{"$ref":"#/$defs/Missing"}}},
			"doubling":{"$ref":"#/$defs/D39","description":"Too large to write in place."}}}`)
	for name, typ := range map[string]string{"elsewhere": "array", "nowhere": "object", "doubling": "object"} {
		p := got[name].(map[string]any)
		if p["type"] != typ || p["items"] != nil || p["properties"] != nil {
			t.Errorf("%s: got %v, want only its type %s", name, p, typ)
		}
	}
}

func TestServerSchemas_AParameterNamedLikeAKeywordIsFollowedToo(t *testing.T) {
	got := sentToTheModel(t, `{"type":"object","$defs":{"Size":{"type":"integer"}},
		"properties":{"box":{"type":"object","properties":{"default":{"$ref":"#/$defs/Size"},"enum":{"$ref":"#/$defs/Size"}}}}}`)
	box := got["box"].(map[string]any)["properties"]
	size := map[string]any{"type": "integer"}
	if !reflect.DeepEqual(box, map[string]any{"default": size, "enum": size}) {
		t.Fatalf("got %v", box)
	}
}

func TestServerSchemas_AValueThatLooksLikeAReferenceIsKept(t *testing.T) {
	got := sentToTheModel(t, `{"type":"object","properties":{"link":{"type":"object","properties":{"$ref":{"type":"boolean"}}}}}`)
	link := got["link"].(map[string]any)["properties"].(map[string]any)
	if !reflect.DeepEqual(link["$ref"], map[string]any{"type": "boolean"}) {
		t.Fatalf("a parameter named $ref was changed: %v", link)
	}
}

func TestServerSchemas_AToolWithOneFormPerActionShowsItsParameters(t *testing.T) {
	var in map[string]any
	if err := json.Unmarshal([]byte(`{"type":"object","oneOf":[
		{"type":"object","required":["action"],"properties":{"action":{"type":"string","const":"search"},"words":{"type":"string","description":"What to find."},"limit":{"type":"integer","maximum":50}}},
		{"type":"object","required":["action","id"],"properties":{"action":{"type":"string","const":"read"},"id":{"type":"string"}}},
		{"type":"object","required":["action","words"],"properties":{"action":{"type":"string","enum":["count","sum"],"description":"sum adds the amounts."},"words":{"type":"string","description":"What to find."}}}]}`), &in); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(tool.Spec{Params: schemaToParams(in)}.ToJSONSchema()["parameters"])
	if err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	_ = json.Unmarshal(b, &got)
	if err := json.Unmarshal([]byte(`{"type":"object","required":["action"],"properties":{
		"action":{"type":"string","enum":["search","read","count","sum"],"description":"sum adds the amounts."},
		"id":{"type":"string","description":"Required with action \"read\", not used otherwise."},
		"limit":{"type":"integer","maximum":50,"description":"Only with action \"search\"."},
		"words":{"type":"string","description":"What to find. Only with action \"search\", \"count\", \"sum\"; required with \"count\", \"sum\"."}}}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the model reads\n%s\nwant\n%v", b, want)
	}
}

func TestServerSchemas_PartsThatAddUpAndFormsWithoutAChooser(t *testing.T) {
	got := sentToTheModel(t, `{"type":"object","$defs":{"Page":{"type":"object","properties":{"page":{"type":"integer"}}}},
		"properties":{"team":{"type":"string"}},
		"allOf":[{"$ref":"#/$defs/Page"}],
		"anyOf":[{"properties":{"who":{"type":"string"}}},{"properties":{"who":{"type":"integer"}}}]}`)
	want := map[string]any{
		"team": map[string]any{"type": "string"},
		"page": map[string]any{"type": "integer"},
		"who":  map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "integer"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
