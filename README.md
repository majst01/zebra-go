# zebra-go

Type-safe Go for [zebra-rs](https://github.com/zebra-rs/zebra-rs)
configuration: build a config from Go structs, check it, and write it as the
YAML or JSON document `zebra-rs --config-file` reads.

```go
import zc "github.com/majst01/zebra-go/zebraconfig"

cfg := &zc.Config{
	System: &zc.System{Hostname: "s"},
	Interface: []zc.Interface{
		{IfName: "lo", IPv4: &zc.InterfaceIPv4{Address: []string{"10.0.0.1/32"}}},
	},
	Router: &zc.Router{ISIS: &zc.RouterISIS{
		NET:            "49.0000.0000.0000.0001.00",
		IsType:         zc.RouterISISIsTypeLevel2Only,
		SegmentRouting: &zc.RouterISISSegmentRouting{MPLS: &zc.RouterISISSegmentRoutingMPLS{}},
		TERouterID:     netip.MustParseAddr("10.0.0.1"),
		Interface: []zc.RouterISISInterface{{
			IfName: "lo",
			IPv4: &zc.RouterISISInterfaceIPv4{
				Enabled:   zc.Ptr(true),
				PrefixSID: &zc.RouterISISInterfaceIPv4PrefixSID{Index: zc.Ptr[uint32](100)},
			},
		}},
	}},
}

if err := cfg.Validate(); err != nil { // pure Go
    log.Fatal(err)
}
if err := cfg.Check(ctx, nil); err != nil { // zebra-rs --check-config
   log.Fatal(err)
}
doc, _ := cfg.ToYAML() // or ToJSON; FromYAML / FromJSON read them back

if err := cfg.Apply(ctx, nil); err != nil { // vtyctl apply -f, on unix:zebra-rs/vty
	log.Fatal(err)
}
```

## Where the types come from

The types are not written by hand, and they are not generated from the
`.yang` files either. zebra-rs resolves its ~50 YANG modules with its own
parser (features, augments, groupings, choices, zebra's own types), and
prints the tree a config document is checked against:

```
zebra-rs --dump-schema > schema/zebra-rs-schema.json
```

`cmd/zebra-gen` turns that document into `zebraconfig/zz_generated.go`:

| schema                                   | Go                                                                       |
|------------------------------------------|--------------------------------------------------------------------------|
| container                                | `*Struct` (a presence container is written `{}` when empty)              |
| list                                     | `[]Struct`, its key leaves first; a list keyed by its only leaf is `[]T` |
| leaf: number, boolean                    | `*uint32`, `*bool`, … (`zc.Ptr(v)`), so 0 and false can be set           |
| leaf: string, union, leafref             | `string`, `""` = unset                                                   |
| leaf: enumeration                        | a named string type with one constant per value                          |
| leaf: `inet:*-address` / `inet:*-prefix` | `netip.Addr` / `netip.Prefix`                                            |
| leaf: empty                              | `zc.Empty`, written `name: null`                                         |
| `ext:help`                               | the field's doc comment                                                  |

## Validation

- **`Validate()`** checks, in Go and without zebra-rs, every constraint the
  schema states: value types, ranges, lengths, patterns, enumerations,
  address families, union members, mandatory leaves, list keys and their
  uniqueness, element counts, and the exclusion of a choice's cases. Errors
  carry a path such as `router.isis.interface[s-n1].metric`.
- **`Check(ctx, opts)`** runs `zebra-rs --check-config - --check-format json`.
  This is the authoritative answer: the schema, plus the rules a commit
  checks across leaves (a DHCP and a static address on one interface, label
  blocks, E-Tree's data-plane requirement, …). Nothing is started; the
  binary reads its schema and exits. `CheckDocument` does the same for a
  document in any format zebra-rs reads.

## Applying

**`Apply(ctx, opts)`** makes the config the running configuration of a
running zebra-rs, as `vtyctl apply -f` does: it streams the YAML document
to the `vty.Apply` gRPC service, and zebra-rs replaces its configuration
with it and commits it. Anything the config does not hold is deleted.
`opts.Endpoint` takes the forms `vtyctl --host` does (`unix:NAME`,
`unix:/PATH`, `tcp:HOST:PORT`, …) and defaults to the abstract socket
`unix:zebra-rs/vty`, which is per network namespace. The caller needs the
admin role on the VTY. A refused config is an `*ApplyError` carrying
zebra-rs's reason. `ApplyDocument` sends a document in any format,
`set`/`delete` lines included.

`FromYAML` and `FromJSON` read a document strictly, as zebra-rs does: an
unknown key is an error, with its line. They also accept zebra-rs's short
forms (`segment-routing: mpls`, a list entry given by its key alone).

## Updating to a new zebra-rs

```
make update-schema ZEBRA_RS=/path/to/zebra-rs ZEBRA_YANG=/path/to/yang [FEATURES="insomnia"]
make test-zebra    # every test, checking with that zebra-rs
```

The schema needs a zebra-rs that has `--dump-schema` and `--check-config`.
`SchemaVersion` says which zebra-rs the types were generated from. CI fails
when `zz_generated.go` does not match the vendored schema.
