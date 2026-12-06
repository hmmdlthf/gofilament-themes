package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// AuthFunc authenticates an incoming MCP HTTP request (typically via Bearer token)
// and returns the scoped tenantID, partnerID, authorName, and basePreviewURL.
type AuthFunc func(r *http.Request) (tenantID, partnerID, authorName, basePreviewURL string, ok bool)

// Server implements a Streamable HTTP / JSON-RPC 2.0 MCP server for AI theme authoring.
type Server struct {
	Engine *themes.Engine
	Auth   AuthFunc
}

// NewServer constructs an MCP Server wired to engine.
func NewServer(engine *themes.Engine, auth AuthFunc) *Server {
	return &Server{Engine: engine, Auth: auth}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // absent for notifications
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tenantID, partnerID, authorName, baseURL, ok := s.authenticate(r)
	if !ok || tenantID == "" {
		resMeta := requestOrigin(r) + "/.well-known/oauth-protected-resource"
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, resMeta))
		writeRPC(w, http.StatusUnauthorized, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32001, Message: "unauthorized MCP token"},
		})
		return
	}
	if r.Method != http.MethodPost {
		writeRPC(w, http.StatusMethodNotAllowed, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32600, Message: "POST required"},
		})
		return
	}

	var req rpcRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*1024*1024)).Decode(&req); err != nil {
		writeRPC(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "invalid JSON-RPC payload"},
		})
		return
	}

	// Notifications (no id), e.g. notifications/initialized, get 202 with no
	// body (Streamable HTTP transport).
	if len(req.ID) == 0 || (string(req.ID) == "null" && strings.HasPrefix(req.Method, "notifications/")) {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	ctx := r.Context()
	switch req.Method {
	case "initialize":
		var ip struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &ip)
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": negotiateProtocolVersion(ip.ProtocolVersion),
				"capabilities": map[string]any{
					"resources": map[string]any{},
					"tools":     map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "gofilament-themes-mcp",
					"version": "0.2.1",
				},
				"instructions": "Build storefront themes. Read themes://contract (slots, required hooks, mock data) and " +
					"themes://brand first, then theme_create, theme_upsert_slot for each slot (fix validation errors " +
					"and retry), theme_preview_url to review, and theme_publish when done.",
			},
		})
	case "ping":
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	case "resources/list":
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resources": []map[string]any{
					{"uri": "themes://contract", "name": "Theme Contract", "mimeType": "application/json"},
					{"uri": "themes://brand", "name": "Tenant Brand Context", "mimeType": "application/json"},
				},
			},
		})
	case "resources/read":
		s.handleResourceRead(ctx, w, req)
	case "tools/list":
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": s.toolSpecs()},
		})
	case "tools/call":
		s.handleToolCall(ctx, w, req, tenantID, partnerID, authorName, baseURL)
	default:
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		})
	}
}

func (s *Server) handleResourceRead(ctx context.Context, w http.ResponseWriter, req rpcRequest) {
	var p struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(req.Params, &p)

	switch {
	case p.URI == "themes://contract":
		raw, err := themes.ContractSchemaJSON(s.Engine.Contract())
		if err != nil {
			writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: err.Error()}})
			return
		}
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{{"uri": p.URI, "mimeType": "application/json", "text": string(raw)}},
			},
		})
	case p.URI == "themes://brand":
		brand := themes.BrandContext{BrandName: s.Engine.Contract().AppName}
		raw, _ := json.MarshalIndent(brand, "", "  ")
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{{"uri": p.URI, "mimeType": "application/json", "text": string(raw)}},
			},
		})
	case strings.HasPrefix(p.URI, "themes://"):
		parts := strings.Split(strings.TrimPrefix(p.URI, "themes://"), "/")
		if len(parts) == 3 && parts[1] == "slot" {
			tid, err := strconv.ParseInt(parts[0], 10, 64)
			if err == nil && tid > 0 {
				th, err := s.Engine.Store().GetTheme(ctx, tid)
				if err == nil {
					ver := th.DraftVersion
					if ver <= 0 {
						ver = th.ActiveVersion
					}
					tpl, err := s.Engine.Store().GetSlotTemplate(ctx, tid, ver, parts[2])
					if err == nil {
						writeRPC(w, http.StatusOK, rpcResponse{
							JSONRPC: "2.0",
							ID:      req.ID,
							Result: map[string]any{
								"contents": []map[string]any{{"uri": p.URI, "mimeType": "text/html", "text": tpl.HTMLContent}},
							},
						})
						return
					}
				}
			}
		}
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32002, Message: "resource not found"}})
	default:
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32002, Message: "unknown resource URI"}})
	}
}

func (s *Server) handleToolCall(ctx context.Context, w http.ResponseWriter, req rpcRequest, tenantID, partnerID, authorName, baseURL string) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}})
		return
	}

	replyText := func(v any, isErr bool) {
		raw, _ := json.MarshalIndent(v, "", "  ")
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"isError": isErr,
				"content": []map[string]any{{"type": "text", "text": string(raw)}},
			},
		})
	}

	switch p.Name {
	case "theme_list":
		scope, _ := p.Arguments["scope"].(string)
		if scope == "" {
			scope = "mine"
		}
		list, total, err := s.Engine.Store().ListThemes(ctx, tenantID, partnerID, themes.ThemeFilter{Scope: scope, Limit: 50})
		if err != nil {
			replyText(map[string]string{"error": err.Error()}, true)
			return
		}
		replyText(map[string]any{"themes": list, "total": total}, false)

	case "theme_create":
		name, _ := p.Arguments["name"].(string)
		desc, _ := p.Arguments["description"].(string)
		visStr, _ := p.Arguments["visibility"].(string)
		vis := themes.Visibility(visStr)
		if vis == "" {
			vis = themes.VisibilityPublic
		}
		if vis != themes.VisibilityPublic && !s.Engine.CanUsePrivateThemes(ctx) {
			replyText(map[string]string{"error": "private themes require an active plan entitlement"}, true)
			return
		}
		if forkID, ok := asInt64(p.Arguments["fork_from_id"]); ok && forkID > 0 {
			th, err := s.Engine.Store().ForkTheme(ctx, forkID, tenantID, partnerID, authorName, name, vis)
			if err != nil {
				replyText(map[string]string{"error": err.Error()}, true)
				return
			}
			replyText(map[string]any{"theme": th}, false)
			return
		}
		var ownerP *string
		if partnerID != "" {
			ownerP = &partnerID
		}
		th, err := s.Engine.Store().CreateTheme(ctx, themes.Theme{
			OwnerTenantID:    &tenantID,
			OwnerPartnerID:   ownerP,
			AuthorName:       authorName,
			Name:             name,
			Description:      desc,
			ContractVersion:  s.Engine.Contract().Version,
			Visibility:       vis,
			ModerationStatus: themes.ModerationDraft,
			IsPaidPrivate:    vis != themes.VisibilityPublic,
			DraftVersion:     1,
		})
		if err != nil {
			replyText(map[string]string{"error": err.Error()}, true)
			return
		}
		replyText(map[string]any{"theme": th}, false)

	case "theme_upsert_slot":
		themeID, _ := asInt64(p.Arguments["theme_id"])
		slotName, _ := p.Arguments["slot_name"].(string)
		html, _ := p.Arguments["html_content"].(string)
		th, err := s.Engine.Store().GetTheme(ctx, themeID)
		if err != nil {
			replyText(map[string]string{"error": "theme not found"}, true)
			return
		}
		if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
			replyText(map[string]string{"error": "forbidden"}, true)
			return
		}
		val := s.Engine.Validate(slotName, html, th.Visibility)
		ver := th.DraftVersion
		if ver <= 0 {
			ver = 1
		}
		tpl, err := s.Engine.Store().UpsertSlotTemplate(ctx, themes.ThemeTemplate{
			ThemeID:          th.ID,
			Version:          ver,
			SlotName:         slotName,
			HTMLContent:      html,
			ValidationPassed: val.Passed,
			ValidationErrors: val.Errors,
		})
		if err != nil {
			replyText(map[string]string{"error": err.Error()}, true)
			return
		}
		s.Engine.InvalidateTheme(th.ID)
		replyText(map[string]any{"validation": val, "template": tpl}, !val.Passed)

	case "theme_preview_url":
		themeID, _ := asInt64(p.Arguments["theme_id"])
		if _, err := s.Engine.Store().GetTheme(ctx, themeID); err != nil {
			replyText(map[string]string{"error": "theme not found"}, true)
			return
		}
		u := themes.SignPreviewURL(baseURL+"/", themeID, tenantID, 30*time.Minute, s.Engine.PreviewSecret())
		replyText(map[string]any{"preview_url": u}, false)

	case "theme_publish":
		themeID, _ := asInt64(p.Arguments["theme_id"])
		activate, _ := p.Arguments["activate"].(bool)
		submitPublic, _ := p.Arguments["submit_public"].(bool)
		th, err := s.Engine.Store().GetTheme(ctx, themeID)
		if err != nil {
			replyText(map[string]string{"error": "theme not found"}, true)
			return
		}
		if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
			replyText(map[string]string{"error": "forbidden"}, true)
			return
		}
		pub, err := s.Engine.Store().PublishTheme(ctx, themeID, submitPublic)
		if err != nil {
			replyText(map[string]string{"error": err.Error()}, true)
			return
		}
		if activate {
			_ = s.Engine.Store().SetInstall(ctx, themes.ThemeInstall{
				TenantID:      tenantID,
				ThemeID:       pub.ID,
				PinnedVersion: pub.ActiveVersion,
			})
		}
		s.Engine.InvalidateTheme(pub.ID)
		replyText(map[string]any{"theme": pub, "activated": activate}, false)

	default:
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "unknown tool: " + p.Name}})
	}
}

func (s *Server) authenticate(r *http.Request) (string, string, string, string, bool) {
	if s.Auth == nil {
		return "", "", "", "", false
	}
	return s.Auth(r)
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func writeRPC(w http.ResponseWriter, status int, res rpcResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}

// supportedProtocolVersions lists MCP revisions this server speaks, newest first.
var supportedProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// negotiateProtocolVersion echoes the client's version when supported, else the newest.
func negotiateProtocolVersion(requested string) string {
	for _, v := range supportedProtocolVersions {
		if v == requested {
			return v
		}
	}
	return supportedProtocolVersions[0]
}

func (s *Server) slotNames() []string {
	if s.Engine == nil {
		return nil
	}
	var names []string
	for _, sl := range s.Engine.Contract().Slots {
		names = append(names, sl.Name)
	}
	return names
}

// toolSpecs returns the MCP tool definitions; every tool carries a JSON Schema
// inputSchema, which MCP clients require.
func (s *Server) toolSpecs() []map[string]any {
	obj := func(props map[string]any, required ...string) map[string]any {
		out := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			out["required"] = required
		}
		return out
	}
	themeID := map[string]any{"type": "integer", "description": "Theme id (from theme_create or theme_list)."}
	slot := map[string]any{"type": "string", "description": "Storefront slot name from themes://contract."}
	if names := s.slotNames(); len(names) > 0 {
		slot["enum"] = names
	}
	return []map[string]any{
		{
			"name":        "theme_list",
			"description": "List this store's own themes (scope \"mine\") or approved library themes (scope \"library\").",
			"inputSchema": obj(map[string]any{
				"scope": map[string]any{"type": "string", "enum": []string{"mine", "library"}, "default": "mine"},
			}),
			"annotations": map[string]any{"readOnlyHint": true},
		},
		{
			"name":        "theme_create",
			"description": "Create a new draft theme, or fork an existing one with fork_from_id. Returns the theme with its id.",
			"inputSchema": obj(map[string]any{
				"name":         map[string]any{"type": "string", "description": "Theme name."},
				"description":  map[string]any{"type": "string"},
				"visibility":   map[string]any{"type": "string", "enum": []string{"public", "private", "partner"}, "default": "public", "description": "private and partner need a plan entitlement."},
				"fork_from_id": map[string]any{"type": "integer", "description": "Theme id to fork instead of starting empty."},
			}, "name"),
		},
		{
			"name":        "theme_upsert_slot",
			"description": "Save the HTML template for one slot of a draft theme and validate it against the contract. isError is true with the validation errors when it fails; fix and call again.",
			"inputSchema": obj(map[string]any{
				"theme_id":     themeID,
				"slot_name":    slot,
				"html_content": map[string]any{"type": "string", "description": "Go html/template source for the slot; must keep the slot's required hooks."},
			}, "theme_id", "slot_name", "html_content"),
		},
		{
			"name":        "theme_preview_url",
			"description": "Get a signed preview URL for the draft theme, valid for 30 minutes.",
			"inputSchema": obj(map[string]any{"theme_id": themeID}, "theme_id"),
			"annotations": map[string]any{"readOnlyHint": true},
		},
		{
			"name":        "theme_publish",
			"description": "Publish the draft version. activate installs it on this store; submit_public sends it to moderation for the public library.",
			"inputSchema": obj(map[string]any{
				"theme_id":      themeID,
				"activate":      map[string]any{"type": "boolean", "default": false},
				"submit_public": map[string]any{"type": "boolean", "default": false},
			}, "theme_id"),
		},
	}
}

func requestOrigin(r *http.Request) string {
	scheme := "https"
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = p
	} else if r.TLS == nil && (strings.HasPrefix(r.Host, "localhost") || strings.HasPrefix(r.Host, "127.0.0.1")) {
		scheme = "http"
	}
	return scheme + "://" + r.Host
}

var _ = fmt.Sprintf
