package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"runtime/debug"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/opengovpt/inventarios"
)

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "(devel)"
}

const instructions = `These tools inspect, validate, summarize, build, and convert Portugal's AT Comunicação de Inventários files under Portaria n.º 2/2015 (v1_02, quantities) and Portaria n.º 126/2019 (v2_01, valued stocks), in both XML and CSV formats.

All operations run locally and never transmit data to AT or any external service. Use inventarios_list_categories to inspect official AT ProductCategory codes (M, P, A, S, T, B). Use inventarios_validate and inventarios_summarize to check XSD/Portaria rules and compute exact rational-arithmetic category and unit totals. Use inventarios_build_xml, inventarios_build_csv, or inventarios_convert to produce validated AT XML or CSV files.

Inventory files contain taxpayer NIFs, SKUs, and stock valuations: show the user only what their task needs.`

const (
	maxBody          = 16 << 20
	mcpMaxBody       = 4 << 20
	mcpListenMaxBody = 2 << 10
	maxConcurrentOps = 4
)

// Never echo input values, unexpected property keys, or raw JSON decode errors
// (may contain taxpayer NIFs, product codes, or full inventory files).
func init() {
	huma.DefaultArrayNullable = false
	newError := huma.NewError
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		const maxErrDetails = 25
		if len(errs) > maxErrDetails {
			errs = errs[:maxErrDetails]
		}
		for i, e := range errs {
			var d *huma.ErrorDetail
			if errors.As(e, &d) {
				d.Value = nil
				if d.Message == "unexpected property" {
					d.Location = "body"
				}
				if isJSONDecodeError(d.Message) {
					d.Message = "invalid JSON input"
				}
			} else if e != nil && isJSONDecodeError(e.Error()) {
				errs[i] = &huma.ErrorDetail{Location: "body", Message: "invalid JSON input"}
			}
		}
		if isJSONDecodeError(msg) {
			msg = "invalid JSON input"
		}
		return newError(status, msg, errs...)
	}
}

func isJSONDecodeError(s string) bool {
	return strings.HasPrefix(s, "json:") ||
		strings.Contains(s, "cannot unmarshal") ||
		strings.Contains(s, "invalid character") ||
		strings.Contains(s, "invalid escape") ||
		strings.Contains(s, "unexpected end of JSON") ||
		strings.Contains(s, "unexpected EOF")
}

type service struct {
	token    string
	appMode  bool
	sem      chan struct{}
	mcpSem   chan struct{}
	mux      *http.ServeMux
	unlogged func(*http.Request) bool
	api      huma.API
	mcp      *mcp.Server
	log      *slog.Logger
}

func (s *service) acquireSlot(ctx context.Context) (func(), error) {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, huma.Error503ServiceUnavailable("inventariosd is busy processing concurrent inventory requests; retry shortly")
	}
}

func newService(token string, log *slog.Logger) (*service, http.Handler) {
	return newServiceWithOpts(token, false, log)
}

func newServiceWithOpts(token string, appMode bool, log *slog.Logger) (*service, http.Handler) {
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("inventariosd", version())
	if appMode {
		cfg.DocsPath = ""
	}
	cfg.Info.Description = "Local HTTP API (OpenAPI) and MCP server for Portugal's AT Comunicação de Inventários (Portaria n.º 2/2015 v1_02 and Portaria n.º 126/2019 valued v2_01): validate XML/CSV, summarize totals, build compliant files, and convert CSV <-> XML."
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearer": {Type: "http", Scheme: "bearer"},
	}
	cfg.Security = []map[string][]string{{"bearer": {}}}
	api := humago.New(mux, cfg)

	s := &service{
		token:   token,
		appMode: appMode,
		sem:     make(chan struct{}, maxConcurrentOps),
		mcpSem:  make(chan struct{}, maxConcurrentOps),
		mux:     mux,
		api:     api,
		mcp: mcp.NewServer(&mcp.Implementation{Name: "inventariosd", Version: version()},
			&mcp.ServerOptions{Instructions: instructions}),
		log: log,
	}

	s.api.UseMiddleware(s.authMiddleware)
	s.registerRoutes()

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		PropagateRequestCancellation: true,
		MaxRequestBodyBytes:          mcpMaxBody,
	})
	mux.Handle("/mcp", s.requireToken(scrubMCPErrors(mcpHandler)))

	return s, s.logging(s.limitConcurrency(mux))
}

// limitConcurrency acquires a semaphore slot BEFORE Huma, /app/inventarios/* (in app mode only),
// or the MCP handler reads multi-megabyte request bodies into memory.
// Small (<= 2 KiB) subscriptions/listen SSE streams bypass the 4 heavy slots; scrubMCPErrors
// verifies the JSON body method is truly "subscriptions/listen" so spoofed headers cannot bypass slots.
func (s *service) limitConcurrency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isLightListen := r.URL.Path == "/mcp" &&
			r.Header.Get("Mcp-Method") == "subscriptions/listen"
		heavyAPI := r.Method == http.MethodPost &&
			(strings.HasPrefix(r.URL.Path, "/v1/inventarios/") || (r.URL.Path == "/mcp" && !isLightListen)) &&
			tokenMatch(bearerToken(r.Header.Get("Authorization")), s.token)
		heavyApp := s.appMode &&
			r.Method == http.MethodPost &&
			strings.HasPrefix(r.URL.Path, "/app/inventarios/") &&
			r.Header.Get("X-Inventariosd-App") == "1"
		if heavyAPI || heavyApp {
			release, err := s.acquireSlot(r.Context())
			if err != nil {
				if r.Context().Err() != nil {
					http.Error(w, "request canceled", http.StatusRequestTimeout)
					return
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"title":"Service Unavailable","status":503,"detail":"inventariosd is busy processing concurrent inventory requests; retry shortly"}`))
				return
			}
			defer release()
			// Enforce a per-request 60s write deadline on all heavy/non-listen routes (including
			// slow/non-reading clients and untagged listen streams without Mcp-Method) while
			// keeping verified SEP-2575 subscriptions/listen SSE streams long-lived.
			rc := http.NewResponseController(w)
			_ = rc.SetWriteDeadline(time.Now().Add(60 * time.Second))
			defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
			if strings.HasPrefix(r.URL.Path, "/v1/inventarios/") {
				isBuild := r.URL.Path == "/v1/inventarios/build-xml" || r.URL.Path == "/v1/inventarios/build-csv"
				if !s.guardJSONRequest(w, r, isBuild) {
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

const (
	maxBuildJSONStocks        = 50000
	maxBuildJSONInvalidStocks = 50
	maxBuildJSONContainers    = 60000
	maxBuildJSONStructTokens  = 800000
	maxOtherJSONContainers    = 16
	maxOtherJSONStructTokens  = 64
	maxJSONNestingDepth       = 8
)

// guardJSONRequest pre-validates authenticated /v1/inventarios/* JSON bodies before Huma
// decodes them into map[string]any so multi-megabyte empty-object, duplicate-key, scalar-array,
// or unexpected-property floods cannot amplify into multi-gigabyte heap or >4 KiB error spikes.
func (s *service) guardJSONRequest(w http.ResponseWriter, r *http.Request, isBuild bool) bool {
	if r.Body == nil {
		return true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	if int64(len(raw)) > maxBody {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"title":"Request Entity Too Large","status":413,"detail":"request body exceeds maximum allowed size"}`))
		return false
	}
	if err := checkAPIJSON(raw, isBuild); err != nil {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"title":  "Unprocessable Entity",
			"status": http.StatusUnprocessableEntity,
			"detail": err.Error(),
		})
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return true
}

func checkAPIJSON(raw []byte, isBuild bool) error {
	maxContainers := maxOtherJSONContainers
	maxTokens := maxOtherJSONStructTokens
	if isBuild {
		maxContainers = maxBuildJSONContainers
		maxTokens = maxBuildJSONStructTokens
	}
	// Fast O(n) zero-allocation structural scan over unquoted JSON delimiters.
	inStr := false
	esc := false
	containers := 0
	structTokens := 0
	depth := 0
	for _, c := range raw {
		if inStr {
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			containers++
			structTokens++
			depth++
			if depth > maxJSONNestingDepth {
				return errors.New("JSON nesting depth exceeds maximum allowed limit")
			}
			if containers > maxContainers {
				return errors.New("inventory JSON exceeds maximum object/array limit (50,000 items); use XML/CSV upload or inventariosd convert")
			}
			if structTokens > maxTokens {
				return errors.New("inventory JSON exceeds maximum field/element token limit")
			}
		case '}', ']':
			if depth > 0 {
				depth--
			}
		case ',', ':':
			structTokens++
			if structTokens > maxTokens {
				return errors.New("inventory JSON exceeds maximum field/element token limit")
			}
		}
	}
	if !isBuild {
		return nil
	}
	return checkBuildJSONStream(raw)
}

func scanScalarObject(dec *json.Decoder, maxKeys int, errMsg string) error {
	tok, err := dec.Token()
	if err != nil {
		return nil // let Huma report syntax errors
	}
	d, ok := tok.(json.Delim)
	if !ok || d != '{' {
		return errors.New(errMsg)
	}
	keys := 0
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			return nil
		}
		keys++
		if keys > maxKeys {
			return errors.New(errMsg)
		}
		vt, err := dec.Token()
		if err != nil {
			return nil
		}
		if vd, isDelim := vt.(json.Delim); isDelim && (vd == '{' || vd == '[') {
			return errors.New(errMsg)
		}
	}
	_, _ = dec.Token() // closing '}'
	return nil
}

func checkBuildJSONStream(raw []byte) error {
	// Zero-map streaming token scan of build-xml / build-csv inputs.
	// Rejects duplicate top-level keys (including duplicate "stocks"), unknown top-level keys,
	// non-array "stocks", property floods inside header or stock items, and >50 invalid stock items.
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil // let Huma report syntax errors cleanly
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("inventory build request must be a JSON object")
	}
	seenTop := map[string]bool{}
	topKeys := 0
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil
		}
		key, _ := kt.(string)
		topKeys++
		if topKeys > 16 {
			return errors.New("inventory build request contains too many top-level fields")
		}
		lk := strings.ToLower(key)
		if seenTop[lk] {
			return errors.New("inventory build request contains duplicate top-level field")
		}
		seenTop[lk] = true

		switch key {
		case "header":
			if err := scanScalarObject(dec, 16, "header must be a flat JSON object with at most 16 fields"); err != nil {
				return err
			}
		case "stocks":
			at, err := dec.Token()
			if err != nil {
				return nil
			}
			if d, ok := at.(json.Delim); !ok || d != '[' {
				return errors.New("stocks must be a JSON array")
			}
			count := 0
			invalid := 0
			for dec.More() {
				count++
				if count > maxBuildJSONStocks {
					return errors.New("stocks exceeds maximum JSON build limit (50,000 items); use XML/CSV upload or inventariosd convert")
				}
				et, err := dec.Token()
				if err != nil {
					return nil
				}
				ed, isObj := et.(json.Delim)
				if !isObj || ed != '{' {
					if isObj && ed == '[' {
						return errors.New("validation failed: stocks entries must be JSON objects")
					}
					invalid++
					if invalid > maxBuildJSONInvalidStocks {
						return errors.New("validation failed: too many invalid stock items")
					}
					continue
				}
				var reqMask uint8
				itemKeys := 0
				itemBad := false
				for dec.More() {
					ikt, err := dec.Token()
					if err != nil {
						return nil
					}
					itemKeys++
					if itemKeys > 16 {
						return errors.New("validation failed: stock item exceeds maximum field count")
					}
					ik, _ := ikt.(string)
					switch ik {
					case "productCategory":
						reqMask |= 1 << 0
					case "productCode":
						reqMask |= 1 << 1
					case "productDescription":
						reqMask |= 1 << 2
					case "productNumberCode":
						reqMask |= 1 << 3
					case "closingStockQuantity":
						reqMask |= 1 << 4
					case "unitOfMeasure":
						reqMask |= 1 << 5
					case "closingStockValue":
						// optional in 1_02, required in 2_01
					default:
						itemBad = true
					}
					vt, err := dec.Token()
					if err != nil {
						return nil
					}
					if vd, isDelim := vt.(json.Delim); isDelim && (vd == '{' || vd == '[') {
						return errors.New("validation failed: stock item fields must be string values")
					}
					if _, isStr := vt.(string); !isStr {
						itemBad = true
					}
				}
				_, _ = dec.Token() // closing '}'
				if itemBad || reqMask != 0x3F {
					invalid++
					if invalid > maxBuildJSONInvalidStocks {
						return errors.New("validation failed: too many invalid stock items (at least 50 items invalid or missing required fields)")
					}
				}
			}
			_, _ = dec.Token() // closing ']'
		default:
			return errors.New("unexpected property in inventory build request")
		}
	}
	return nil
}

// scrubMCPErrors enforces mcpMaxBody (or mcpListenMaxBody + method check for subscriptions/listen)
// on POST /mcp and scrubs any MCP SDK error message on the way out without delaying streaming SSE
// responses or breaking JSON-RPC 4xx protocol negotiation (e.g. -32022 supported versions).
func scrubMCPErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		isListenHeader := r.Header.Get("Mcp-Method") == "subscriptions/listen"
		limit := int64(mcpMaxBody)
		if isListenHeader {
			limit = mcpListenMaxBody
		}
		if r.Body != nil {
			raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
			if err != nil {
				http.Error(w, "invalid request body", http.StatusBadRequest)
				return
			}
			if int64(len(raw)) > limit {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			if !json.Valid(raw) {
				http.Error(w, "invalid JSON-RPC request", http.StatusBadRequest)
				return
			}
			if isListenHeader {
				if !isExactListenRequest(raw) {
					http.Error(w, "invalid JSON-RPC request", http.StatusBadRequest)
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		sw := &mcpScrubWriter{dst: w, header: make(http.Header), status: http.StatusOK}
		next.ServeHTTP(sw, r)
		sw.finish()
	})
}

func isExactListenRequest(raw []byte) bool {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	methodCount := 0
	for k := range obj {
		if strings.EqualFold(k, "method") {
			if k != "method" {
				return false
			}
			methodCount++
		}
	}
	if methodCount != 1 {
		return false
	}
	var m string
	if err := json.Unmarshal(obj["method"], &m); err != nil {
		return false
	}
	return m == "subscriptions/listen"
}

type mcpScrubWriter struct {
	dst          http.ResponseWriter
	header       http.Header
	status       int
	wroteHeader  bool
	streamingSSE bool
	lineBuf      bytes.Buffer
	buf          bytes.Buffer
}

func (sw *mcpScrubWriter) Header() http.Header {
	if sw.streamingSSE {
		return sw.dst.Header()
	}
	return sw.header
}

func (sw *mcpScrubWriter) copyHeadersToDst() {
	for k, vv := range sw.header {
		if strings.EqualFold(k, "Content-Length") {
			continue
		}
		sw.dst.Header()[k] = append([]string(nil), vv...)
	}
}

func (sw *mcpScrubWriter) WriteHeader(code int) {
	if sw.wroteHeader {
		return
	}
	sw.wroteHeader = true
	sw.status = code
	ct := strings.ToLower(sw.header.Get("Content-Type"))
	if code < 400 && strings.Contains(ct, "text/event-stream") {
		sw.streamingSSE = true
		sw.copyHeadersToDst()
		sw.dst.WriteHeader(code)
	}
}

func (sw *mcpScrubWriter) Write(p []byte) (int, error) {
	if !sw.wroteHeader {
		sw.WriteHeader(http.StatusOK)
	}
	if !sw.streamingSSE {
		return sw.buf.Write(p)
	}
	_, _ = sw.lineBuf.Write(p)
	for {
		idx := bytes.IndexByte(sw.lineBuf.Bytes(), '\n')
		if idx < 0 {
			break
		}
		line := append([]byte(nil), sw.lineBuf.Next(idx+1)...)
		if _, err := sw.dst.Write(scrubSSELine(line)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (sw *mcpScrubWriter) Flush() {
	if sw.streamingSSE {
		if f, ok := sw.dst.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (sw *mcpScrubWriter) Unwrap() http.ResponseWriter {
	return sw.dst
}

func (sw *mcpScrubWriter) finish() {
	if sw.streamingSSE {
		if sw.lineBuf.Len() > 0 {
			_, _ = sw.dst.Write(scrubSSELine(sw.lineBuf.Bytes()))
			sw.lineBuf.Reset()
		}
		if f, ok := sw.dst.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	sw.copyHeadersToDst()
	body := sw.buf.Bytes()
	ct := strings.ToLower(sw.header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		if sw.status >= 400 {
			if scrubbed, ok := scrubJSONRPCBytes(body); ok {
				sw.dst.WriteHeader(sw.status)
				_, _ = sw.dst.Write(scrubbed)
				return
			}
			sw.dst.Header().Set("Content-Type", "text/plain; charset=utf-8")
			sw.dst.Header().Set("X-Content-Type-Options", "nosniff")
			sw.dst.WriteHeader(sw.status)
			_, _ = io.WriteString(sw.dst, safeMCPHTTPStatus(sw.status)+"\n")
			return
		}
		if bytes.Contains(body, []byte(`"error"`)) {
			if scrubbed, ok := scrubJSONRPCBytes(body); ok {
				body = scrubbed
			}
		}
		sw.dst.WriteHeader(sw.status)
		_, _ = sw.dst.Write(body)
		return
	}
	if sw.status >= 400 {
		sw.dst.Header().Set("Content-Type", "text/plain; charset=utf-8")
		sw.dst.Header().Set("X-Content-Type-Options", "nosniff")
		sw.dst.WriteHeader(sw.status)
		_, _ = io.WriteString(sw.dst, safeMCPHTTPStatus(sw.status)+"\n")
		return
	}
	sw.dst.WriteHeader(sw.status)
	_, _ = sw.dst.Write(body)
}

func safeMCPHTTPStatus(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "invalid JSON-RPC request"
	case http.StatusMethodNotAllowed:
		return "method not allowed"
	case http.StatusRequestEntityTooLarge:
		return "request body too large"
	case http.StatusUnsupportedMediaType:
		return "unsupported media type"
	case http.StatusNotAcceptable:
		return "not acceptable"
	default:
		if s := http.StatusText(code); s != "" {
			return strings.ToLower(s)
		}
		return "request error"
	}
}

func safeJSONRPCMessage(code int64) string {
	switch code {
	case -32700:
		return "parse error"
	case -32600:
		return "invalid request"
	case -32601:
		return "method not found"
	case -32602:
		return "invalid params"
	case -32603:
		return "internal error"
	case -32022:
		return "unsupported protocol version"
	default:
		return "JSON-RPC error"
	}
}

func scrubJSONRPCBytes(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw, false
	}
	if !scrubJSONRPCValue(v) {
		return raw, false
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw, false
	}
	return out, true
}

func scrubJSONRPCValue(v any) bool {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		if errObj, ok := x["error"].(map[string]any); ok {
			var code int64
			if num, ok := errObj["code"].(json.Number); ok {
				code, _ = num.Int64()
			}
			errObj["message"] = safeJSONRPCMessage(code)
			if code == -32022 {
				if data, ok := errObj["data"].(map[string]any); ok {
					if sup, ok := data["supported"]; ok {
						errObj["data"] = map[string]any{"supported": sup}
					} else {
						delete(errObj, "data")
					}
				} else {
					delete(errObj, "data")
				}
			} else {
				delete(errObj, "data")
			}
			changed = true
		}
	case []any:
		for _, item := range x {
			if scrubJSONRPCValue(item) {
				changed = true
			}
		}
	}
	return changed
}

func scrubSSELine(line []byte) []byte {
	hasLF := bytes.HasSuffix(line, []byte("\n"))
	body := bytes.TrimSuffix(line, []byte("\n"))
	hasCR := bytes.HasSuffix(body, []byte("\r"))
	body = bytes.TrimSuffix(body, []byte("\r"))
	if !bytes.HasPrefix(body, []byte("data:")) {
		return line
	}
	payload := bytes.TrimSpace(body[len("data:"):])
	if !bytes.Contains(payload, []byte(`"error"`)) {
		return line
	}
	scrubbed, ok := scrubJSONRPCBytes(payload)
	if !ok {
		return line
	}
	out := make([]byte, 0, len(scrubbed)+8)
	out = append(out, "data: "...)
	out = append(out, scrubbed...)
	if hasCR {
		out = append(out, '\r')
	}
	if hasLF {
		out = append(out, '\n')
	}
	return out
}

func (s *service) authMiddleware(ctx huma.Context, next func(huma.Context)) {
	if ctx.Operation() == nil {
		next(ctx)
		return
	}
	if !tokenMatch(bearerToken(ctx.Header("Authorization")), s.token) {
		ctx.SetHeader("WWW-Authenticate", `Bearer realm="inventariosd"`)
		huma.WriteErr(s.api, ctx, http.StatusUnauthorized, "valid bearer token required")
		return
	}
	next(ctx)
}

func (s *service) requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tokenMatch(bearerToken(r.Header.Get("Authorization")), s.token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="inventariosd"`)
			http.Error(w, "valid bearer token required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *service) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		if s.unlogged != nil && s.unlogged(r) && rw.status < 400 {
			return
		}
		s.log.Info("http", "method", r.Method, "path", r.URL.Path, "status", rw.status, "dur", time.Since(start).Round(time.Millisecond))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func bearerToken(hdr string) string {
	const prefix = "bearer "
	if len(hdr) < len(prefix) || !strings.EqualFold(hdr[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(hdr[len(prefix):])
}

func tokenMatch(got, want string) bool {
	if want == "" {
		return false
	}
	gh := sha256.Sum256([]byte(got))
	wh := sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(gh[:], wh[:]) == 1
}

func add[I, O any](s *service, op huma.Operation, run func(context.Context, *I) (*O, error)) {
	op.MaxBodyBytes = maxBody
	huma.Register(s.api, op, func(ctx context.Context, in *I) (*O, error) {
		out, err := run(ctx, in)
		return out, s.httpError(err)
	})

	t := reflect.TypeFor[I]()
	body, hasBody := t.FieldByName("Body")
	if hasBody {
		t = body.Type
	}
	reg := s.api.OpenAPI().Components.Schemas
	inHint, outHint := op.OperationID+"Request", op.OperationID+"Response"
	rules := reg.Schema(t, false, inHint)
	result, _ := reflect.TypeFor[O]().FieldByName("Body")

	destructive, openWorld := false, false
	inSchema := inlineSchema(reg, t, inHint)
	stripReadOnlyProps(inSchema)
	s.mcp.AddTool(&mcp.Tool{
		Name:         "inventarios_" + strings.ReplaceAll(op.OperationID, "-", "_"),
		Title:        op.Summary,
		Description:  op.Description,
		InputSchema:  inSchema,
		OutputSchema: inlineSchema(reg, result.Type, outHint),
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    true,
			IdempotentHint:  true,
			DestructiveHint: &destructive,
			OpenWorldHint:   &openWorld,
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		select {
		case s.mcpSem <- struct{}{}:
			defer func() { <-s.mcpSem }()
		default:
			return toolError(huma.Error503ServiceUnavailable("inventariosd is busy processing concurrent MCP requests; retry shortly")), nil
		}
		in := new(I)
		target := any(in)
		if hasBody {
			target = reflect.ValueOf(in).Elem().FieldByName("Body").Addr().Interface()
		}
		args := req.Params.Arguments
		if len(args) > maxBody {
			return toolError(huma.Error413RequestEntityTooLarge("request body exceeds maximum allowed size")), nil
		}
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage("{}")
		}
		isBuild := op.OperationID == "build-xml" || op.OperationID == "build-csv"
		if err := checkAPIJSON(args, isBuild); err != nil {
			return toolError(huma.Error422UnprocessableEntity(err.Error())), nil
		}
		var raw any
		if err := json.Unmarshal(args, &raw); err != nil {
			return toolError(huma.Error400BadRequest("the arguments are not valid JSON")), nil
		}
		res := &huma.ValidateResult{}
		huma.Validate(reg, rules, huma.NewPathBuffer(make([]byte, 0, 128), 0), huma.ModeWriteToServer, raw, res)
		if len(res.Errors) > 0 {
			se := huma.Error422UnprocessableEntity("validation failed", res.Errors...)
			var m *huma.ErrorModel
			if errors.As(se, &m) {
				for _, d := range m.Errors {
					if d != nil && d.Message == "unexpected property" {
						d.Location = ""
					}
				}
			}
			return toolError(se), nil
		}
		if err := json.Unmarshal(args, target); err != nil {
			return toolError(huma.Error400BadRequest("the arguments do not fit the tool's input")), nil
		}
		out, err := run(ctx, in)
		if err != nil {
			return toolError(s.httpError(err)), nil
		}
		b := reflect.ValueOf(out).Elem().FieldByName("Body").Interface()
		j, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(j)}},
			StructuredContent: json.RawMessage(j),
		}, nil
	})
}

func toolError(err error) *mcp.CallToolResult {
	text := err.Error()
	var m *huma.ErrorModel
	if errors.As(err, &m) {
		if b, e := json.Marshal(m); e == nil {
			text = string(b)
		}
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func (s *service) httpError(err error) error {
	if err == nil {
		return nil
	}
	var se huma.StatusError
	if errors.As(err, &se) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return huma.Error400BadRequest("request canceled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return huma.Error408RequestTimeout("request timed out")
	}
	if errors.Is(err, inventarios.ErrTooLarge) {
		return huma.Error413RequestEntityTooLarge("inventory file exceeds maximum allowed size")
	}
	var problems inventarios.Problems
	if errors.As(err, &problems) {
		details := make([]error, len(problems))
		for i, p := range problems {
			details[i] = &huma.ErrorDetail{Location: p.Field, Message: p.Message}
		}
		return huma.Error422UnprocessableEntity("AT inventory validation failed", details...)
	}
	if errors.Is(err, inventarios.ErrMalformedXML) {
		if strings.Contains(err.Error(), "unsupported XML character encoding") {
			return huma.Error400BadRequest("unsupported XML character encoding")
		}
		return huma.Error400BadRequest("invalid AT inventory XML: malformed syntax or structure")
	}
	if errors.Is(err, inventarios.ErrMalformedCSV) {
		return huma.Error400BadRequest("invalid AT inventory CSV: malformed header, columns, or decimal format")
	}
	return huma.Error400BadRequest("invalid inventory input")
}

func stripReadOnlyProps(schema map[string]any) {
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return
	}
	delete(props, "$schema")
}

func inlineSchema(reg huma.Registry, t reflect.Type, hint string) map[string]any {
	var m map[string]any
	b, _ := json.Marshal(reg.Schema(t, false, hint))
	_ = json.Unmarshal(b, &m)
	defs := reg.Map()
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				if d, ok := defs[strings.TrimPrefix(ref, "#/components/schemas/")]; ok {
					var dm map[string]any
					b, _ := json.Marshal(d)
					_ = json.Unmarshal(b, &dm)
					return walk(dm)
				}
			}
			for k, e := range x {
				x[k] = walk(e)
			}
			return x
		case []any:
			for i, e := range x {
				x[i] = walk(e)
			}
			return x
		}
		return v
	}
	walk(m)
	return m
}
