package zebraconfig

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func playsetFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("testdata/playset/*/*.yaml")
	if err != nil || len(files) < 20 {
		t.Fatalf("playset fixtures: %v (%d)", err, len(files))
	}
	return files
}

// Every playset config reads into a Config, is valid, and is written
// back (as YAML and as JSON) meaning exactly what it did.
func TestPlaysetRoundTrip(t *testing.T) {
	for _, file := range playsetFiles(t) {
		t.Run(file, func(t *testing.T) {
			orig, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := FromYAML(orig)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			out, err := cfg.ToYAML()
			if err != nil {
				t.Fatal(err)
			}
			sameLines(t, "yaml", flatten(t, orig), flatten(t, out))

			js, err := cfg.ToJSON()
			if err != nil {
				t.Fatal(err)
			}
			back, err := FromJSON(js)
			if err != nil {
				t.Fatalf("FromJSON: %v\n%s", err, js)
			}
			out2, _ := back.ToYAML()
			sameLines(t, "json", flatten(t, orig), flatten(t, out2))
		})
	}
}

// isisSrmplsS is playset/isis-srmpls/s.yaml, written in Go.
func isisSrmplsS() *Config {
	iface := func(name, addr string) Interface {
		return Interface{IfName: name, IPv4: &InterfaceIPv4{Address: []string{addr}}}
	}
	isisIf := func(name string, metric uint32) RouterISISInterface {
		return RouterISISInterface{
			IfName: name,
			IPv4:   &RouterISISInterfaceIPv4{Enabled: new(true)},
			Metric: new(metric),
		}
	}
	return &Config{
		Interface: []Interface{
			iface("lo", "10.0.0.1/32"),
			iface("s-e1", "172.16.0.2/24"),
			iface("s-n1", "192.168.0.1/24"),
			iface("s-n2", "192.168.3.1/24"),
			iface("s-n3", "192.168.1.1/24"),
		},
		System: &System{Hostname: "s"},
		Router: &Router{
			ISIS: &RouterISIS{
				NET:            "49.0000.0000.0000.0001.00",
				Hostname:       "s",
				IsType:         RouterISISIsTypeLevel2Only,
				SegmentRouting: &RouterISISSegmentRouting{MPLS: &RouterISISSegmentRoutingMPLS{}},
				TERouterID:     netip.MustParseAddr("10.0.0.1"),
				Interface: []RouterISISInterface{
					{
						IfName: "lo",
						IPv4: &RouterISISInterfaceIPv4{
							Enabled:   new(true),
							PrefixSID: &RouterISISInterfaceIPv4PrefixSID{Index: new(uint32(100))},
						},
					},
					isisIf("s-n1", 1),
					isisIf("s-n2", 1),
					isisIf("s-n3", 1000),
				},
			},
			Static: &RouterStatic{
				IPv4: &RouterStaticIPv4{
					Route: []RouterStaticIPv4Route{{
						Prefix:  netip.MustParsePrefix("172.16.1.0/24"),
						Nexthop: []RouterStaticIPv4RouteNexthop{{Address: "10.0.0.8"}},
					}},
				},
			},
		},
	}
}

func TestBuildPlaysetConfigInGo(t *testing.T) {
	cfg := isisSrmplsS()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	out, err := cfg.ToYAML()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/playset/isis-srmpls/s.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sameLines(t, "s.yaml", flatten(t, want), flatten(t, out))
}

func validationMessages(t *testing.T, cfg *Config) string {
	t.Helper()
	err := cfg.Validate()
	if err == nil {
		return ""
	}
	if _, ok := errors.AsType[ValidationErrors](err); !ok {
		t.Fatalf("not ValidationErrors: %T", err)
	}
	return err.Error()
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want string // substring of the error; "" for valid
	}{
		{"valid", isisSrmplsS(), ""},
		{
			"pattern",
			&Config{Router: &Router{ISIS: &RouterISIS{NET: "49.0000"}}},
			`router.isis.net: "49.0000": not an NSAP address`,
		},
		{
			"enumeration",
			&Config{Router: &Router{ISIS: &RouterISIS{IsType: "level-3"}}},
			`router.isis.is-type: "level-3": not one of level-1, level-1-2, level-2-only`,
		},
		{
			"address family",
			&Config{Router: &Router{ISIS: &RouterISIS{TERouterID: netip.MustParseAddr("2001:db8::1")}}},
			"router.isis.te-router-id: 2001:db8::1: not an IPv4 address",
		},
		{
			"union",
			&Config{Interface: []Interface{{IfName: "eth0", IPv4: &InterfaceIPv4{Address: []string{"bogus"}}}}},
			`interface[eth0].ipv4.address[0]: "bogus": matches no member of the union`,
		},
		{
			"list key missing",
			&Config{Interface: []Interface{{IPv4: &InterfaceIPv4{Address: []string{"10.0.0.1/32"}}}}},
			"interface[0]: list entry is missing its key",
		},
		{
			"duplicate list entry",
			&Config{Interface: []Interface{{IfName: "lo"}, {IfName: "lo"}}},
			"interface[lo]: duplicate list entry",
		},
		{
			"mandatory",
			&Config{Router: &Router{BGP: &RouterBGP{Global: &RouterBGPGlobal{RouterID: netip.MustParseAddr("10.0.0.1")}}}},
			"router.bgp.global.as: is mandatory",
		},
		{
			"choice",
			&Config{Router: &Router{BGP: &RouterBGP{
				Global: &RouterBGPGlobal{AS: new(uint32(65001))},
				Neighbor: []RouterBGPNeighbor{{
					RemoteAddress: netip.MustParseAddr("10.0.0.2"),
					AllowasIn:     &RouterBGPNeighborAllowasIn{Count: new(uint8(2)), Origin: true},
				}},
			}}},
			"choice mode: cases count (count) and origin (origin) exclude each other",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := validationMessages(t, c.cfg)
			if c.want == "" {
				if got != "" {
					t.Fatalf("want valid, got:\n%s", got)
				}
				return
			}
			if !strings.Contains(got, c.want) {
				t.Fatalf("want %q in:\n%s", c.want, got)
			}
		})
	}
}

func TestRange(t *testing.T) {
	cfg := &Config{Router: &Router{ISIS: &RouterISIS{LSPMTU: new(uint16(100))}}}
	got := validationMessages(t, cfg)
	if !strings.Contains(got, `router.isis.lsp-mtu: "100": not in 400..9490`) {
		t.Fatalf("lsp-mtu 100 not refused by its range: %q", got)
	}
	cfg.Router.ISIS.LSPMTU = new(uint16(1500))
	if got := validationMessages(t, cfg); got != "" {
		t.Fatalf("lsp-mtu 1500 refused: %s", got)
	}
}

// The short forms zebra-rs reads: a container given the name of its
// presence child, and a key-only list given as mappings of its key.
func TestShortForms(t *testing.T) {
	cfg, err := FromYAML([]byte("router:\n  isis:\n    segment-routing: mpls\n  bgp:\n    afi-safi:\n    - name: label-v4\n      network:\n      - prefix: 1.1.1.1/32\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Router.ISIS.SegmentRouting.MPLS == nil {
		t.Error("segment-routing: mpls not read as the presence container")
	}
	if n := cfg.Router.BGP.AFISAFI[0].Network; len(n) != 1 || n[0] != "1.1.1.1/32" {
		t.Errorf("network read as %#v", n)
	}
}

func TestDecodeErrors(t *testing.T) {
	_, err := FromYAML([]byte("system:\n  hostname: s\n  hostnam: t\nrouter:\n  isis:\n    interface:\n    - if-name: lo\n      metric: foo\n"))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"line 3: system: unknown key `hostnam`", `line 8: router.isis.interface[0].metric: "foo" is not a uint32`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in:\n%v", want, err)
		}
	}
}

func TestEmptyAndPresence(t *testing.T) {
	cfg := &Config{Router: &Router{BGP: &RouterBGP{
		Global: &RouterBGPGlobal{AS: new(uint32(65001))},
		Neighbor: []RouterBGPNeighbor{{
			RemoteAddress: netip.MustParseAddr("10.0.0.2"),
			AllowasIn:     &RouterBGPNeighborAllowasIn{Origin: true},
		}},
	}}}
	out, err := cfg.ToYAML()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "origin: null") {
		t.Fatalf("empty leaf not written as null:\n%s", out)
	}
	back, err := FromYAML(out)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Router.BGP.Neighbor[0].AllowasIn.Origin {
		t.Fatal("empty leaf lost on the way back")
	}

	s := isisSrmplsS()
	out, _ = s.ToYAML()
	if !strings.Contains(string(out), "mpls: {}") {
		t.Fatalf("presence container not written as {}:\n%s", out)
	}
	back, _ = FromYAML(out)
	if back.Router.ISIS.SegmentRouting.MPLS == nil {
		t.Fatal("presence container lost on the way back")
	}
}

// zebraRS finds a zebra-rs to check with: $ZEBRA_RS_BIN, or zebra-rs on
// PATH; $ZEBRA_RS_YANG is its --yang-path.
func zebraRS(t *testing.T) *CheckOptions {
	t.Helper()
	bin := os.Getenv("ZEBRA_RS_BIN")
	if bin == "" {
		var err error
		if bin, err = exec.LookPath("zebra-rs"); err != nil {
			t.Skip("no zebra-rs: set ZEBRA_RS_BIN (and ZEBRA_RS_YANG) to run")
		}
	}
	opts := &CheckOptions{Binary: bin, YangPath: os.Getenv("ZEBRA_RS_YANG")}
	if err := CheckDocument(context.Background(), nil, opts); err != nil {
		if _, ok := errors.AsType[*CheckError](err); !ok {
			t.Skipf("%s cannot check: %v", bin, err)
		}
	}
	return opts
}

func TestCheck(t *testing.T) {
	opts := zebraRS(t)
	ctx := context.Background()
	if err := isisSrmplsS().Check(ctx, opts); err != nil {
		t.Fatal(err)
	}
	// Valid for the schema, refused by a commit rule: DHCP and a static
	// address on one interface.
	cfg := &Config{Interface: []Interface{{
		IfName: "eth0",
		IPv4:   &InterfaceIPv4{Address: []string{"dhcp", "10.0.0.1/24"}},
	}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	err := cfg.Check(ctx, opts)
	var ce *CheckError
	if !errors.As(err, &ce) || len(ce.Problems) == 0 {
		t.Fatalf("want a CheckError, got %v", err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "dhcp") {
		t.Fatalf("unexpected problems: %v", err)
	}
}

// Every playset config, written by this package, is one zebra-rs takes.
func TestCheckPlaysetRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("one zebra-rs run per playset config")
	}
	opts := zebraRS(t)
	for _, file := range playsetFiles(t) {
		orig, _ := os.ReadFile(file)
		cfg, err := FromYAML(orig)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Check(context.Background(), opts); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}
