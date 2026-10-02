package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReaderDoesNotExposeOrExecuteIngestion(t *testing.T) {
	worker := &IngestionWorker{Cfg: Config{Role: RoleReader}}
	if containsTool(worker.availableTools(), "ingest_workspace") {
		t.Fatal("reader exposed ingest_workspace")
	}
	if _, err := worker.SyncWorkspace(context.Background()); err == nil {
		t.Fatal("reader was allowed to synchronize the workspace")
	}
}

func TestWriterExposesIngestion(t *testing.T) {
	worker := &IngestionWorker{Cfg: Config{Role: RoleWriter}}
	if !containsTool(worker.availableTools(), "ingest_workspace") {
		t.Fatal("writer did not expose ingest_workspace")
	}
}

func containsTool(tools []map[string]interface{}, name string) bool {
	for _, tool := range tools {
		if tool["name"] == name {
			return true
		}
	}
	return false
}

func connectTestMCP(t *testing.T, worker *IngestionWorker) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go func() { _ = worker.newMCPServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestMCPNegotiatesStructuredOutputProtocol(t *testing.T) {
	session := connectTestMCP(t, &IngestionWorker{Cfg: Config{Role: RoleReader}})
	init := session.InitializeResult()
	if init.ServerInfo.Name != mcpServerName {
		t.Fatalf("server name = %q", init.ServerInfo.Name)
	}
	// outputSchema/structuredContent require 2025-06-18 or later.
	if init.ProtocolVersion < "2025-06-18" {
		t.Fatalf("negotiated %q, which predates structured tool output", init.ProtocolVersion)
	}
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
		if tool.Name == "hive_search" && tool.OutputSchema == nil {
			t.Fatal("hive_search lost its output schema")
		}
	}
	for _, want := range []string{"hive_search", "hive_get_context", "hive_list_targets", "get_sync_status"} {
		if !names[want] {
			t.Fatalf("tool %q not advertised: %v", want, names)
		}
	}
	if names["ingest_workspace"] {
		t.Fatal("reader advertised ingest_workspace")
	}
}

func TestMCPRejectsUnknownArgumentsAsInvalidParams(t *testing.T) {
	session := connectTestMCP(t, &IngestionWorker{Cfg: Config{Role: RoleReader}})
	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "hive_search",
		Arguments: map[string]any{"program_id": "acme", "query": "x", "unexpected": true},
	})
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("expected invalid params error, got %v", err)
	}
}

func TestMCPReaderCannotCallIngestion(t *testing.T) {
	session := connectTestMCP(t, &IngestionWorker{Cfg: Config{Role: RoleReader}})
	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "ingest_workspace", Arguments: map[string]any{}})
	if err == nil {
		t.Fatal("reader executed ingest_workspace")
	}
}

func TestMCPSyncStatusReturnsText(t *testing.T) {
	session := connectTestMCP(t, &IngestionWorker{Cfg: Config{Role: RoleReader}, PendingFiles: map[string]time.Time{}})
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_sync_status", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "`idle`") {
		t.Fatalf("unexpected sync status: %+v", result.Content)
	}
}
