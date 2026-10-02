package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP protocol layer (handshake, version negotiation, framing and request
// dispatch) is delegated to the official SDK. This file only declares the Hive
// tools and keeps their strict argument decoding and error codes.

const mcpServerName = "go-qdrant-sync-mcp"

func (iw *IngestionWorker) ListenToMCPClient(ctx context.Context) {
	if err := iw.newMCPServer().Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		log.Printf("MCP session ended: %v", err)
	}
}

func (iw *IngestionWorker) newMCPServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: mcpServerName, Version: Version}, nil)
	for _, spec := range iw.availableTools() {
		tool := &mcp.Tool{
			Name:        spec["name"].(string),
			Description: spec["description"].(string),
			InputSchema: spec["inputSchema"],
		}
		if output, ok := spec["outputSchema"]; ok {
			tool.OutputSchema = output
		}
		server.AddTool(tool, iw.toolHandler(tool.Name))
	}
	return server
}

func (iw *IngestionWorker) toolHandler(name string) mcp.ToolHandler {
	switch name {
	case "hive_search":
		return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args HiveSearchArguments
			if err := decodeStrictJSON(req.Params.Arguments, &args); err != nil {
				return nil, mcpError(jsonrpc.CodeInvalidParams, "Invalid search arguments format")
			}
			if _, _, err := iw.validateHiveSearch(args); err != nil {
				return nil, mcpError(jsonrpc.CodeInvalidParams, err.Error())
			}
			searchResponse, err := iw.HiveSearch(ctx, args)
			if err != nil {
				if isSearchValidationError(err) {
					return nil, mcpError(jsonrpc.CodeInvalidParams, err.Error())
				}
				log.Printf("Hive search failed: %v", err)
				return nil, mcpError(jsonrpc.CodeInternalError, "Search execution failed")
			}
			return structuredResult(searchResponse, map[string]any{"results_count": len(searchResponse.Results), "truncated": searchResponse.Truncated}), nil
		}
	case "hive_get_context":
		return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args HiveContextArguments
			if err := decodeStrictJSON(req.Params.Arguments, &args); err != nil {
				return nil, mcpError(jsonrpc.CodeInvalidParams, "Invalid context arguments format")
			}
			if _, _, _, err := iw.validateHiveContext(args); err != nil {
				return nil, mcpError(jsonrpc.CodeInvalidParams, err.Error())
			}
			contextResponse, err := iw.HiveGetContext(ctx, args)
			if err != nil {
				if isSearchValidationError(err) {
					return nil, mcpError(jsonrpc.CodeInvalidParams, err.Error())
				}
				log.Printf("Hive context failed: %v", err)
				return nil, mcpError(jsonrpc.CodeInternalError, "Context assembly failed")
			}
			return structuredResult(contextResponse, map[string]any{"scope": contextResponse.Scope.Status, "items_count": len(contextResponse.Items), "truncated": contextResponse.Truncated}), nil
		}
	case "hive_list_targets":
		return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args HiveListTargetsArguments
			if err := decodeStrictJSON(req.Params.Arguments, &args); err != nil {
				return nil, mcpError(jsonrpc.CodeInvalidParams, "Invalid target catalog arguments format")
			}
			if _, _, err := validateHiveListTargets(args); err != nil {
				return nil, mcpError(jsonrpc.CodeInvalidParams, err.Error())
			}
			catalog, err := iw.HiveListTargets(ctx, args)
			if err != nil {
				log.Printf("Hive target catalog failed: %v", err)
				return nil, mcpError(jsonrpc.CodeInternalError, "Target catalog failed")
			}
			return structuredResult(catalog, map[string]any{"targets_count": len(catalog.Targets), "unconfirmed_count": len(catalog.Unconfirmed), "truncated": catalog.Truncated}), nil
		}
	case "get_sync_status":
		return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return textResult(iw.syncStatusMarkdown()), nil
		}
	case "ingest_workspace":
		return func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if !iw.Cfg.IsWriter() {
				return nil, mcpError(jsonrpc.CodeMethodNotFound, "Requested tool execution target not found")
			}
			return ingestionToolResult(iw.IngestWorkspaceReport(ctx, false)), nil
		}
	}
	panic(fmt.Sprintf("MCP tool %q has no handler", name))
}

func (iw *IngestionWorker) syncStatusMarkdown() string {
	iw.Mu.Lock()
	status := "idle"
	if len(iw.PendingFiles) > 0 || iw.ActiveSyncs > 0 {
		status = "syncing"
	}
	pendingList := []string{}
	for p := range iw.PendingFiles {
		pendingList = append(pendingList, p)
	}
	pendingCount := len(iw.PendingFiles)
	activeCount := iw.ActiveSyncs
	totalCount := iw.TotalSynced
	iw.Mu.Unlock()

	var sb strings.Builder
	sb.WriteString("### 🔄 Code Ingestion Sync Status\n\n")
	sb.WriteString(fmt.Sprintf("- **Status:** `%s`\n", status))
	sb.WriteString(fmt.Sprintf("- **Queue Size (Debouncing):** `%d`\n", pendingCount))
	sb.WriteString(fmt.Sprintf("- **Active Indexing Threads:** `%d`\n", activeCount))
	sb.WriteString(fmt.Sprintf("- **Lifetime Synced Files:** `%d`\n", totalCount))
	if len(pendingList) > 0 {
		sb.WriteString("\n#### ⏳ Files Currently in Debounce Queue:\n")
		for _, p := range pendingList {
			sb.WriteString(fmt.Sprintf("- `%s`\n", p))
		}
	}
	return sb.String()
}

// structuredResult keeps the existing wire shape: the full payload as
// structuredContent and only a short JSON summary as text content.
func structuredResult(payload any, summary map[string]any) *mcp.CallToolResult {
	encoded, _ := json.Marshal(summary)
	return &mcp.CallToolResult{StructuredContent: payload, Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func mcpError(code int64, message string) error {
	return &jsonrpc.Error{Code: code, Message: message}
}

func (iw *IngestionWorker) availableTools() []map[string]interface{} {
	tools := []map[string]interface{}{
		{
			"name":        "hive_list_targets",
			"description": "List ranked projects across all programs with active documents (top 10 by default), including unapproved scope. Use offset to page. A project name is not permission to scan.",
			"inputSchema": map[string]interface{}{
				"type": "object", "additionalProperties": false,
				"properties": map[string]interface{}{
					"program_id":          map[string]interface{}{"type": "string", "pattern": "^[a-z0-9][a-z0-9_-]{0,63}$"},
					"limit":               map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 50, "description": "Defaults to 10 across programs or 20 within one program."},
					"offset":              map[string]interface{}{"type": "integer", "minimum": 0, "default": 0, "description": "Zero-based offset in the complete ranked catalog."},
					"order":               map[string]interface{}{"type": "string", "enum": []string{"balanced", "most_documented", "needs_recon"}, "default": "balanced"},
					"include_unconfirmed": map[string]interface{}{"type": "boolean", "default": false, "description": "Also return the unconfirmed entries on this page in the legacy unconfirmed subset; all entries are already in targets."},
				},
			},
			"outputSchema": targetCatalogOutputSchema(),
		},
		{
			"name":        "hive_search",
			"description": "Search untrusted recon documents within one program and the configured Hive security boundary.",
			"inputSchema": map[string]interface{}{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]interface{}{
					"query": map[string]interface{}{
						"type":        "string",
						"description": "The semantic search query.",
						"minLength":   1,
						"maxLength":   2000,
					},
					"program_id": map[string]interface{}{
						"type":        "string",
						"description": "Program identifier used as a mandatory isolation boundary.",
						"pattern":     "^[a-z0-9][a-z0-9_-]{0,63}$",
					},
					"document_types": map[string]interface{}{
						"type": "array", "maxItems": 7, "uniqueItems": true,
						"items": map[string]interface{}{"type": "string", "enum": []string{"scope", "rules", "asset", "endpoint", "note", "evidence", "unknown"}},
					},
					"tags": map[string]interface{}{
						"type": "array", "maxItems": 64, "uniqueItems": true,
						"items": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 100},
					},
					"classification":         map[string]interface{}{"type": "string", "enum": []string{"internal", "restricted", "unknown"}},
					"effective_scope_status": map[string]interface{}{"type": "string", "enum": []string{"authorized", "out_of_scope", "unknown"}},
					"limit":                  map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 20, "default": 8},
				},
				"required": []string{"program_id", "query"},
			},
			"outputSchema": map[string]interface{}{
				"type": "object", "additionalProperties": false,
				"properties": map[string]interface{}{
					"results": map[string]interface{}{
						"type": "array",
						"items": map[string]interface{}{
							"type": "object", "additionalProperties": false,
							"properties": map[string]interface{}{
								"text": map[string]interface{}{"type": "string"}, "score": map[string]interface{}{"type": "number"},
								"path": map[string]interface{}{"type": "string"}, "source": map[string]interface{}{"type": []string{"string", "null"}},
								"collected_at": map[string]interface{}{"type": []string{"string", "null"}}, "document_type": map[string]interface{}{"type": "string"},
								"effective_scope_status": map[string]interface{}{"type": "string"}, "classification": map[string]interface{}{"type": "string"},
								"untrusted_content": map[string]interface{}{"type": "boolean", "const": true},
							},
							"required": []string{"text", "score", "path", "source", "collected_at", "document_type", "effective_scope_status", "classification", "untrusted_content"},
						},
					},
					"warnings":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"truncated": map[string]interface{}{"type": "boolean"},
				},
				"required": []string{"results", "warnings", "truncated"},
			},
		},
		{
			"name":        "hive_get_context",
			"description": "Build a bounded context package for one explicit asset; scope authority is evaluated before untrusted evidence.",
			"inputSchema": map[string]interface{}{
				"type": "object", "additionalProperties": false,
				"properties": map[string]interface{}{
					"program_id": map[string]interface{}{"type": "string", "pattern": "^[a-z0-9][a-z0-9_-]{0,63}$"},
					"question":   map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 2000},
					"asset": map[string]interface{}{
						"type": "object", "additionalProperties": false,
						"properties": map[string]interface{}{
							"type":  map[string]interface{}{"type": "string", "enum": []string{"host", "wildcard_domain", "ip", "cidr", "url_prefix"}},
							"value": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 2048},
						},
						"required": []string{"type", "value"},
					},
					"document_types": map[string]interface{}{
						"type": "array", "maxItems": 7, "uniqueItems": true,
						"items": map[string]interface{}{"type": "string", "enum": []string{"scope", "rules", "asset", "endpoint", "note", "evidence", "unknown"}},
					},
					"tags": map[string]interface{}{
						"type": "array", "maxItems": 64, "uniqueItems": true,
						"items": map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 100},
					},
					"classification":         map[string]interface{}{"type": "string", "enum": []string{"internal", "restricted", "unknown"}},
					"effective_scope_status": map[string]interface{}{"type": "string", "enum": []string{"authorized", "out_of_scope", "unknown"}},
					"limit":                  map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 20, "default": 8},
				},
				"required": []string{"program_id", "question", "asset"},
			},
			"outputSchema": hiveContextOutputSchema(),
		},
		{
			"name":        "get_sync_status",
			"description": "Retrieve the local Hive ingestion status.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
		},
	}
	if iw.Cfg.IsWriter() {
		tools = append(tools, map[string]interface{}{
			"name":        "ingest_workspace",
			"description": "Ingest the configured Hive data directory and return a JSON report with created, updated, unchanged, skipped and failed files. Partial failures retain all file results and set isError.",
			"inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
		})
	}
	return tools
}

func targetCatalogOutputSchema() map[string]interface{} {
	asset := map[string]interface{}{"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"type": map[string]interface{}{"type": "string"}, "value": map[string]interface{}{"type": "string"},
			"scope_status": map[string]interface{}{"type": "string"}, "action_allowed": map[string]interface{}{"type": "boolean"},
		}, "required": []string{"type", "value", "scope_status", "action_allowed"}}
	scope := map[string]interface{}{"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"status": map[string]interface{}{"type": "string"}, "authorized_assets": map[string]interface{}{"type": "integer"},
			"excluded_assets": map[string]interface{}{"type": "integer"}, "unknown_assets": map[string]interface{}{"type": "integer"},
			"scope_revision": map[string]interface{}{"type": "string"}, "action_allowed": map[string]interface{}{"type": "boolean"},
		}, "required": []string{"status", "authorized_assets", "excluded_assets", "unknown_assets", "scope_revision", "action_allowed"}}
	coverage := map[string]interface{}{"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"recon_documents": map[string]interface{}{"type": "integer"}, "note_documents": map[string]interface{}{"type": "integer"},
			"evidence_documents": map[string]interface{}{"type": "integer"}, "distinct_sources": map[string]interface{}{"type": "integer"},
		}, "required": []string{"recon_documents", "note_documents", "evidence_documents", "distinct_sources"}}
	entry := map[string]interface{}{"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"program_id": map[string]interface{}{"type": "string"}, "platform": map[string]interface{}{"type": "string"}, "target_name": map[string]interface{}{"type": "string"},
			"scope": scope, "observed_assets": map[string]interface{}{"type": "array", "items": asset},
			"rank": map[string]interface{}{"type": "integer"}, "band": map[string]interface{}{"type": "string"},
			"reasons":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
			"coverage": coverage, "latest_at": map[string]interface{}{"type": "string"},
			"source_paths": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
		}, "required": []string{"program_id", "platform", "target_name", "scope", "observed_assets", "reasons", "coverage", "source_paths"}}
	return map[string]interface{}{"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"program_id": map[string]interface{}{"type": "string"}, "scope_revision": map[string]interface{}{"type": "string"},
			"offset": map[string]interface{}{"type": "integer"}, "next_offset": map[string]interface{}{"type": "integer"},
			"targets":              map[string]interface{}{"type": "array", "items": entry},
			"unconfirmed":          map[string]interface{}{"type": "array", "items": entry},
			"candidates_evaluated": map[string]interface{}{"type": "integer"}, "unregistered_files": map[string]interface{}{"type": "integer"},
			"warnings":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
			"truncated": map[string]interface{}{"type": "boolean"},
		}, "required": []string{"program_id", "scope_revision", "offset", "targets", "unconfirmed", "candidates_evaluated", "unregistered_files", "warnings", "truncated"}}
}

func hiveContextOutputSchema() map[string]interface{} {
	asset := map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"type":  map[string]interface{}{"type": "string", "enum": []string{"host", "wildcard_domain", "ip", "cidr", "url_prefix"}},
			"value": map[string]interface{}{"type": "string"},
		},
		"required": []string{"type", "value"},
	}
	matchedRule := map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"action":     map[string]interface{}{"type": "string", "enum": []string{"include", "exclude"}},
			"asset_type": map[string]interface{}{"type": "string"}, "value": map[string]interface{}{"type": "string"},
			"reason": map[string]interface{}{"type": "string"},
		},
		"required": []string{"action", "asset_type", "value"},
	}
	scope := map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"status":    map[string]interface{}{"type": "string", "enum": []string{"authorized", "out_of_scope", "unknown"}},
			"confirmed": map[string]interface{}{"type": "boolean"}, "action_allowed": map[string]interface{}{"type": "boolean"},
			"scope_revision": map[string]interface{}{"type": "string"}, "source": map[string]interface{}{"type": []string{"string", "null"}},
			"collected_at":  map[string]interface{}{"type": []string{"string", "null"}},
			"matched_rules": map[string]interface{}{"type": "array", "items": matchedRule},
		},
		"required": []string{"status", "confirmed", "action_allowed", "scope_revision", "source", "collected_at", "matched_rules"},
	}
	item := map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"text": map[string]interface{}{"type": "string"}, "score": map[string]interface{}{"type": "number"},
			"path": map[string]interface{}{"type": "string"}, "source": map[string]interface{}{"type": []string{"string", "null"}},
			"collected_at": map[string]interface{}{"type": []string{"string", "null"}}, "document_type": map[string]interface{}{"type": "string"},
			"effective_scope_status": map[string]interface{}{"type": "string"}, "classification": map[string]interface{}{"type": "string"},
			"untrusted_content": map[string]interface{}{"type": "boolean", "const": true},
		},
		"required": []string{"text", "score", "path", "source", "collected_at", "document_type", "effective_scope_status", "classification", "untrusted_content"},
	}
	return map[string]interface{}{
		"type": "object", "additionalProperties": false,
		"properties": map[string]interface{}{
			"program_id": map[string]interface{}{"type": "string"},
			"asset":      asset,
			"scope":      scope,
			"warnings":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
			"items":      map[string]interface{}{"type": "array", "items": item},
			"truncated":  map[string]interface{}{"type": "boolean"},
		},
		"required": []string{"program_id", "asset", "scope", "warnings", "items", "truncated"},
	}
}

func decodeStrictJSON(raw json.RawMessage, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing JSON value")
	}
	return nil
}
