package injection

import (
	"encoding/json"
	"fmt"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

func library(names ...string) []Candidate {
	out := make([]Candidate, 0, len(names))
	for _, n := range names {
		name, tags, _ := strings.Cut(n, " ")
		out = append(out, NewCandidate(llm.ToolSpec{
			Name: name, Canonical: "mcp_library." + name, Description: strings.Repeat("d", 400),
		}, "mcp_library."+name, strings.Fields(tags), "gpt-4o"))
	}
	return out
}

func names(specs []llm.ToolSpec) []string {
	out := []string{}
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}

func TestFocus_CoreThenRequiredThenPreferred(t *testing.T) {
	all := library("lend loans", "return_item loans", "fine_member billing", "find_item", "print_label", "open_record")
	got, unknown := Focus(all, []string{"find_item", "open_record"}, FocusRequest{Required: []string{"return_item", "lend"}, Preferred: []string{"billing"}}, 10000)
	if want := []string{"find_item", "open_record", "lend", "return_item", "fine_member"}; !reflect.DeepEqual(names(got), want) || len(unknown) != 0 {
		t.Fatalf("got %v, unknown %v", names(got), unknown)
	}
}

func TestFocus_WhatTheHostRequiresIsAlwaysLoaded(t *testing.T) {
	var all []Candidate
	var required []string
	for i := range 40 {
		n := fmt.Sprintf("action_%02d", i)
		all = append(all, library(n)...)
		required = append(required, n)
	}
	all = append(all, library("extra")...)
	got, _ := Focus(all, nil, FocusRequest{Required: required, Preferred: []string{"extra"}}, 500)
	if len(got) != 40 || slices.Contains(names(got), "extra") {
		t.Fatalf("over budget, the required stay and the preferred go: %d %v", len(got), names(got))
	}
}

func TestFocus_PreferredFillTheBudgetInTheHostsOrder(t *testing.T) {
	all := library("a", "b", "c", "d")
	one := all[0].Size
	got, _ := Focus(all, []string{"a"}, FocusRequest{Preferred: []string{"d", "c", "b"}}, 3*one)
	if want := []string{"a", "c", "d"}; !reflect.DeepEqual(names(got), want) {
		t.Fatalf("got %v, want %v", names(got), want)
	}
}

func TestFocus_TheSameScreenGivesTheSameList(t *testing.T) {
	all := library("a x", "b x", "c", "d y", "e")
	first, _ := Focus(all, []string{"e"}, FocusRequest{Required: []string{"c", "a"}, Preferred: []string{"y", "x"}}, 10000)
	for range 20 {
		again, _ := Focus(all, []string{"e"}, FocusRequest{Required: []string{"a", "c", "a"}, Preferred: []string{"y", "x", "y"}}, 10000)
		if !reflect.DeepEqual(names(first), names(again)) {
			t.Fatalf("%v then %v", names(first), names(again))
		}
	}
}

func TestFocus_TheSameCoreOpensEveryList(t *testing.T) {
	all := library("a", "b", "core1", "core2", "z")
	core := []string{"core2", "core1"}
	for _, f := range []FocusRequest{{}, {Required: []string{"a"}}, {Required: []string{"core1", "z"}}, {Preferred: []string{"b", "core2"}}} {
		got, _ := Focus(all, core, f, 10000)
		if !reflect.DeepEqual(names(got)[:2], core) || len(slices.Compact(slices.Sorted(slices.Values(names(got))))) != len(got) {
			t.Fatalf("%+v: %v", f, names(got))
		}
	}
}

func TestFocus_AToolIsNamedByItsNameItsFullNameOrItsGroup(t *testing.T) {
	all := library("lend loans", "renew loans", "lend_dvd")
	for _, name := range []string{"lend", "mcp_library.lend"} {
		if got, unknown := Focus(all, nil, FocusRequest{Required: []string{name}}, 1); !reflect.DeepEqual(names(got), []string{"lend"}) || len(unknown) != 0 {
			t.Fatalf("%s: %v %v", name, names(got), unknown)
		}
	}
	if got, _ := Focus(all, nil, FocusRequest{Required: []string{"loans"}}, 1); !reflect.DeepEqual(names(got), []string{"lend", "renew"}) {
		t.Fatalf("group: %v", names(got))
	}
}

func TestFocus_WhatDoesNotExistIsReportedAndChangesNothing(t *testing.T) {
	got, unknown := Focus(library("a"), []string{"a", "gone"}, FocusRequest{Required: []string{"nope", ""}, Preferred: []string{"never", "nope"}}, 10000)
	if !reflect.DeepEqual(names(got), []string{"a"}) || !reflect.DeepEqual(unknown, []string{"gone", "never", "nope"}) {
		t.Fatalf("got %v, unknown %v", names(got), unknown)
	}
}

func TestFocus_WithoutAnythingFromTheHostOnlyTheCore(t *testing.T) {
	if got, _ := Focus(library("a", "b"), []string{"b"}, FocusRequest{}, 10000); !reflect.DeepEqual(names(got), []string{"b"}) {
		t.Fatalf("got %v", names(got))
	}
	if got, _ := Focus(library("a"), nil, FocusRequest{}, 10000); len(got) != 0 {
		t.Fatalf("got %v", names(got))
	}
}

func TestFocus_AThousandToolsCostNoMoreThanTheBudget(t *testing.T) {
	var all []Candidate
	for i := range 1000 {
		all = append(all, library(fmt.Sprintf("tool_%04d everything", i))...)
	}
	got, _ := Focus(all, []string{"tool_0500"}, FocusRequest{Preferred: []string{"everything"}}, 8000)
	size := 0
	for _, s := range got {
		size += NewCandidate(s, "", nil, "gpt-4o").Size
	}
	if size > 8000 || len(got) < 10 {
		t.Fatalf("%d tools, about %d tokens", len(got), size)
	}
}

func BenchmarkFocus_AThousandTools(b *testing.B) {
	var all []Candidate
	for i := range 1000 {
		all = append(all, library(fmt.Sprintf("tool_%04d group_%d", i, i%20))...)
	}
	f := FocusRequest{Required: []string{"tool_0001", "tool_0002", "group_3"}, Preferred: []string{"group_4", "group_5"}}
	b.ReportAllocs()
	for b.Loop() {
		Focus(all, []string{"tool_0500"}, f, 10000)
	}
}

// A tool is sized with the tokenizer of the model that will read it: the exact count, never a share of its characters,
// unless no tokenizer covers the model.
func TestFocus_AToolIsSizedWithItsModelsTokenizer(t *testing.T) {
	spec := llm.ToolSpec{Name: "find_order", Description: "Use when the customer gives an order number. Returns the order, its items and its status."}
	b, _ := json.Marshal(spec)
	want, ok := tokencount.OfflineExactCount(string(b), "gpt-4o")
	if !ok {
		t.Fatal("gpt-4o has an offline tokenizer")
	}
	if c := NewCandidate(spec, "", nil, "gpt-4o"); !c.Exact || c.Size != want {
		t.Fatalf("gpt-4o: size %d exact %v, want the exact %d", c.Size, c.Exact, want)
	}
	if c := NewCandidate(spec, "", nil, "acme/unknown-model"); c.Exact {
		t.Fatalf("no tokenizer covers this model: the size must say it is not exact: %+v", c)
	}
}
