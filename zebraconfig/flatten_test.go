package zebraconfig

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v4"
)

// schemaNode is a node of the schema document, for the tests' own
// reading of a config document the way zebra-rs reads it.
type schemaNode struct {
	Name     string        `json:"name"`
	Kind     string        `json:"kind"`
	Keys     []string      `json:"keys"`
	Children []*schemaNode `json:"children"`
}

var (
	schemaOnce sync.Once
	schemaRoot *schemaNode
)

func loadSchema(t *testing.T) *schemaNode {
	t.Helper()
	schemaOnce.Do(func() {
		raw, err := os.ReadFile("../schema/zebra-rs-schema.json")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Root *schemaNode `json:"root"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		schemaRoot = doc.Root
	})
	return schemaRoot
}

// flatten turns a document into the sorted `set …` lines zebra-rs makes
// of it (config/json.rs spanned_to_list): what two documents mean is
// the same when these are.
func flatten(t *testing.T, doc []byte) []string {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal(doc, &n); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		walk(t, loadSchema(t), nil, n.Content[0], &lines)
	}
	sort.Strings(lines)
	return lines
}

func walk(t *testing.T, e *schemaNode, p []string, n *yaml.Node, lines *[]string) {
	switch {
	case isNull(n):
		*lines = append(*lines, "set "+strings.Join(p, " "))
	case n.Kind == yaml.ScalarNode:
		*lines = append(*lines, "set "+strings.Join(append(p[:len(p):len(p)], n.Value), " "))
	case n.Kind == yaml.SequenceNode:
		for _, c := range n.Content {
			walk(t, e, p, c, lines)
		}
	case n.Kind == yaml.MappingNode:
		if len(n.Content) == 0 && e.Kind == "presence-container" {
			*lines = append(*lines, "set "+strings.Join(p, " "))
			return
		}
		p = p[:len(p):len(p)]
		var keys []string
		if len(e.Keys) > 0 {
			keys = e.Keys[:1]
		}
		for _, k := range keys {
			found := false
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == k {
					p = append(p, n.Content[i+1].Value)
					found = true
				}
			}
			if !found {
				t.Fatalf("%v: list entry without key %s", p, k)
			}
		}
		if len(keys) > 0 {
			*lines = append(*lines, "set "+strings.Join(p, " "))
		}
	outer:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			for _, key := range keys {
				if key == k {
					continue outer
				}
			}
			for _, c := range e.Children {
				if c.Name == k {
					walk(t, c, append(p[:len(p):len(p)], k), n.Content[i+1], lines)
					continue outer
				}
			}
			t.Fatalf("%v: unknown key %s", p, k)
		}
	}
}

func sameLines(t *testing.T, name string, want, got []string) {
	t.Helper()
	if strings.Join(want, "\n") == strings.Join(got, "\n") {
		return
	}
	w := map[string]bool{}
	for _, l := range want {
		w[l] = true
	}
	g := map[string]bool{}
	for _, l := range got {
		g[l] = true
	}
	for _, l := range want {
		if !g[l] {
			t.Errorf("%s: lost   %s", name, l)
		}
	}
	for _, l := range got {
		if !w[l] {
			t.Errorf("%s: gained %s", name, l)
		}
	}
}
