package zebraconfig

import (
	"bytes"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Empty is a leaf of YANG type empty: it is configured or it is not. A
// document carries a configured one as `name: null`.
type Empty bool

// Ptr returns a pointer to v, for the number and boolean leaves:
//
//	Metric: zebraconfig.Ptr[uint32](10)
//
//go:fix inline
func Ptr[T any](v T) *T { return new(v) }

// ToYAML renders c as the YAML document zebra-rs reads with
// --config-file, in schema order.
func (c *Config) ToYAML() ([]byte, error) {
	n, err := encodeDocument(c)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ToJSON renders c as the JSON document zebra-rs reads, in schema order.
func (c *Config) ToJSON() ([]byte, error) {
	n, err := encodeDocument(c)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writeJSON(&buf, n, "")
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

// FromYAML reads a zebra-rs YAML document. A key the schema does not
// have is an error, with its line, as it is for zebra-rs.
func FromYAML(doc []byte) (*Config, error) {
	var n yaml.Node
	if err := yaml.Unmarshal(doc, &n); err != nil {
		return nil, err
	}
	c := &Config{}
	if n.Kind == 0 {
		return c, nil
	}
	if n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return c, nil
		}
		n = *n.Content[0]
	}
	if isNull(&n) {
		return c, nil
	}
	var errs DecodeErrors
	decode(&n, reflect.ValueOf(c).Elem(), "", &errs)
	if len(errs) > 0 {
		return nil, errs
	}
	return c, nil
}

// FromJSON reads a zebra-rs JSON document.
func FromJSON(doc []byte) (*Config, error) {
	if !json.Valid(doc) {
		return nil, fmt.Errorf("invalid JSON document")
	}
	// A JSON document is a YAML one, and reading it as such keeps the
	// lines for the errors.
	return FromYAML(doc)
}

// DecodeError is one part of a document that does not fit the schema.
type DecodeError struct {
	Line    int
	Path    string
	Message string
}

func (e DecodeError) Error() string {
	loc := e.Path
	if e.Line > 0 {
		loc = fmt.Sprintf("line %d: %s", e.Line, e.Path)
	}
	if loc == "" {
		return e.Message
	}
	return loc + ": " + e.Message
}

// DecodeErrors are all the problems FromYAML or FromJSON found.
type DecodeErrors []DecodeError

func (es DecodeErrors) Error() string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = e.Error()
	}
	return strings.Join(parts, "\n")
}

// fieldInfo is a struct field as the tags describe it.
type fieldInfo struct {
	index    int
	name     string
	key      bool
	presence bool
	// keyOnly: the key leaf of a list generated as a slice of it.
	keyOnly string
}

func fieldsOf(t reflect.Type) []fieldInfo {
	out := make([]fieldInfo, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		tag := sf.Tag.Get("yaml")
		if tag == "" || tag == "-" || !sf.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		fi := fieldInfo{index: i, name: name}
		for opt := range strings.SplitSeq(sf.Tag.Get("zebra"), ",") {
			switch k, v, _ := strings.Cut(opt, "="); k {
			case "key":
				fi.key = true
			case "presence":
				fi.presence = true
			case "keyonly":
				fi.keyOnly = v
			}
		}
		out = append(out, fi)
	}
	return out
}

var (
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	emptyType       = reflect.TypeOf(Empty(false))
)

func encodeDocument(c *Config) (*yaml.Node, error) {
	if c == nil {
		c = &Config{}
	}
	n, _, err := encode(reflect.ValueOf(c).Elem(), false)
	if err != nil {
		return nil, err
	}
	if n == nil {
		n = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	return n, nil
}

// encode renders v; ok is false when it holds nothing a document carries.
func encode(v reflect.Value, presence bool) (*yaml.Node, bool, error) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return nil, false, nil
		}
		return encode(v.Elem(), presence)
	case reflect.Slice:
		if v.Len() == 0 {
			return nil, false, nil
		}
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for i := 0; i < v.Len(); i++ {
			n, ok, err := encode(v.Index(i), false)
			if err != nil {
				return nil, false, err
			}
			if ok {
				seq.Content = append(seq.Content, n)
			}
		}
		return seq, len(seq.Content) > 0, nil
	}
	if v.Type() == emptyType {
		if !v.Bool() {
			return nil, false, nil
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, true, nil
	}
	if v.Kind() == reflect.Struct && !v.Type().Implements(textMarshaler) {
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, f := range fieldsOf(v.Type()) {
			n, ok, err := encode(v.Field(f.index), f.presence)
			if err != nil {
				return nil, false, fmt.Errorf("%s: %w", f.name, err)
			}
			if ok {
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: f.name}, n)
			}
		}
		// A presence container is configuration even when empty; a
		// plain one only through its children.
		return m, len(m.Content) > 0 || presence, nil
	}
	s, ok := scalarString(v)
	if !ok {
		return nil, false, nil
	}
	tag := "!!str"
	switch v.Kind() {
	case reflect.Bool:
		tag = "!!bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		tag = "!!int"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: s}, true, nil
}

// scalarString renders a leaf value; ok is false when it is unset.
func scalarString(v reflect.Value) (string, bool) {
	if !v.IsValid() {
		return "", false
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return "", false
		}
		v = v.Elem()
	}
	if v.Type().Implements(textMarshaler) {
		if v.IsZero() {
			return "", false
		}
		b, err := v.Interface().(encoding.TextMarshaler).MarshalText()
		if err != nil || len(b) == 0 {
			return "", false
		}
		return string(b), true
	}
	switch v.Kind() {
	case reflect.String:
		return v.String(), v.String() != ""
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10), true
	}
	return "", false
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Style == 0 &&
		(n.Tag == "!!null" || n.Value == "" || n.Value == "~" || strings.EqualFold(n.Value, "null"))
}

func decode(n *yaml.Node, v reflect.Value, path string, errs *DecodeErrors) {
	fail := func(format string, args ...any) {
		*errs = append(*errs, DecodeError{Line: n.Line, Path: path, Message: fmt.Sprintf(format, args...)})
	}
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if v.Type() == emptyType {
		v.SetBool(true)
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		// `mpls:` (null) and `mpls: {}` both configure a presence
		// container.
		if isNull(n) && v.Elem().Kind() == reflect.Struct && !v.Type().Implements(textUnmarshaler) {
			return
		}
		decode(n, v.Elem(), path, errs)
		return
	case reflect.Slice:
		items := []*yaml.Node{n}
		if n.Kind == yaml.SequenceNode {
			items = n.Content
		}
		for i, it := range items {
			e := reflect.New(v.Type().Elem()).Elem()
			decode(it, e, fmt.Sprintf("%s[%d]", path, i), errs)
			v.Set(reflect.Append(v, e))
		}
		return
	}
	if v.Kind() == reflect.Struct && !reflect.PointerTo(v.Type()).Implements(textUnmarshaler) {
		fields := fieldsOf(v.Type())
		if n.Kind == yaml.ScalarNode {
			// A list entry given by its key alone.
			for _, f := range fields {
				if f.key {
					decode(n, v.Field(f.index), join(path, f.name), errs)
					return
				}
			}
			// A container given the name of a child that holds no
			// value, as `segment-routing: mpls` sets the presence
			// container `segment-routing mpls`.
			for _, f := range fields {
				fv := v.Field(f.index)
				if f.name != n.Value {
					continue
				}
				if f.presence || fv.Type() == emptyType {
					decode(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null", Line: n.Line}, fv, join(path, f.name), errs)
					return
				}
			}
			fail("a scalar where a mapping is expected")
			return
		}
		if n.Kind != yaml.MappingNode {
			fail("a mapping is expected")
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			found := false
			for _, f := range fields {
				if f.name == k.Value {
					if f.keyOnly != "" {
						val = keyOnlyItems(val, f.keyOnly)
					}
					decode(val, v.Field(f.index), join(path, f.name), errs)
					found = true
					break
				}
			}
			if !found {
				*errs = append(*errs, DecodeError{Line: k.Line, Path: path, Message: fmt.Sprintf("unknown key `%s`", k.Value)})
			}
		}
		return
	}
	if n.Kind != yaml.ScalarNode {
		fail("a scalar is expected")
		return
	}
	s := n.Value
	if reflect.PointerTo(v.Type()).Implements(textUnmarshaler) {
		if err := v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
			fail("%v", err)
		}
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Bool:
		b, err := strconv.ParseBool(s)
		if err != nil || (s != "true" && s != "false") {
			fail("%q is not a boolean", s)
			return
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		i, err := strconv.ParseInt(s, 10, v.Type().Bits())
		if err != nil {
			fail("%q is not a %s", s, v.Type())
			return
		}
		v.SetInt(i)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u, err := strconv.ParseUint(s, 10, v.Type().Bits())
		if err != nil {
			fail("%q is not a %s", s, v.Type())
			return
		}
		v.SetUint(u)
	default:
		fail("cannot hold a %s", v.Type())
	}
}

// keyOnlyItems: the entries of a list keyed by its only leaf may be
// written as mappings of that leaf alone (`- prefix: 1.1.1.1/32`);
// they are read as the scalars they stand for.
func keyOnlyItems(n *yaml.Node, key string) *yaml.Node {
	one := func(it *yaml.Node) *yaml.Node {
		if it.Kind == yaml.MappingNode && len(it.Content) == 2 && it.Content[0].Value == key {
			return it.Content[1]
		}
		return it
	}
	if n.Kind != yaml.SequenceNode {
		return one(n)
	}
	out := *n
	out.Content = make([]*yaml.Node, len(n.Content))
	for i, it := range n.Content {
		out.Content[i] = one(it)
	}
	return &out
}

// writeJSON renders a node tree as JSON, keeping its order.
func writeJSON(buf *bytes.Buffer, n *yaml.Node, indent string) {
	inner := indent + "  "
	switch n.Kind {
	case yaml.MappingNode:
		if len(n.Content) == 0 {
			buf.WriteString("{}")
			return
		}
		buf.WriteString("{\n")
		for i := 0; i+1 < len(n.Content); i += 2 {
			buf.WriteString(inner)
			k, _ := json.Marshal(n.Content[i].Value)
			buf.Write(k)
			buf.WriteString(": ")
			writeJSON(buf, n.Content[i+1], inner)
			if i+2 < len(n.Content) {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString(indent + "}")
	case yaml.SequenceNode:
		buf.WriteString("[\n")
		for i, c := range n.Content {
			buf.WriteString(inner)
			writeJSON(buf, c, inner)
			if i+1 < len(n.Content) {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString(indent + "]")
	default:
		switch n.Tag {
		case "!!null":
			buf.WriteString("null")
		case "!!int", "!!bool":
			buf.WriteString(n.Value)
		default:
			s, _ := json.Marshal(n.Value)
			buf.Write(s)
		}
	}
}
