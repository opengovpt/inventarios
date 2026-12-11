package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/opengovpt/inventarios"
)

const testToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

const sampleValuedXML = `<?xml version="1.0" encoding="UTF-8"?>
<StockFile xmlns="urn:StockFile:PT_2_01">
  <StockHeader>
    <FileVersion>2_01</FileVersion>
    <TaxRegistrationNumber>599999993</TaxRegistrationNumber>
    <FiscalYear>2026</FiscalYear>
    <EndDate>2026-12-31</EndDate>
    <NoStock>false</NoStock>
  </StockHeader>
  <Stock>
    <ProductCategory>M</ProductCategory>
    <ProductCode>SKU-1</ProductCode>
    <ProductDescription>Caneca cerâmica</ProductDescription>
    <ProductNumberCode>5601234567890</ProductNumberCode>
    <ClosingStockQuantity>10.5</ClosingStockQuantity>
    <UnitOfMeasure>UN</UnitOfMeasure>
    <ClosingStockValue>105.50</ClosingStockValue>
  </Stock>
</StockFile>
`

const sampleValuedCSV = "ProductCategory;ProductCode;ProductDescription;ProductNumberCode;ClosingStockQuantity;UnitOfMeasure;ClosingStockValue\r\n" +
	"M;SKU-1;Caneca cerâmica;5601234567890;10,5;UN;105,50\r\n"

func TestValidateToken(t *testing.T) {
	if err := validateToken("short"); err == nil {
		t.Fatal("expected short token to fail")
	}
	if err := validateToken("aaaaaaaaaaaaaaaaaaaaaaaa"); err == nil {
		t.Fatal("expected low-entropy token to fail")
	}
	if err := validateToken("abcdefghabcdefghabcdefgh"); err == nil {
		t.Fatal("expected periodic token to fail")
	}
	if err := validateToken(" " + testToken); err == nil {
		t.Fatal("expected padded token to fail")
	}
	if err := validateToken(testToken); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
}

func TestRESTEndpointsAndAuth(t *testing.T) {
	_, h := newService(testToken, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(h)
	defer srv.Close()

	// Unauthenticated request refused with 401.
	resp, err := http.Get(srv.URL + "/v1/categories")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}

	do := func(method, path string, body any) *http.Response {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// GET /v1/categories
	res := do(http.MethodGet, "/v1/categories", nil)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("categories status = %d", res.StatusCode)
	}
	var cats struct {
		Categories []inventarios.CategoryInfo `json:"categories"`
	}
	if err := json.NewDecoder(res.Body).Decode(&cats); err != nil {
		t.Fatal(err)
	}
	if len(cats.Categories) != 6 {
		t.Fatalf("want 6 categories, got %d", len(cats.Categories))
	}

	// POST /v1/inventarios/validate (XML)
	res2 := do(http.MethodPost, "/v1/inventarios/validate", map[string]any{"xml": sampleValuedXML})
	defer res2.Body.Close()
	if res2.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res2.Body)
		t.Fatalf("validate status = %d: %s", res2.StatusCode, b)
	}
	var valOut struct {
		Valid   bool                `json:"valid"`
		Format  string              `json:"format"`
		Summary inventarios.Summary `json:"summary"`
	}
	if err := json.NewDecoder(res2.Body).Decode(&valOut); err != nil {
		t.Fatal(err)
	}
	if !valOut.Valid || valOut.Format != "xml" || valOut.Summary.TotalValue != "105.50" {
		t.Fatalf("unexpected validate output: %+v", valOut)
	}

	// POST /v1/inventarios/convert (CSV -> XML)
	res3 := do(http.MethodPost, "/v1/inventarios/convert", map[string]any{
		"csv": sampleValuedCSV,
		"header": map[string]any{
			"taxRegistrationNumber": "599999993",
			"fiscalYear":            2026,
			"endDate":               "2026-12-31",
		},
		"to": "xml",
	})
	defer res3.Body.Close()
	if res3.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res3.Body)
		t.Fatalf("convert status = %d: %s", res3.StatusCode, b)
	}
	var convOut struct {
		Format  string `json:"format"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(res3.Body).Decode(&convOut); err != nil {
		t.Fatal(err)
	}
	if convOut.Format != "xml" || !strings.Contains(convOut.Content, "urn:StockFile:PT_2_01") {
		t.Fatalf("unexpected convert output: %+v", convOut)
	}

	// PII safety: unexpected property name with secret NIF must not be echoed.
	res4 := do(http.MethodPost, "/v1/inventarios/validate-nif", map[string]any{
		"nif":                  "599999993",
		"secretNIF599999993xx": "secret-value-leak",
	})
	defer res4.Body.Close()
	raw4, _ := io.ReadAll(res4.Body)
	if res4.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("want 422, got %d: %s", res4.StatusCode, raw4)
	}
	if strings.Contains(string(raw4), "secretNIF599999993xx") || strings.Contains(string(raw4), "secret-value-leak") {
		t.Fatalf("PII leaked in validation error: %s", raw4)
	}
}

func TestMCPToolsAndScrubbing(t *testing.T) {
	_, h := newService(testToken, slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(h)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Connect real MCP client over Streamable HTTP.
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0"}, nil)
	cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: srv.URL + "/mcp",
		HTTPClient: &http.Client{
			Transport: toInventariosd{find: at(srv.URL+"/mcp", testToken)},
		},
	}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	defer cs.Close()

	toolCount := 0
	for range cs.Tools(ctx, nil) {
		toolCount++
	}
	if toolCount != 8 {
		t.Fatalf("want 8 MCP tools, got %d", toolCount)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "inventarios_validate",
		Arguments: map[string]any{"xml": sampleValuedXML},
	})
	if err != nil {
		t.Fatalf("CallTool inventarios_validate: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}

	// Spoofed Mcp-Method: subscriptions/listen carrying tools/call (including case-variant METHOD key) must be rejected with 400.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"inventarios_list_categories"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"subscriptions/listen","params":{"name":"inventarios_list_categories"}}`,
	} {
		spoofReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(body))
		spoofReq.Header.Set("Authorization", "Bearer "+testToken)
		spoofReq.Header.Set("Content-Type", "application/json")
		spoofReq.Header.Set("Accept", "application/json, text/event-stream")
		spoofReq.Header.Set("Mcp-Method", "subscriptions/listen")
		spoofRes, err := http.DefaultClient.Do(spoofReq)
		if err != nil {
			t.Fatal(err)
		}
		spoofRes.Body.Close()
		if spoofRes.StatusCode != http.StatusBadRequest {
			t.Fatalf("spoofed subscriptions/listen want 400, got %d for %s", spoofRes.StatusCode, body)
		}
	}

	// Unsupported protocol version (-32022) preserves data.supported and drops data.requested.
	vReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":9007199254740993,"method":"initialize","params":{"protocolVersion":"1999-01-01-secretNIF","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	vReq.Header.Set("Authorization", "Bearer "+testToken)
	vReq.Header.Set("Content-Type", "application/json")
	vReq.Header.Set("Accept", "application/json, text/event-stream")
	vRes, err := http.DefaultClient.Do(vReq)
	if err != nil {
		t.Fatal(err)
	}
	vBody, _ := io.ReadAll(vRes.Body)
	vRes.Body.Close()
	if strings.Contains(string(vBody), "1999-01-01-secretNIF") {
		t.Fatalf("protocol version error leaked caller input: %s", vBody)
	}

	// Round 2 Blocker 1: large flood of empty "{}" stocks on REST /build-xml, /build-csv, and MCP must
	// be rejected immediately with a small bounded 422 response and negligible memory.
	flood := `{"header":{"fileVersion":"2_01","taxRegistrationNumber":"599999993","fiscalYear":2026,"endDate":"2026-12-31"},"stocks":[` +
		strings.Repeat("{},", 20000) + `{}]}`
	for _, ep := range []string{"/v1/inventarios/build-xml", "/v1/inventarios/build-csv"} {
		fReq, _ := http.NewRequest(http.MethodPost, srv.URL+ep, strings.NewReader(flood))
		fReq.Header.Set("Authorization", "Bearer "+testToken)
		fReq.Header.Set("Content-Type", "application/json")
		fRes, err := http.DefaultClient.Do(fReq)
		if err != nil {
			t.Fatalf("%s flood request failed: %v", ep, err)
		}
		fBody, _ := io.ReadAll(fRes.Body)
		fRes.Body.Close()
		if fRes.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s flood want 422, got %d: %s", ep, fRes.StatusCode, fBody)
		}
		if len(fBody) > 4096 {
			t.Fatalf("%s flood response too large: %d bytes", ep, len(fBody))
		}
	}
	emptyStocks := make([]map[string]any, 200)
	for i := range emptyStocks {
		emptyStocks[i] = map[string]any{}
	}
	mcpRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "inventarios_build_xml",
		Arguments: map[string]any{
			"header": map[string]any{
				"fileVersion":           "2_01",
				"taxRegistrationNumber": "599999993",
				"fiscalYear":            2026,
				"endDate":               "2026-12-31",
			},
			"stocks": emptyStocks,
		},
	})
	if err != nil {
		t.Fatalf("MCP flood CallTool err: %v", err)
	}
	if !mcpRes.IsError {
		t.Fatalf("MCP flood expected isError=true")
	}

	// R3-B1: Duplicate "stocks" bypass (first non-array, second giant scalar array)
	// and unbounded scalar property floods on both build and non-build routes must
	// reject fast with 422 and tiny (<4 KiB) responses.
	dupStocks := `{"header":{"fileVersion":"2_01","taxRegistrationNumber":"599999993","fiscalYear":2026,"endDate":"2026-12-31"},"stocks":1,"stocks":[` + strings.Repeat("0,", 100000) + `0]}`
	dupReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/inventarios/build-xml", strings.NewReader(dupStocks))
	dupReq.Header.Set("Authorization", "Bearer "+testToken)
	dupReq.Header.Set("Content-Type", "application/json")
	dupResp, err := http.DefaultClient.Do(dupReq)
	if err != nil {
		t.Fatal(err)
	}
	dupBody, _ := io.ReadAll(dupResp.Body)
	dupResp.Body.Close()
	if dupResp.StatusCode != http.StatusUnprocessableEntity || len(dupBody) >= 4096 {
		t.Fatalf("duplicate stocks bypass: status=%d len=%d body=%s", dupResp.StatusCode, len(dupBody), dupBody)
	}

	var propBuf strings.Builder
	propBuf.WriteByte('{')
	for i := 0; i < 50000; i++ {
		if i > 0 {
			propBuf.WriteByte(',')
		}
		fmt.Fprintf(&propBuf, `"k%d":1`, i)
	}
	propBuf.WriteByte('}')
	scalarFlood := propBuf.String()
	for _, ep := range []string{"/v1/inventarios/build-xml", "/v1/inventarios/validate"} {
		pReq, _ := http.NewRequest(http.MethodPost, srv.URL+ep, strings.NewReader(scalarFlood))
		pReq.Header.Set("Authorization", "Bearer "+testToken)
		pReq.Header.Set("Content-Type", "application/json")
		pResp, err := http.DefaultClient.Do(pReq)
		if err != nil {
			t.Fatal(err)
		}
		pBody, _ := io.ReadAll(pResp.Body)
		pResp.Body.Close()
		if pResp.StatusCode != http.StatusUnprocessableEntity || len(pBody) >= 4096 {
			t.Fatalf("scalar property flood on %s: status=%d len=%d", ep, pResp.StatusCode, len(pBody))
		}
	}

	// Normal 50-item empty "{}" stocks error response stays < 4 KiB (maxErrDetails=25).
	fifty := `{"header":{"fileVersion":"2_01","taxRegistrationNumber":"599999993","fiscalYear":2026,"endDate":"2026-12-31"},"stocks":[` + strings.Repeat("{},", 49) + `{}]}`
	fReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/inventarios/build-xml", strings.NewReader(fifty))
	fReq.Header.Set("Authorization", "Bearer "+testToken)
	fReq.Header.Set("Content-Type", "application/json")
	fResp, err := http.DefaultClient.Do(fReq)
	if err != nil {
		t.Fatal(err)
	}
	fBody, _ := io.ReadAll(fResp.Body)
	fResp.Body.Close()
	if fResp.StatusCode != http.StatusUnprocessableEntity || len(fBody) >= 4096 {
		t.Fatalf("50-item empty stocks: status=%d len=%d", fResp.StatusCode, len(fBody))
	}
}

func TestScrubMCPErrorsStreamingSSEAnd32022(t *testing.T) {
	// Verify streaming SSE delivers flushed events without buffering until handler return.
	flushed := make(chan struct{})
	release := make(chan struct{})
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":9007199254740993,\"error\":{\"code\":-32602,\"message\":\"secret NIF 599999993\",\"data\":{\"leak\":true}}}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(flushed)
		<-release
	})
	srv := httptest.NewServer(scrubMCPErrors(inner))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen"}`))
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	<-flushed
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	close(release)
	if err != nil {
		t.Fatalf("failed reading streamed SSE line before handler returned: %v", err)
	}
	if strings.Contains(line, "599999993") || strings.Contains(line, "leak") {
		t.Fatalf("SSE error not scrubbed: %s", line)
	}
	if !strings.Contains(line, "9007199254740993") || !strings.Contains(line, `"invalid params"`) {
		t.Fatalf("SSE line lost 64-bit ID or safe message: %s", line)
	}

	// Verify 400 application/json -32022 preserves supported and drops requested.
	h32022 := scrubMCPErrors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":7,"error":{"code":-32022,"message":"bad version secret","data":{"supported":["2025-06-18"],"requested":"secret"}}}`)
	}))
	rec := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"initialize"}`))
	h32022.ServeHTTP(rec, req2)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "secret") || strings.Contains(body, "requested") {
		t.Fatalf("-32022 leaked requested/secret: %s", body)
	}
	if !strings.Contains(body, `"supported":["2025-06-18"]`) {
		t.Fatalf("-32022 dropped supported list: %s", body)
	}
}

func TestCLICheckAndConvert(t *testing.T) {
	dir := t.TempDir()
	csvPath := filepath.Join(dir, "stock.csv")
	if err := os.WriteFile(csvPath, []byte(sampleValuedCSV), 0o600); err != nil {
		t.Fatal(err)
	}

	// Capture stdout for check & convert.
	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = runCheck(context.Background(), []string{
		"--nif", "599999993", "--year", "2026", "--end-date", "2026-12-31", csvPath,
	})
	_ = w.Close()
	os.Stdout = oldOut
	outBytes, _ := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("runCheck failed: %v\n%s", err, outBytes)
	}
	if !strings.Contains(string(outBytes), `"valid": true`) {
		t.Fatalf("expected valid:true, got %s", outBytes)
	}

	// Invalid NIF should exit with code 1.
	r2, w2, _ := os.Pipe()
	os.Stdout = w2
	err = runCheck(context.Background(), []string{
		"--nif", "111111111", "--year", "2026", "--end-date", "2026-12-31", csvPath,
	})
	_ = w2.Close()
	os.Stdout = oldOut
	_, _ = io.ReadAll(r2)
	_ = r2.Close()
	var ee *exitError
	if err == nil || !errorsAs(err, &ee) || ee.code != 1 {
		t.Fatalf("want exit code 1, got %v", err)
	}

	// Convert CSV -> XML.
	r3, w3, _ := os.Pipe()
	os.Stdout = w3
	err = runConvert(context.Background(), []string{
		"--to", "xml", "--nif", "599999993", "--year", "2026", "--end-date", "2026-12-31", csvPath,
	})
	_ = w3.Close()
	os.Stdout = oldOut
	xmlBytes, _ := io.ReadAll(r3)
	_ = r3.Close()
	if err != nil {
		t.Fatalf("runConvert failed: %v", err)
	}
	if !strings.Contains(string(xmlBytes), "urn:StockFile:PT_2_01") {
		t.Fatalf("unexpected converted XML: %s", xmlBytes)
	}
}

func errorsAs(err error, target **exitError) bool {
	if e, ok := err.(*exitError); ok {
		*target = e
		return true
	}
	return false
}
