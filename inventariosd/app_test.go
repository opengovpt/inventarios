package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAppSecurityInspectConvertAndRelay(t *testing.T) {
	dir := t.TempDir()
	oldNoteDir := noteDir
	noteDir = func() (string, error) { return dir, nil }
	defer func() { noteDir = oldNoteDir }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- runApp(ctx, slog.New(slog.DiscardHandler), []string{"--addr", "127.0.0.1:0", "--no-browser"}, &out)
	}()

	// Wait for app.json note to appear and verify proof-of-life.
	var n note
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := readNote(); err == nil {
			if _, ok := running(ctx, got); ok {
				n = got
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if n.URL == "" {
		t.Fatalf("app did not start in time; output=%s", out.String())
	}
	base := strings.TrimSuffix(n.URL, "/mcp")

	// GET / returns CSP header.
	resp, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("GET / status=%d csp=%q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}

	// Cross-origin request must be refused with 403.
	badReq, _ := http.NewRequest(http.MethodPost, base+"/app/inventarios/inspect", strings.NewReader(`{}`))
	badReq.Header.Set("Origin", "https://evil.example")
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("X-Inventariosd-App", "1")
	badRes, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badRes.Body.Close()
	if badRes.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin want 403, got %d", badRes.StatusCode)
	}

	// Missing X-Inventariosd-App header must be refused with 403.
	noHdrReq, _ := http.NewRequest(http.MethodPost, base+"/app/inventarios/inspect", strings.NewReader(`{}`))
	noHdrReq.Header.Set("Content-Type", "application/json")
	noHdrRes, err := http.DefaultClient.Do(noHdrReq)
	if err != nil {
		t.Fatal(err)
	}
	noHdrRes.Body.Close()
	if noHdrRes.StatusCode != http.StatusForbidden {
		t.Fatalf("missing app header want 403, got %d", noHdrRes.StatusCode)
	}

	// Inspect Windows-1252 CSV via base64.
	win1252CSV := append(
		[]byte("ProductCategory;ProductCode;ProductDescription;ProductNumberCode;ClosingStockQuantity;UnitOfMeasure;ClosingStockValue\r\nM;P1;A"),
		0xE7, 0xE3, 'o', ';', '5', '6', '0', '1', ';', '3', ',', '5', ';', 'U', 'N', ';', '3', '5', ',', '0', '0', '\r', '\n',
	)
	payload, _ := json.Marshal(map[string]any{
		"fileBase64": base64.StdEncoding.EncodeToString(win1252CSV),
		"format":     "auto",
		"header": map[string]any{
			"taxRegistrationNumber": "599999993",
			"fiscalYear":            2026,
			"endDate":               "2026-12-31",
		},
	})
	insReq, _ := http.NewRequest(http.MethodPost, base+"/app/inventarios/inspect", bytes.NewReader(payload))
	insReq.Header.Set("Content-Type", "application/json")
	insReq.Header.Set("X-Inventariosd-App", "1")
	insRes, err := http.DefaultClient.Do(insReq)
	if err != nil {
		t.Fatal(err)
	}
	insBody, _ := io.ReadAll(insRes.Body)
	insRes.Body.Close()
	if insRes.StatusCode != http.StatusOK || !strings.Contains(string(insBody), `"valid":true`) {
		t.Fatalf("inspect failed: status=%d body=%s", insRes.StatusCode, insBody)
	}

	// Convert CSV -> XML via /app/inventarios/convert.
	convPayload, _ := json.Marshal(map[string]any{
		"fileBase64": base64.StdEncoding.EncodeToString(win1252CSV),
		"format":     "auto",
		"header": map[string]any{
			"taxRegistrationNumber": "599999993",
			"fiscalYear":            2026,
			"endDate":               "2026-12-31",
		},
		"to": "xml",
	})
	cReq, _ := http.NewRequest(http.MethodPost, base+"/app/inventarios/convert", bytes.NewReader(convPayload))
	cReq.Header.Set("Content-Type", "application/json")
	cReq.Header.Set("X-Inventariosd-App", "1")
	cRes, err := http.DefaultClient.Do(cReq)
	if err != nil {
		t.Fatal(err)
	}
	cBody, _ := io.ReadAll(cRes.Body)
	cRes.Body.Close()
	if cRes.StatusCode != http.StatusOK || !strings.Contains(string(cBody), "Ação") {
		t.Fatalf("convert failed: status=%d body=%s", cRes.StatusCode, cBody)
	}

	// Verify MCP relay discovers running app via app.json.
	tClient, tServer := mcp.NewInMemoryTransports()
	rctx, rcancel := context.WithCancel(ctx)
	relayDone := make(chan error, 1)
	go func() {
		relayDone <- relay(rctx, fromNote, tServer)
	}()
	mc := mcp.NewClient(&mcp.Implementation{Name: "test-relay", Version: "1"}, nil)
	mcs, err := mc.Connect(rctx, tClient, nil)
	if err != nil {
		t.Fatalf("relay connect: %v", err)
	}
	callRes, err := mcs.CallTool(rctx, &mcp.CallToolParams{Name: "inventarios_list_categories"})
	if err != nil || callRes.IsError {
		t.Fatalf("relay tool call failed: res=%+v err=%v", callRes, err)
	}
	_ = mcs.Close()
	rcancel()
	<-relayDone

	// /docs must be disabled in app mode (no external unpkg.com script on app origin).
	docsRes, err := http.Get(base + "/docs")
	if err != nil {
		t.Fatal(err)
	}
	docsRes.Body.Close()
	if docsRes.StatusCode != http.StatusNotFound {
		t.Fatalf("/docs in app mode want 404, got %d", docsRes.StatusCode)
	}

	// Quit via /app/quit.
	qReq, _ := http.NewRequest(http.MethodPost, base+"/app/quit", strings.NewReader(`{}`))
	qReq.Header.Set("Content-Type", "application/json")
	qReq.Header.Set("X-Inventariosd-App", "1")
	qRes, err := http.DefaultClient.Do(qReq)
	if err != nil {
		t.Fatal(err)
	}
	qRes.Body.Close()
	if qRes.StatusCode != http.StatusOK {
		t.Fatalf("quit status=%d", qRes.StatusCode)
	}
	if err := <-done; err != nil {
		t.Fatalf("runApp returned error: %v", err)
	}
}

func TestAppPageHasNoHTMLSinks(t *testing.T) {
	b, err := pageFiles.ReadFile("page/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, forbidden := range []string{"inner" + "HTML", "outer" + "HTML", "insertAdjacent" + "HTML", "document.write"} {
		if strings.Contains(src, forbidden) {
			t.Fatalf("page/app.js contains forbidden DOM sink %q", forbidden)
		}
	}
}

func TestOpenAPIAndLocalhostGuard(t *testing.T) {
	s, _ := newService(testToken, slog.New(slog.DiscardHandler))
	b31, err := json.Marshal(s.api.OpenAPI())
	if err != nil || !strings.Contains(string(b31), "/v1/inventarios/convert") {
		t.Fatalf("OpenAPI 3.1 error: %v", err)
	}
	b30, err := s.api.OpenAPI().Downgrade()
	if err != nil || !strings.Contains(string(b30), "3.0.3") {
		t.Fatalf("OpenAPI 3.0.3 downgrade error: %v", err)
	}

	a := &app{s: s, log: slog.New(slog.DiscardHandler)}
	h := a.local(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "http://evil.example/app/state", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback Host want 403, got %d", rec.Code)
	}
}
