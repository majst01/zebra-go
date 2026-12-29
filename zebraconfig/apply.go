package zebraconfig

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protowire"
)

// DefaultEndpoint is the VTY endpoint zebra-rs listens on, and vtyctl
// dials, when none is given: the abstract Unix socket `zebra-rs/vty`,
// which is scoped by the network namespace of the process that dials it.
const DefaultEndpoint = "unix:zebra-rs/vty"

// ApplyOptions say which zebra-rs a document is applied to.
type ApplyOptions struct {
	// Endpoint is the zebra-rs VTY endpoint, in the forms `vtyctl
	// --host` takes: unix:NAME (abstract), unix:@NAME (abstract),
	// unix:/PATH (filesystem socket), tcp:HOST:PORT, tcp://HOST:PORT,
	// http://HOST:PORT, or a bare HOST (port 2666). "" is
	// DefaultEndpoint.
	Endpoint string
	// DialOptions are added to the ones Apply dials with.
	DialOptions []grpc.DialOption
}

// ApplyCode is zebra-rs's verdict on an applied document (vty.ApplyCode).
type ApplyCode int32

const (
	ApplyCodeApplied          ApplyCode = 0
	ApplyCodeFormatError      ApplyCode = 1
	ApplyCodeParseError       ApplyCode = 2
	ApplyCodeMissingMandatory ApplyCode = 3
)

func (c ApplyCode) String() string {
	switch c {
	case ApplyCodeApplied:
		return "applied"
	case ApplyCodeFormatError:
		return "format error"
	case ApplyCodeParseError:
		return "parse error"
	case ApplyCodeMissingMandatory:
		return "missing mandatory"
	}
	return fmt.Sprintf("apply code %d", int32(c))
}

// ApplyError is a document zebra-rs did not apply.
type ApplyError struct {
	Code ApplyCode
	// ExecCode is the vty.ExecCode of the line that failed.
	ExecCode int32
	// Description is zebra-rs's account of what failed: the refused
	// command, or the document's errors with their lines.
	Description string
}

func (e *ApplyError) Error() string {
	if e.Description == "" {
		return "zebra-rs did not apply the configuration: " + e.Code.String()
	}
	return "zebra-rs did not apply the configuration: " + e.Code.String() + ": " + e.Description
}

// Apply makes c the running configuration of a running zebra-rs, as
// `vtyctl apply -f` does with the document ToYAML writes: zebra-rs
// replaces its configuration with c and commits it, so anything c does
// not hold is deleted. The caller needs the admin role on the zebra-rs
// VTY. It returns nil, an *ApplyError, or the error that kept the
// document from zebra-rs.
//
// An empty Config is a document with nothing in it: applied, it deletes
// the whole running configuration.
func (c *Config) Apply(ctx context.Context, opts *ApplyOptions) error {
	doc, err := c.ToYAML()
	if err != nil {
		return err
	}
	return ApplyDocument(ctx, doc, opts)
}

// ApplyDocument sends doc to a running zebra-rs as `vtyctl apply -f`
// does. doc is in any format zebra-rs reads: a YAML, JSON or CLI
// document replaces the running configuration, `set`/`delete` lines
// change it. A doc with no line in it changes nothing.
func ApplyDocument(ctx context.Context, doc []byte, opts *ApplyOptions) error {
	if opts == nil {
		opts = &ApplyOptions{}
	}
	target, err := grpcTarget(opts.Endpoint)
	if err != nil {
		return err
	}
	dialOpts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodec(vtyCodec{})),
	}, opts.DialOptions...)
	conn, err := grpc.NewClient(target, dialOpts...)
	if err != nil {
		return fmt.Errorf("zebra-rs apply: %w", err)
	}
	defer func() { _ = conn.Close() }()

	stream, err := conn.NewStream(ctx, &applyStreamDesc, applyMethod)
	if err != nil {
		return fmt.Errorf("zebra-rs apply: %w", err)
	}
	// One request a line, as vtyctl sends a file; zebra-rs joins them
	// back into the document.
	for line := range strings.Lines(string(doc)) {
		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}
		if err := stream.SendMsg(&applyRequest{Line: line}); err != nil {
			if errors.Is(err, io.EOF) {
				// The server ended the call; RecvMsg has its status.
				break
			}
			return fmt.Errorf("zebra-rs apply: %w", err)
		}
	}
	if err := stream.CloseSend(); err != nil {
		return fmt.Errorf("zebra-rs apply: %w", err)
	}
	var reply applyReply
	if err := stream.RecvMsg(&reply); err != nil {
		return fmt.Errorf("zebra-rs apply: %w", err)
	}
	if reply.ApplyCode != ApplyCodeApplied {
		return &ApplyError{Code: reply.ApplyCode, ExecCode: reply.ExecCode, Description: reply.Description}
	}
	return nil
}

// grpcTarget turns an endpoint as vtyctl takes it into a gRPC target.
func grpcTarget(endpoint string) (string, error) {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if name, ok := strings.CutPrefix(endpoint, "unix:"); ok {
		// `@NAME` is explicitly abstract, `/PATH` a filesystem socket,
		// and a bare NAME an abstract name.
		abstract, explicit := strings.CutPrefix(name, "@")
		switch {
		case explicit && abstract == "", name == "":
			return "", fmt.Errorf("zebra-rs apply: endpoint %q: unix name must be non-empty", endpoint)
		case explicit:
			return "unix-abstract:" + abstract, nil
		case strings.HasPrefix(name, "/"):
			return "unix://" + name, nil
		default:
			return "unix-abstract:" + name, nil
		}
	}
	for _, p := range []string{"tcp://", "tcp:", "http://"} {
		if addr, ok := strings.CutPrefix(endpoint, p); ok {
			if addr == "" {
				return "", fmt.Errorf("zebra-rs apply: endpoint %q: no address", endpoint)
			}
			return "passthrough:///" + addr, nil
		}
	}
	if strings.Contains(endpoint, "://") {
		return "", fmt.Errorf("zebra-rs apply: endpoint %q: unsupported scheme", endpoint)
	}
	return "passthrough:///" + endpoint + ":2666", nil
}

// The vty.Apply service of zebra-rs's proto/vty.proto:
//
//	service Apply { rpc Apply(stream ApplyRequest) returns (ApplyReply) {} }
//
// Its two messages are small enough to be written here with protowire,
// which spares the module generated protobuf code.
const applyMethod = "/vty.Apply/Apply"

var applyStreamDesc = grpc.StreamDesc{StreamName: "Apply", ClientStreams: true}

// applyRequest is vty.ApplyRequest: string line = 1.
type applyRequest struct {
	Line string
}

// applyReply is vty.ApplyReply: ApplyCode apply_code = 1; ExecCode
// exec_code = 2; string description = 3.
type applyReply struct {
	ApplyCode   ApplyCode
	ExecCode    int32
	Description string
}

func (m *applyRequest) marshal() []byte {
	var b []byte
	if m.Line != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, m.Line)
	}
	return b
}

func (m *applyRequest) unmarshal(b []byte) error {
	*m = applyRequest{}
	return walkFields(b, func(num protowire.Number, typ protowire.Type, v uint64, s []byte) {
		if num == 1 && typ == protowire.BytesType {
			m.Line = string(s)
		}
	})
}

func (m *applyReply) marshal() []byte {
	var b []byte
	if m.ApplyCode != 0 {
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(int64(m.ApplyCode)))
	}
	if m.ExecCode != 0 {
		b = protowire.AppendTag(b, 2, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(int64(m.ExecCode)))
	}
	if m.Description != "" {
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendString(b, m.Description)
	}
	return b
}

func (m *applyReply) unmarshal(b []byte) error {
	*m = applyReply{}
	return walkFields(b, func(num protowire.Number, typ protowire.Type, v uint64, s []byte) {
		switch {
		case num == 1 && typ == protowire.VarintType:
			m.ApplyCode = ApplyCode(int32(v))
		case num == 2 && typ == protowire.VarintType:
			m.ExecCode = int32(v)
		case num == 3 && typ == protowire.BytesType:
			m.Description = string(s)
		}
	})
}

// walkFields calls f with each field of a protobuf message: a varint's
// value in v, a length-delimited field's bytes in s. Other fields are
// skipped, as unknown fields are.
func walkFields(b []byte, f func(num protowire.Number, typ protowire.Type, v uint64, s []byte)) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch typ {
		case protowire.VarintType:
			v, n := protowire.ConsumeVarint(b)
			if n < 0 {
				return protowire.ParseError(n)
			}
			f(num, typ, v, nil)
			b = b[n:]
		case protowire.BytesType:
			s, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return protowire.ParseError(n)
			}
			f(num, typ, 0, s)
			b = b[n:]
		default:
			n := protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				return protowire.ParseError(n)
			}
			b = b[n:]
		}
	}
	return nil
}

// vtyMessage is a message vtyCodec carries.
type vtyMessage interface {
	marshal() []byte
	unmarshal([]byte) error
}

// vtyCodec puts the hand-written messages on the wire as protobuf.
type vtyCodec struct{}

func (vtyCodec) Name() string { return "proto" }

func (vtyCodec) Marshal(v any) ([]byte, error) {
	m, ok := v.(vtyMessage)
	if !ok {
		return nil, fmt.Errorf("vty codec: cannot marshal %T", v)
	}
	return m.marshal(), nil
}

func (vtyCodec) Unmarshal(data []byte, v any) error {
	m, ok := v.(vtyMessage)
	if !ok {
		return fmt.Errorf("vty codec: cannot unmarshal into %T", v)
	}
	return m.unmarshal(data)
}
