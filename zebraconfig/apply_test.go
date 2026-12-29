package zebraconfig

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
)

// fakeVty serves vty.Apply on a Unix socket: it joins the lines it gets,
// as zebra-rs does, and answers with reply.
type fakeVty struct {
	reply applyReply
	got   chan string
}

func startFakeVty(t *testing.T, reply applyReply) (endpoint string, got <-chan string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "vty.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeVty{reply: reply, got: make(chan string, 1)}
	srv := grpc.NewServer(grpc.ForceServerCodec(vtyCodec{}))
	srv.RegisterService(&grpc.ServiceDesc{
		ServiceName: "vty.Apply",
		HandlerType: (*any)(nil),
		Streams: []grpc.StreamDesc{{
			StreamName:    "Apply",
			ClientStreams: true,
			Handler: func(_ any, stream grpc.ServerStream) error {
				var doc strings.Builder
				for {
					var req applyRequest
					err := stream.RecvMsg(&req)
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						return err
					}
					doc.WriteString(req.Line)
				}
				f.got <- doc.String()
				return stream.SendMsg(&f.reply)
			},
		}},
	}, f)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return "unix:" + sock, f.got
}

func TestApply(t *testing.T) {
	endpoint, got := startFakeVty(t, applyReply{})
	cfg := &Config{System: &System{Hostname: "s"}}
	if err := cfg.Apply(context.Background(), &ApplyOptions{Endpoint: endpoint}); err != nil {
		t.Fatal(err)
	}
	want, _ := cfg.ToYAML()
	if doc := <-got; doc != string(want) {
		t.Errorf("zebra-rs got\n%s\nwant\n%s", doc, want)
	}
}

func TestApplyDocumentWithoutFinalNewline(t *testing.T) {
	endpoint, got := startFakeVty(t, applyReply{})
	if err := ApplyDocument(context.Background(), []byte("set system hostname a\nset system hostname b"), &ApplyOptions{Endpoint: endpoint}); err != nil {
		t.Fatal(err)
	}
	if doc, want := <-got, "set system hostname a\nset system hostname b\n"; doc != want {
		t.Errorf("zebra-rs got %q, want %q", doc, want)
	}
}

func TestApplyRefused(t *testing.T) {
	endpoint, _ := startFakeVty(t, applyReply{ApplyCode: ApplyCodeParseError, ExecCode: 1, Description: "line 2: unknown key `x`"})
	err := (&Config{}).Apply(context.Background(), &ApplyOptions{Endpoint: endpoint})
	var ae *ApplyError
	if !errors.As(err, &ae) {
		t.Fatalf("got %v, want an *ApplyError", err)
	}
	if ae.Code != ApplyCodeParseError || ae.ExecCode != 1 || ae.Description != "line 2: unknown key `x`" {
		t.Errorf("got %+v", ae)
	}
}

func TestApplyUnreachable(t *testing.T) {
	err := (&Config{}).Apply(context.Background(), &ApplyOptions{Endpoint: "unix:" + filepath.Join(t.TempDir(), "none")})
	var ae *ApplyError
	if err == nil || errors.As(err, &ae) {
		t.Fatalf("got %v, want a connection error", err)
	}
}

func TestGRPCTarget(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", "unix-abstract:zebra-rs/vty"},
		{"unix:zebra-rs/vty", "unix-abstract:zebra-rs/vty"},
		{"unix:@/odd", "unix-abstract:/odd"},
		{"unix:/run/zebra.sock", "unix:///run/zebra.sock"},
		{"tcp:127.0.0.1:2666", "passthrough:///127.0.0.1:2666"},
		{"tcp://[::1]:2666", "passthrough:///[::1]:2666"},
		{"http://r1:2666", "passthrough:///r1:2666"},
		{"10.0.0.1", "passthrough:///10.0.0.1:2666"},
	} {
		got, err := grpcTarget(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("grpcTarget(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"unix:", "unix:@", "tcp:", "https://r1:2666"} {
		if got, err := grpcTarget(in); err == nil {
			t.Errorf("grpcTarget(%q) = %q, want an error", in, got)
		}
	}
}
