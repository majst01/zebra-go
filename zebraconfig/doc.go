// Package zebraconfig is the zebra-rs configuration as Go types.
//
// The types are generated from the schema zebra-rs itself resolves
// (`zebra-rs --dump-schema`), so a Config holds exactly what a zebra-rs
// YAML or JSON config file can: one struct per container and list,
// named in schema order, with the YANG names as keys.
//
//	cfg := &zebraconfig.Config{
//		System: &zebraconfig.System{Hostname: "s"},
//		Interface: []zebraconfig.Interface{{
//			IfName: "lo",
//			IPv4:   &zebraconfig.InterfaceIPv4{Address: []string{"10.0.0.1/32"}},
//		}},
//	}
//	if err := cfg.Validate(); err != nil { ... }   // schema constraints, in Go
//	if err := cfg.Check(ctx, nil); err != nil { ... } // zebra-rs --check-config
//	doc, _ := cfg.ToYAML()                         // zebra-rs --config-file input
//	if err := cfg.Apply(ctx, nil); err != nil { ... } // vtyctl apply to a running zebra-rs
//
// Leaves map to Go types as follows:
//   - number and boolean leaves are pointers, so that 0 and false can be
//     configured (Ptr helps);
//   - strings, enumerations and unions are values, "" meaning unset;
//   - inet address and prefix typedefs are netip.Addr and netip.Prefix;
//   - an empty leaf is Empty;
//   - a list keyed by its only leaf is a slice of that leaf's type.
//
// Regenerate after a schema change with `go generate ./...`.
package zebraconfig

//go:generate go run ../cmd/zebra-gen -schema ../schema/zebra-rs-schema.json -out zz_generated.go
