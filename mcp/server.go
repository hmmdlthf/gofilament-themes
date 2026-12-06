package mcp

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// Version is reported as serverInfo.version.
const Version = "0.3.0"

// DefaultMaxRequestBytes caps a request body (after decompression). Slot
// templates are well under 1 MB; the cap only stops abuse.
const DefaultMaxRequestBytes int64 = 8 << 20

// DefaultToolTimeout bounds one tools/call, so a client always gets an
// answer (a tool error) instead of waiting on a stuck database or render.
const DefaultToolTimeout = 30 * time.Second

// AuthFunc authenticates an incoming MCP HTTP request (typically via Bearer token)
// and returns the scoped tenantID, partnerID, authorName, and basePreviewURL.
type AuthFunc func(r *http.Request) (tenantID, partnerID, authorName, basePreviewURL string, ok bool)

// BrandingFunc returns how the server presents itself to the client for the
// authenticated tenant: serverInfo in initialize and themes://brand.
type BrandingFunc func(r *http.Request, tenantID string) themes.Branding

// Server implements a Streamable HTTP / JSON-RPC 2.0 MCP server for AI theme authoring.
type Server struct {
	Engine *themes.Engine
	Auth   AuthFunc
	// Branding is optional; without it the contract's AppName is used.
	Branding BrandingFunc
	// MaxRequestBytes caps the (decompressed) body; <= 0 uses DefaultMaxRequestBytes.
	MaxRequestBytes int64
	// ToolTimeout bounds one tools/call; <= 0 uses DefaultToolTimeout.
	ToolTimeout time.Duration
	// Logger gets one line per JSON-RPC request; nil uses slog.Default().
	Logger *slog.Logger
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

// call carries what one request needs after authentication.
type call struct {
	r                                        *http.Request
	tenantID, partnerID, authorName, baseURL string
}

func (s *Server) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tenantID, partnerID, authorName, baseURL, ok := s.authenticate(r)
	if !ok || tenantID == "" {
		resMeta := requestOrigin(r) + "/.well-known/oauth-protected-resource"
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, resMeta))
		writeJSON(w, http.StatusUnauthorized, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32001, Message: "unauthorized MCP token"},
		})
		return
	}
	if r.Method != http.MethodPost {
		// Streamable HTTP: no server-initiated SSE stream on GET.
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32600, Message: "POST required"},
		})
		return
	}

	body, status, err := s.readBody(r)
	if err != nil {
		s.logger().Warn("mcp: unreadable request", "error", err, "content_encoding", r.Header.Get("Content-Encoding"),
			"content_length", r.ContentLength, "tenant", tenantID)
		code := -32700
		if status == http.StatusRequestEntityTooLarge {
			code = -32600
		}
		writeJSON(w, status, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: code, Message: err.Error()}})
		return
	}
	cl := call{r: r, tenantID: tenantID, partnerID: partnerID, authorName: authorName, baseURL: baseURL}

	// JSON-RPC batch (allowed by MCP 2025-03-26).
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil || len(batch) == 0 {
			writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid JSON-RPC batch"}})
			return
		}
		var out []rpcResponse
		for _, raw := range batch {
			if res := s.handleRaw(cl, raw); res != nil {
				out = append(out, *res)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	res := s.handleRaw(cl, body)
	if res == nil {
		// Notifications and client responses get 202 with no body.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	status = http.StatusOK
	if res.Error != nil && res.Error.Code == -32700 {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, *res)
}

// readBody reads the whole body, undoing a gzip or deflate
// Content-Encoding, up to the size cap.
func (s *Server) readBody(r *http.Request) ([]byte, int, error) {
	max := s.MaxRequestBytes
	if max <= 0 {
		max = DefaultMaxRequestBytes
	}
	var src io.Reader = r.Body
	switch enc := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))); enc {
	case "", "identity":
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, http.StatusBadRequest, fmt.Errorf("invalid gzip request body: %w", err)
		}
		defer zr.Close()
		src = zr
	case "deflate":
		zr := flate.NewReader(r.Body)
		defer zr.Close()
		src = zr
	default:
		return nil, http.StatusUnsupportedMediaType, fmt.Errorf("unsupported Content-Encoding %q", enc)
	}
	body, err := io.ReadAll(io.LimitReader(src, max+1))
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("reading request body: %w", err)
	}
	if int64(len(body)) > max {
		return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d bytes", max)
	}
	return body, http.StatusOK, nil
}

// handleRaw decodes and answers one JSON-RPC message; nil means no
// response (a notification, or a response from the client).
func (s *Server) handleRaw(cl call, raw json.RawMessage) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		// Still answer with the id when one can be read, so the client
		// does not wait forever for this request.
		var idOnly struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(raw, &idOnly)
		return &rpcResponse{JSONRPC: "2.0", ID: rawID(idOnly.ID), Error: &rpcError{Code: -32700, Message: "invalid JSON-RPC payload: " + err.Error()}}
	}
	if len(req.ID) == 0 || string(req.ID) == "null" || req.Method == "" {
		// A notification, or a response to a server request (we send none).
		return nil
	}

	start := time.Now()
	res, tool := s.dispatch(cl, req)
	res.ID = rawID(req.ID)
	attrs := []any{"method", req.Method, "tenant", cl.tenantID, "ms", time.Since(start).Milliseconds(), "bytes", len(raw)}
	if tool != "" {
		attrs = append(attrs, "tool", tool)
	}
	switch {
	case res.Error != nil:
		s.logger().Warn("mcp: request failed", append(attrs, "error", res.Error.Message)...)
	case isToolError(res.Result):
		s.logger().Info("mcp: tool error", attrs...)
	default:
		s.logger().Info("mcp: request", attrs...)
	}
	return &res
}

func rawID(id json.RawMessage) any {
	if len(id) == 0 {
		return nil
	}
	return id
}

func isToolError(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	b, _ := m["isError"].(bool)
	return b
}

func (s *Server) dispatch(cl call, req rpcRequest) (rpcResponse, string) {
	ok := func(result any) rpcResponse { return rpcResponse{JSONRPC: "2.0", Result: result} }
	switch req.Method {
	case "initialize":
		var ip struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &ip)
		b := s.branding(cl)
		info := map[string]any{
			"name":    b.Name,
			"title":   b.Name + " Theme Builder",
			"version": Version,
		}
		if icon := b.Icon(); icon != "" {
			info["icons"] = []map[string]any{{"src": icon}}
		}
		if b.WebsiteURL != "" {
			info["websiteUrl"] = b.WebsiteURL
		}
		return ok(map[string]any{
			"protocolVersion": negotiateProtocolVersion(ip.ProtocolVersion),
			"capabilities": map[string]any{
				"resources": map[string]any{},
				"tools":     map[string]any{},
			},
			"serverInfo": info,
			"instructions": "Build storefront themes for " + b.Name + ". Read themes://contract (slots, required hooks, mock data) and " +
				"themes://brand first, then theme_create, theme_upsert_slot for each slot (fix validation errors " +
				"and retry), theme_preview_url to review, and theme_publish when done.",
		}), ""
	case "ping":
		return ok(map[string]any{}), ""
	case "resources/list":
		return ok(map[string]any{
			"resources": []map[string]any{
				{"uri": "themes://contract", "name": "Theme Contract", "mimeType": "application/json"},
				{"uri": "themes://brand", "name": "Store Brand", "mimeType": "application/json"},
			},
		}), ""
	case "resources/templates/list":
		return ok(map[string]any{"resourceTemplates": []any{}}), ""
	case "prompts/list":
		return ok(map[string]any{"prompts": []any{}}), ""
	case "resources/read":
		return s.handleResourceRead(cl, req), ""
	case "tools/list":
		return ok(map[string]any{"tools": s.toolSpecs()}), ""
	case "tools/call":
		return s.handleToolCall(cl, req)
	default:
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}}, ""
	}
}

// branding resolves the presentation for this request, with defaults.
func (s *Server) branding(cl call) themes.Branding {
	var b themes.Branding
	if s.Branding != nil {
		b = s.Branding(cl.r, cl.tenantID)
	}
	if strings.TrimSpace(b.Name) == "" {
		if s.Engine != nil && s.Engine.Contract().AppName != "" {
			b.Name = s.Engine.Contract().AppName
		} else {
			b.Name = "Storefront"
		}
	}
	return b
}

func (s *Server) handleResourceRead(cl call, req rpcRequest) rpcResponse {
	ctx := cl.r.Context()
	var p struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(req.Params, &p)
	contents := func(mime, text string) rpcResponse {
		return rpcResponse{JSONRPC: "2.0", Result: map[string]any{
			"contents": []map[string]any{{"uri": p.URI, "mimeType": mime, "text": text}},
		}}
	}
	notFound := func(msg string) rpcResponse {
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32002, Message: msg}}
	}

	switch {
	case p.URI == "themes://contract":
		raw, err := themes.ContractSchemaJSON(s.Engine.Contract())
		if err != nil {
			return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32603, Message: err.Error()}}
		}
		return contents("application/json", string(raw))
	case p.URI == "themes://brand":
		b := s.branding(cl)
		brand := themes.BrandContext{
			BrandName:    b.Name,
			LogoURL:      b.LogoURL,
			PrimaryColor: b.PrimaryColor,
			AccentColor:  b.AccentColor,
			Currency:     b.Currency,
		}
		raw, _ := json.MarshalIndent(brand, "", "  ")
		return contents("application/json", string(raw))
	case strings.HasPrefix(p.URI, "themes://"):
		parts := strings.Split(strings.TrimPrefix(p.URI, "themes://"), "/")
		if len(parts) == 3 && parts[1] == "slot" {
			tid, err := strconv.ParseInt(parts[0], 10, 64)
			if err == nil && tid > 0 {
				th, err := s.Engine.Store().GetTheme(ctx, tid)
				if err == nil && canRead(th, cl.tenantID) {
					ver := th.DraftVersion
					if ver <= 0 || (th.OwnerTenantID == nil || *th.OwnerTenantID != cl.tenantID) {
						ver = th.ActiveVersion
					}
					if tpl, err := s.Engine.Store().GetSlotTemplate(ctx, tid, ver, parts[2]); err == nil {
						return contents("text/html", tpl.HTMLContent)
					}
				}
			}
		}
		return notFound("resource not found")
	default:
		return notFound("unknown resource URI")
	}
}

// canRead: own themes, and approved public library themes.
func canRead(th *themes.Theme, tenantID string) bool {
	if th.OwnerTenantID != nil && *th.OwnerTenantID == tenantID {
		return true
	}
	return th.Visibility == themes.VisibilityPublic && th.ModerationStatus == themes.ModerationApproved
}

// toolResult is the MCP CallToolResult: one text block the model reads.
func toolResult(v any, isErr bool) map[string]any {
	raw, _ := json.MarshalIndent(v, "", "  ")
	return map[string]any{
		"isError": isErr,
		"content": []map[string]any{{"type": "text", "text": string(raw)}},
	}
}

func toolError(msg string) map[string]any {
	return toolResult(map[string]any{"error": msg}, true)
}

// handleToolCall runs one tool under ToolTimeout. Failures, timeouts and
// panics come back as isError tool results the model can read and act on.
func (s *Server) handleToolCall(cl call, req rpcRequest) (rpcResponse, string) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}}, ""
	}
	if !knownTool(p.Name) {
		return rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32602, Message: "unknown tool: " + p.Name}}, p.Name
	}
	if p.Arguments == nil {
		p.Arguments = map[string]any{}
	}
	timeout := s.ToolTimeout
	if timeout <= 0 {
		timeout = DefaultToolTimeout
	}
	ctx, cancel := context.WithTimeout(cl.r.Context(), timeout)
	defer cancel()

	done := make(chan map[string]any, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger().Error("mcp: tool panicked", "tool", p.Name, "panic", rec, "stack", string(debug.Stack()))
				done <- toolError(fmt.Sprintf("internal error in %s: %v", p.Name, rec))
			}
		}()
		done <- s.runTool(ctx, cl, p.Name, p.Arguments)
	}()
	select {
	case res := <-done:
		return rpcResponse{JSONRPC: "2.0", Result: res}, p.Name
	case <-ctx.Done():
		msg := fmt.Sprintf("%s did not finish within %s; it may not have been saved, call it again", p.Name, timeout)
		if errors.Is(cl.r.Context().Err(), context.Canceled) {
			msg = p.Name + " was cancelled"
		}
		return rpcResponse{JSONRPC: "2.0", Result: toolError(msg)}, p.Name
	}
}

func knownTool(name string) bool {
	switch name {
	case "theme_list", "theme_create", "theme_upsert_slot", "theme_preview_url", "theme_publish":
		return true
	}
	return false
}

func (s *Server) runTool(ctx context.Context, cl call, name string, args map[string]any) map[string]any {
	tenantID, partnerID := cl.tenantID, cl.partnerID
	switch name {
	case "theme_list":
		scope, _ := args["scope"].(string)
		if scope == "" {
			scope = "mine"
		}
		list, total, err := s.Engine.Store().ListThemes(ctx, tenantID, partnerID, themes.ThemeFilter{Scope: scope, Limit: 50})
		if err != nil {
			return toolError(err.Error())
		}
		return toolResult(map[string]any{"themes": list, "total": total}, false)

	case "theme_create":
		name, _ := args["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			return toolError("name is required")
		}
		desc, _ := args["description"].(string)
		visStr, _ := args["visibility"].(string)
		vis := themes.Visibility(visStr)
		if vis == "" {
			vis = themes.VisibilityPublic
		}
		if vis != themes.VisibilityPublic && !s.Engine.CanUsePrivateThemes(ctx) {
			return toolError("private themes require an active plan entitlement; use visibility \"public\"")
		}
		if forkID, ok := asInt64(args["fork_from_id"]); ok && forkID > 0 {
			th, err := s.Engine.Store().ForkTheme(ctx, forkID, tenantID, partnerID, cl.authorName, name, vis)
			if err != nil {
				return toolError(err.Error())
			}
			return toolResult(map[string]any{"theme": th}, false)
		}
		var ownerP *string
		if partnerID != "" {
			ownerP = &partnerID
		}
		th, err := s.Engine.Store().CreateTheme(ctx, themes.Theme{
			OwnerTenantID:    &tenantID,
			OwnerPartnerID:   ownerP,
			AuthorName:       cl.authorName,
			Name:             name,
			Description:      desc,
			ContractVersion:  s.Engine.Contract().Version,
			Visibility:       vis,
			ModerationStatus: themes.ModerationDraft,
			IsPaidPrivate:    vis != themes.VisibilityPublic,
			DraftVersion:     1,
		})
		if err != nil {
			return toolError(err.Error())
		}
		return toolResult(map[string]any{"theme": th, "next": "call theme_upsert_slot for each slot in themes://contract"}, false)

	case "theme_upsert_slot":
		themeID, _ := asInt64(args["theme_id"])
		slotName, _ := args["slot_name"].(string)
		html, _ := args["html_content"].(string)
		if themeID <= 0 {
			return toolError("theme_id is required (from theme_create or theme_list)")
		}
		if _, ok := s.Engine.Contract().Slot(slotName); !ok {
			return toolError(fmt.Sprintf("unknown slot_name %q; valid slots: %s", slotName, strings.Join(s.slotNames(), ", ")))
		}
		th, err := s.Engine.Store().GetTheme(ctx, themeID)
		if err != nil {
			return toolError(fmt.Sprintf("theme %d not found", themeID))
		}
		if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
			return toolError(fmt.Sprintf("theme %d belongs to another store; create your own with theme_create or fork it", themeID))
		}
		val := s.Engine.Validate(slotName, html, th.Visibility)
		if ctx.Err() != nil {
			return toolError("validation did not finish in time")
		}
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
			return toolError("saving the slot failed: " + err.Error())
		}
		s.Engine.InvalidateTheme(th.ID)
		// No html_content echo: the model already has it, and echoing
		// doubles the response for every slot.
		out := map[string]any{
			"theme_id":          th.ID,
			"slot_name":         slotName,
			"version":           ver,
			"template_id":       tpl.ID,
			"bytes":             len(html),
			"validation_passed": val.Passed,
		}
		if len(val.Errors) > 0 {
			out["errors"] = val.Errors
		}
		if len(val.Warnings) > 0 {
			out["warnings"] = val.Warnings
		}
		if val.Passed {
			out["next"] = "slot saved; upsert the remaining slots, then theme_preview_url"
		} else {
			out["next"] = "slot saved as a draft but failed validation; fix every error above and call theme_upsert_slot again with the full template"
		}
		return toolResult(out, !val.Passed)

	case "theme_preview_url":
		themeID, _ := asInt64(args["theme_id"])
		th, err := s.Engine.Store().GetTheme(ctx, themeID)
		if err != nil || th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
			return toolError(fmt.Sprintf("theme %d not found", themeID))
		}
		u := themes.SignPreviewURL(cl.baseURL+"/", themeID, tenantID, 30*time.Minute, s.Engine.PreviewSecret())
		return toolResult(map[string]any{"preview_url": u, "expires_in_minutes": 30}, false)

	case "theme_publish":
		themeID, _ := asInt64(args["theme_id"])
		activate, _ := args["activate"].(bool)
		submitPublic, _ := args["submit_public"].(bool)
		th, err := s.Engine.Store().GetTheme(ctx, themeID)
		if err != nil {
			return toolError(fmt.Sprintf("theme %d not found", themeID))
		}
		if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
			return toolError(fmt.Sprintf("theme %d belongs to another store", themeID))
		}
		pub, err := s.Engine.Store().PublishTheme(ctx, themeID, submitPublic)
		if err != nil {
			return toolError(err.Error())
		}
		if activate {
			if err := s.Engine.Store().SetInstall(ctx, themes.ThemeInstall{
				TenantID:      tenantID,
				ThemeID:       pub.ID,
				PinnedVersion: pub.ActiveVersion,
			}); err != nil {
				return toolError("published, but activating failed: " + err.Error())
			}
		}
		s.Engine.InvalidateTheme(pub.ID)
		return toolResult(map[string]any{"theme": pub, "activated": activate}, false)
	}
	return toolError("unknown tool: " + name)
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// supportedProtocolVersions lists MCP revisions this server speaks, newest first.
var supportedProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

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
			"title":       "List themes",
			"description": "List this store's own themes (scope \"mine\") or approved library themes (scope \"library\").",
			"inputSchema": obj(map[string]any{
				"scope": map[string]any{"type": "string", "enum": []string{"mine", "library"}, "default": "mine"},
			}),
			"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": false},
		},
		{
			"name":        "theme_create",
			"title":       "Create theme",
			"description": "Create a new draft theme, or fork an existing one with fork_from_id. Returns the theme with its id. Nothing changes on the live store.",
			"inputSchema": obj(map[string]any{
				"name":         map[string]any{"type": "string", "description": "Theme name."},
				"description":  map[string]any{"type": "string"},
				"visibility":   map[string]any{"type": "string", "enum": []string{"public", "private", "partner"}, "default": "public", "description": "private and partner need a plan entitlement."},
				"fork_from_id": map[string]any{"type": "integer", "description": "Theme id to fork instead of starting empty."},
			}, "name"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false},
		},
		{
			"name":        "theme_upsert_slot",
			"title":       "Save slot template",
			"description": "Save the HTML template for one slot of a draft theme and validate it against the contract. Only the draft changes, never the live store. isError is true with the validation errors when it fails; fix them and call again with the full template.",
			"inputSchema": obj(map[string]any{
				"theme_id":     themeID,
				"slot_name":    slot,
				"html_content": map[string]any{"type": "string", "description": "Go html/template source for the slot; must keep the slot's required hooks."},
			}, "theme_id", "slot_name", "html_content"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		},
		{
			"name":        "theme_preview_url",
			"title":       "Preview theme",
			"description": "Get a signed preview URL for the draft theme, valid for 30 minutes.",
			"inputSchema": obj(map[string]any{"theme_id": themeID}, "theme_id"),
			"annotations": map[string]any{"readOnlyHint": true, "openWorldHint": false},
		},
		{
			"name":        "theme_publish",
			"title":       "Publish theme",
			"description": "Publish the draft version. activate installs it on this store (customers see it); submit_public sends it to moderation for the public library.",
			"inputSchema": obj(map[string]any{
				"theme_id":      themeID,
				"activate":      map[string]any{"type": "boolean", "default": false},
				"submit_public": map[string]any{"type": "boolean", "default": false},
			}, "theme_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": false},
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
