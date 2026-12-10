package app_test

import (
	"context"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"gosuda.org/dalbang/internal/app"
	mcpout "gosuda.org/dalbang/internal/out/mcp"
	"gosuda.org/dalbang/internal/port"
)

// guestMCPServer is a guest whose command mcp-notes serves an MCP server,
// built with the SDK dalbang's client uses, on its standard input and
// output, until its input ends. It counts the commands still running and
// keeps the spec of each.
type guestMCPServer struct {
	running atomic.Int32

	mu sync.Mutex
	// +checklocks:mu
	specs []port.ExecSpec
}

func (g *guestMCPServer) exec(ctx context.Context, spec port.ExecSpec) (int, error) {
	if spec.Argv[0] != "mcp-notes" {
		return 127, nil
	}

	g.running.Add(1)
	defer g.running.Add(-1)

	g.mu.Lock()
	g.specs = append(g.specs, spec)
	g.mu.Unlock()

	closed := false
	s := sdk.NewServer(&sdk.Implementation{Name: "notes", Version: "1"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "add_note", Annotations: &sdk.ToolAnnotations{OpenWorldHint: &closed}},
		func(context.Context, *sdk.CallToolRequest, struct{}) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{}, nil, nil
		})

	ss, err := s.Connect(ctx, &sdk.IOTransport{Reader: spec.Stdin, Writer: nopWriteCloser{spec.Stdout}}, nil)
	if err != nil {
		return 1, nil
	}

	_ = ss.Wait()

	return 0, nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// TestMCP_stdioServerRunsInTheGuest: a stdio server's command runs in the
// account's computer, through exec as the desktop user in its home, never
// on the host, with the client speaking MCP over its input and output; the
// command ends with the connection, so none is left to block a checkpoint.
// Its tool is external, though it says its world is closed: the command is
// code on the computer, with the computer's network. A computer that is not
// Ready leaves a new server failed, and refuses a connection with
// ErrConflict.
func TestMCP_stdioServerRunsInTheGuest(t *testing.T) {
	guest := &guestMCPServer{}
	client := mcpout.New(http.DefaultTransport, "test")
	r := newRigWith(t, guest.exec, app.Agent{MCP: app.MCP{Client: client, OAuth: client}})
	p := r.person("ada")
	in := port.MCPServerInput{
		Name:      "notes",
		Transport: port.MCPTransport{Kind: port.TransportStdio, Command: []string{"mcp-notes", "--dir", "/workspace/notes"}},
		Auth:      port.MCPAuth{Kind: port.AuthNone},
		Enabled:   true,
		Return:    port.MCPReturnWeb,
	}

	conn, err := r.app.CreateMCPServer(t.Context(), p, in)
	if err != nil || conn.Server.State != port.MCPFailed {
		t.Fatalf("CreateMCPServer with the computer asleep = %+v, %v; want a failed server", conn.Server, err)
	}

	_, err = r.app.ConnectMCPServer(t.Context(), p, conn.Server.ID, port.MCPReturnWeb)
	wantCode(t, "a connection with the computer asleep", err, port.CodeConflict)

	r.wake(p)

	conn, err = r.app.ConnectMCPServer(t.Context(), p, conn.Server.ID, port.MCPReturnWeb)
	if err != nil || conn.Server.State != port.MCPReady || len(conn.Server.Tools) != 1 || conn.Server.Tools[0].Effect != port.EffectExternal {
		t.Fatalf("ConnectMCPServer = %+v, %v; want a Ready server whose closed-world tool is external", conn.Server, err)
	}

	guest.wantRanOnce(t, in.Transport.Command)
}

// wantRanOnce checks that the guest ran command once, as the desktop user
// in its home, and that it has ended.
func (g *guestMCPServer) wantRanOnce(t *testing.T, command []string) {
	t.Helper()

	if n := g.running.Load(); n != 0 {
		t.Errorf("%d server commands still run after the connection", n)
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	if len(g.specs) != 1 || !slices.Equal(g.specs[0].Argv, command) || g.specs[0].User != "" || g.specs[0].WorkDir != "/home/ubuntu" {
		t.Errorf("the guest ran %+v, want the command once as the desktop user in its home", g.specs)
	}
}
