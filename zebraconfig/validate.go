package zebraconfig

import (
	"fmt"
	"math/big"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ValidationError is one constraint of the schema a configuration
// breaks, at a path such as `router.isis.interface[s-n1].metric`.
type ValidationError struct {
	Path    string
	Message string
}

func (e ValidationError) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

// ValidationErrors are all the problems Validate found.
type ValidationErrors []ValidationError

func (es ValidationErrors) Error() string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = e.Error()
	}
	return strings.Join(parts, "\n")
}

// Validate checks c against every constraint the schema states that can
// be checked without zebra-rs: value types, ranges, lengths, patterns,
// enumerations, mandatory leaves, list keys and their uniqueness,
// element counts and the exclusion of a choice's cases. It returns nil
// or ValidationErrors.
//
// What only a commit can tell (leafref targets, `must` expressions,
// the rules zebra-rs checks across leaves) is left to Check.
func (c *Config) Validate() error {
	v := &validator{}
	c.validate(v, "")
	if len(v.errs) == 0 {
		return nil
	}
	return v.errs
}

type validator struct {
	errs ValidationErrors
}

func (v *validator) add(path, format string, args ...any) {
	v.errs = append(v.errs, ValidationError{Path: path, Message: fmt.Sprintf(format, args...)})
}

func join(p, name string) string {
	if p == "" {
		return name
	}
	return p + "." + name
}

// item names a list entry by its key, or a leaf-list entry by index.
func item(p string, i int, key string) string {
	if key != "" {
		return fmt.Sprintf("%s[%s]", p, key)
	}
	return fmt.Sprintf("%s[%d]", p, i)
}

func (v *validator) mandatory(path string, set bool) {
	if !set {
		v.add(path, "is mandatory")
	}
}

func (v *validator) count(path string, n int, min, max uint64) {
	if uint64(n) < min {
		v.add(path, "has %d entries, at least %d needed", n, min)
	}
	if max > 0 && uint64(n) > max {
		v.add(path, "has %d entries, at most %d allowed", n, max)
	}
}

func (v *validator) unique(path string, keys []string) {
	seen := make(map[string]bool, len(keys))
	for i, k := range keys {
		if k == "" {
			v.add(item(path, i, ""), "list entry is missing its key")
			continue
		}
		if seen[k] {
			v.add(item(path, i, k), "duplicate list entry")
		}
		seen[k] = true
	}
}

type choiceCase struct {
	name   string
	fields []string
	set    bool
}

func (v *validator) choice(path, choice string, cases []choiceCase) {
	var set []string
	for _, c := range cases {
		if c.set {
			set = append(set, fmt.Sprintf("%s (%s)", c.name, strings.Join(c.fields, ", ")))
		}
	}
	if len(set) > 1 {
		v.add(path, "choice %s: cases %s exclude each other", choice, strings.Join(set, " and "))
	}
}

// keyString renders the key leaves of a list entry; "" when one is unset.
func keyString(keys ...any) string {
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		s, ok := scalarString(reflect.ValueOf(k))
		if !ok {
			return ""
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

// isSet reports whether a field holds a value a document would carry.
func isSet(x any) bool {
	rv := reflect.ValueOf(x)
	switch rv.Kind() {
	case reflect.Invalid:
		return false
	case reflect.Pointer, reflect.Interface:
		return !rv.IsNil()
	case reflect.Slice, reflect.Map:
		return rv.Len() > 0
	default:
		return !rv.IsZero()
	}
}

// spec is a leaf type as the schema states it.
type spec struct {
	kind    string
	typedef string
	pattern *regexp.Regexp
	ranges  []interval
	lengths []interval
	enums   []string
	union   []*spec
}

// interval bounds are numbers or "min"/"max".
type interval [2]string

func pattern(p string) *regexp.Regexp {
	return regexp.MustCompile("^(?:" + p + ")$")
}

// leaf checks one leaf value (or leaf-list element) against its spec.
func (v *validator) leaf(path string, x any, sp *spec) {
	if sp == nil {
		return
	}
	rv := reflect.ValueOf(x)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return
		}
		rv = rv.Elem()
	}
	switch val := rv.Interface().(type) {
	case netip.Addr:
		if !val.IsValid() {
			return
		}
		if msg := checkAddr(val, sp.kind); msg != "" {
			v.add(path, "%s: %s", val, msg)
		}
		return
	case netip.Prefix:
		if !val.IsValid() {
			return
		}
		if msg := checkAddr(val.Addr(), sp.kind); msg != "" {
			v.add(path, "%s: %s", val, msg)
		}
		return
	}
	s, ok := scalarString(rv)
	if !ok || s == "" && rv.Kind() == reflect.String {
		return
	}
	if msg := sp.check(s); msg != "" {
		v.add(path, "%q: %s", s, msg)
	}
}

func checkAddr(a netip.Addr, kind string) string {
	switch {
	case strings.HasPrefix(kind, "ipv4") && !a.Is4():
		return "not an IPv4 address"
	case strings.HasPrefix(kind, "ipv6") && !(a.Is6() && !a.Is4In6()):
		return "not an IPv6 address"
	}
	return ""
}

var (
	macRe  = regexp.MustCompile(`^[0-9a-fA-F]{2}(:[0-9a-fA-F]{2}){5}$`)
	nsapRe = regexp.MustCompile(`^[0-9a-fA-F]{2}(\.[0-9a-fA-F]{4}){3,9}\.[0-9a-fA-F]{2}$`)
	decRe  = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
)

// check returns why s is not a value of sp, or "".
func (sp *spec) check(s string) string {
	switch sp.kind {
	case "union":
		var why []string
		for _, m := range sp.union {
			msg := m.check(s)
			if msg == "" {
				return ""
			}
			why = append(why, msg)
		}
		return "matches no member of the union (" + strings.Join(why, "; ") + ")"
	case "boolean":
		if s != "true" && s != "false" {
			return "not a boolean"
		}
		return ""
	case "enumeration":
		if slices.Contains(sp.enums, s) {
			return ""
		}
		return "not one of " + strings.Join(sp.enums, ", ")
	case "uint8", "uint16", "uint32", "uint64", "int8", "int16", "int32", "int64":
		n, ok := new(big.Int).SetString(s, 10)
		if !ok {
			return "not an integer"
		}
		lo, hi := typeBounds(sp.kind)
		if n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
			return fmt.Sprintf("out of the range of %s", sp.kind)
		}
		if len(sp.ranges) > 0 && !inIntervals(n, sp.ranges, lo, hi) {
			return "not in " + renderIntervals(sp.ranges)
		}
		return ""
	case "decimal64":
		if !decRe.MatchString(s) {
			return "not a decimal number"
		}
		return ""
	case "ipv4-address", "ipv6-address", "ip-address":
		a, err := netip.ParseAddr(s)
		if err != nil {
			return "not an IP address"
		}
		return checkAddr(a, sp.kind)
	case "ipv4-prefix", "ipv6-prefix", "ip-prefix":
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return "not an IP prefix"
		}
		return checkAddr(p.Addr(), sp.kind)
	case "mac-address":
		if !macRe.MatchString(s) {
			return "not a MAC address"
		}
	case "nsap-address":
		if !nsapRe.MatchString(s) {
			return "not an NSAP address"
		}
	}
	if len(sp.lengths) > 0 {
		n := big.NewInt(int64(utf8.RuneCountInString(s)))
		if !inIntervals(n, sp.lengths, big.NewInt(0), new(big.Int).SetUint64(^uint64(0))) {
			return "length not in " + renderIntervals(sp.lengths)
		}
	}
	if sp.pattern != nil && !sp.pattern.MatchString(s) {
		return "does not match " + strings.TrimSuffix(strings.TrimPrefix(sp.pattern.String(), "^(?:"), ")$")
	}
	return ""
}

func typeBounds(kind string) (*big.Int, *big.Int) {
	bits, _ := strconv.Atoi(strings.TrimLeft(kind, "uint"))
	if strings.HasPrefix(kind, "u") {
		hi := new(big.Int).Lsh(big.NewInt(1), uint(bits))
		return big.NewInt(0), hi.Sub(hi, big.NewInt(1))
	}
	hi := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	lo := new(big.Int).Neg(hi)
	return lo, hi.Sub(hi, big.NewInt(1))
}

func bound(s string, lo, hi *big.Int) *big.Int {
	switch s {
	case "min":
		return lo
	case "max":
		return hi
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return lo
	}
	return n
}

func inIntervals(n *big.Int, ivs []interval, lo, hi *big.Int) bool {
	for _, iv := range ivs {
		if n.Cmp(bound(iv[0], lo, hi)) >= 0 && n.Cmp(bound(iv[1], lo, hi)) <= 0 {
			return true
		}
	}
	return false
}

func renderIntervals(ivs []interval) string {
	parts := make([]string, len(ivs))
	for i, iv := range ivs {
		if iv[0] == iv[1] {
			parts[i] = iv[0]
		} else {
			parts[i] = iv[0] + ".." + iv[1]
		}
	}
	return strings.Join(parts, "|")
}
