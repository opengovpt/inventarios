// Command inventariosd exposes Portugal's AT Comunicação de Inventários (Portaria n.º 2/2015
// v1_02 and Portaria n.º 126/2019 valued v2_01) library as a local browser app, an HTTP API
// (OpenAPI 3.1/3.0.3), an MCP server, and a local CLI auditor/converter.
//
//	inventariosd app      on your own computer: open inventariosd's browser page to validate,
//	                      summarize, and convert XML/CSV inventory files locally (default)
//	inventariosd serve    serve the HTTP API and MCP endpoint (/mcp)
//	inventariosd openapi  print the OpenAPI document (3.1, or 3.0.3 with --3.0)
//	inventariosd mcp      relay a running inventariosd's MCP tools over stdin/stdout
//	inventariosd check    validate and summarize an AT inventory XML or CSV file
//	inventariosd convert  convert an AT inventory file between XML and CSV
//	inventariosd version  print inventariosd's version
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/opengovpt/inventarios"
)

// exitError carries an explicit process exit code (1 = validation failed, 2 = usage/operational error).
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cmd, args := "app", []string(nil)
	if len(os.Args) > 1 {
		cmd, args = os.Args[1], os.Args[2:]
	}
	ctx, stop := untilAskedToEnd(context.Background())
	defer stop()

	var err error
	switch cmd {
	case "app":
		err = runApp(ctx, log, args, os.Stderr)
	case "serve":
		err = serve(ctx, log, args)
	case "openapi":
		err = openapi(args)
	case "mcp":
		err = stdio(ctx, args)
	case "check":
		err = runCheck(ctx, args)
	case "convert":
		err = runConvert(ctx, args)
	case "version", "--version":
		fmt.Printf("inventariosd %s\n", version())
	case "help", "-h", "--help":
		fmt.Println("usage: inventariosd app | serve | openapi | mcp | check | convert | version")
	default:
		err = &exitError{code: 2, err: fmt.Errorf("unknown command %q: inventariosd app | serve | openapi | mcp | check | convert | version", cmd)}
	}
	if err != nil {
		code := 2
		var ee *exitError
		if errors.As(err, &ee) {
			code = ee.code
		}
		log.Error(err.Error())
		os.Exit(code)
	}
}

func untilAskedToEnd(ctx context.Context) (context.Context, context.CancelFunc) {
	asks := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		asks = append(asks, syscall.SIGHUP)
	}
	sctx, stop := signal.NotifyContext(ctx, asks...)
	go func() {
		<-sctx.Done()
		stop()
	}()
	return sctx, stop
}

func validateToken(token string) error {
	if len(token) < 24 {
		return errors.New("set INVENTARIOSD_TOKEN to at least 24 characters (openssl rand -hex 24)")
	}
	if strings.TrimSpace(token) != token {
		return errors.New("INVENTARIOSD_TOKEN must not start or end with whitespace")
	}
	distinct := map[rune]struct{}{}
	for _, r := range token {
		if r < 0x20 || r == 0x7f {
			return errors.New("INVENTARIOSD_TOKEN must not contain control characters")
		}
		distinct[r] = struct{}{}
	}
	if len(distinct) < 8 || isPeriodicToken(token) {
		return errors.New("INVENTARIOSD_TOKEN is too weak (use openssl rand -hex 24)")
	}
	return nil
}

func isPeriodicToken(s string) bool {
	for p := 1; p <= len(s)/2 && p <= 8; p++ {
		if len(s)%p != 0 {
			continue
		}
		if strings.Repeat(s[:p], len(s)/p) == s {
			return true
		}
	}
	return false
}

func serve(ctx context.Context, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "address to listen on (use TLS proxy for non-loopback)")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return &exitError{code: 2, err: errors.New("serve takes no positional arguments")}
	}

	token := os.Getenv("INVENTARIOSD_TOKEN")
	_ = os.Unsetenv("INVENTARIOSD_TOKEN")
	if err := validateToken(token); err != nil {
		return &exitError{code: 2, err: err}
	}
	if host, _, err := net.SplitHostPort(*addr); err != nil || !loopback(host) {
		log.Warn("binding non-loopback address over plain HTTP; place TLS in front for remote callers", "addr", *addr)
	}
	_, h := newService(token, log)
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	return serveOn(ctx, log, ln, h)
}

func serveOn(ctx context.Context, log *slog.Logger, ln net.Listener, h http.Handler) error {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	log.Info("listening", "addr", ln.Addr().String())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

func openapi(args []string) error {
	fs := flag.NewFlagSet("openapi", flag.ExitOnError)
	v30 := fs.Bool("3.0", false, "write OpenAPI 3.0.3 instead of 3.1")
	server := fs.String("server", "", "inventariosd's public URL for the OpenAPI servers block")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return &exitError{code: 2, err: errors.New("openapi takes no positional arguments")}
	}

	s, _ := newService("token", slog.New(slog.DiscardHandler))
	if *server != "" {
		s.api.OpenAPI().Servers = []*huma.Server{{URL: *server}}
	}
	var b []byte
	var err error
	if *v30 {
		b, err = s.api.OpenAPI().Downgrade()
	} else {
		b, err = json.Marshal(s.api.OpenAPI())
	}
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return err
	}
	out.WriteByte('\n')
	_, err = os.Stdout.Write(out.Bytes())
	return err
}

func readInputBytes(arg string, maxBytes int64) ([]byte, error) {
	var r io.Reader
	if arg == "-" {
		r = os.Stdin
	} else {
		f, err := os.Open(arg)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	limit := maxBytes + 1
	if maxBytes == math.MaxInt64 {
		limit = math.MaxInt64
	}
	raw, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, err
	}
	if maxBytes < math.MaxInt64 && int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("%w (pass --max-bytes with a larger byte limit)", inventarios.ErrTooLarge)
	}
	return raw, nil
}

func detectFormat(raw []byte, hint string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(hint)) {
	case "", "auto":
		trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
		if len(trimmed) > 0 && trimmed[0] == '<' {
			return "xml", nil
		}
		return "csv", nil
	case "xml":
		return "xml", nil
	case "csv":
		return "csv", nil
	default:
		return "", fmt.Errorf("unknown format %q: use auto, xml, or csv", hint)
	}
}

func parseStockBytes(raw []byte, format string, hdr inventarios.StockHeader, maxBytes int64) (*inventarios.StockFile, string, error) {
	fmtName, err := detectFormat(raw, format)
	if err != nil {
		return nil, "", err
	}
	if fmtName == "xml" {
		sf, err := inventarios.ReadXMLMax(bytes.NewReader(raw), maxBytes)
		return sf, "xml", err
	}
	sf, err := inventarios.ReadCSVMax(bytes.NewReader(raw), hdr, maxBytes)
	return sf, "csv", err
}

func runCheck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	format := fs.String("format", "auto", "input format: auto, xml, or csv")
	ver := fs.String("version", "", "CSV header FileVersion (1_02 or 2_01; inferred from CSV columns if omitted)")
	nif := fs.String("nif", "", "CSV header TaxRegistrationNumber (9-digit Portuguese NIF)")
	year := fs.Int("year", 0, "CSV header FiscalYear (e.g. 2026)")
	endDate := fs.String("end-date", "", "CSV header EndDate (YYYY-MM-DD)")
	maxBytes := fs.Int64("max-bytes", inventarios.DefaultMaxBytes, "maximum input size in bytes")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return &exitError{code: 2, err: errors.New("usage: inventariosd check [--format auto|xml|csv] [--version 1_02|2_01] [--nif NIF] [--year YYYY] [--end-date YYYY-MM-DD] [--max-bytes N] <file | ->")}
	}
	if *maxBytes <= 0 {
		return &exitError{code: 2, err: errors.New("--max-bytes must be positive")}
	}
	raw, err := readInputBytes(fs.Arg(0), *maxBytes)
	if err != nil {
		return &exitError{code: 2, err: err}
	}
	if err := ctx.Err(); err != nil {
		return &exitError{code: 2, err: err}
	}
	hdr := inventarios.StockHeader{
		FileVersion:           *ver,
		TaxRegistrationNumber: *nif,
		FiscalYear:            *year,
		EndDate:               *endDate,
	}
	sf, fmtName, err := parseStockBytes(raw, *format, hdr, *maxBytes)
	if err != nil {
		return &exitError{code: 2, err: err}
	}
	probs, total := inventarios.CheckLimit(sf, inventarios.DefaultMaxProblems)
	if probs == nil {
		probs = []inventarios.Problem{}
	}
	report := struct {
		Valid        bool                  `json:"valid"`
		Format       string                `json:"format"`
		ProblemCount int                   `json:"problemCount"`
		Truncated    bool                  `json:"truncated,omitempty"`
		Problems     []inventarios.Problem `json:"problems"`
		Summary      inventarios.Summary   `json:"summary"`
	}{
		Valid:        total == 0,
		Format:       fmtName,
		ProblemCount: total,
		Truncated:    total > len(probs),
		Problems:     probs,
		Summary:      inventarios.SummarizeWithValid(sf, total == 0),
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return &exitError{code: 2, err: err}
	}
	if !report.Valid {
		return &exitError{code: 1, err: errors.New("inventory validation failed")}
	}
	return nil
}

func runConvert(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("convert", flag.ExitOnError)
	from := fs.String("from", "auto", "input format: auto, xml, or csv")
	to := fs.String("to", "xml", "output format: xml or csv")
	ver := fs.String("version", "", "CSV header FileVersion (1_02 or 2_01; inferred from CSV columns if omitted)")
	nif := fs.String("nif", "", "CSV header TaxRegistrationNumber (9-digit Portuguese NIF)")
	year := fs.Int("year", 0, "CSV header FiscalYear (e.g. 2026)")
	endDate := fs.String("end-date", "", "CSV header EndDate (YYYY-MM-DD)")
	maxBytes := fs.Int64("max-bytes", inventarios.DefaultMaxBytes, "maximum input size in bytes")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return &exitError{code: 2, err: errors.New("usage: inventariosd convert [--from auto|xml|csv] --to xml|csv [--version 1_02|2_01] [--nif NIF] [--year YYYY] [--end-date YYYY-MM-DD] [--max-bytes N] <file | ->")}
	}
	if *maxBytes <= 0 {
		return &exitError{code: 2, err: errors.New("--max-bytes must be positive")}
	}
	target := strings.ToLower(strings.TrimSpace(*to))
	if target != "xml" && target != "csv" {
		return &exitError{code: 2, err: fmt.Errorf("unknown --to format %q: use xml or csv", *to)}
	}
	raw, err := readInputBytes(fs.Arg(0), *maxBytes)
	if err != nil {
		return &exitError{code: 2, err: err}
	}
	if err := ctx.Err(); err != nil {
		return &exitError{code: 2, err: err}
	}
	hdr := inventarios.StockHeader{
		FileVersion:           *ver,
		TaxRegistrationNumber: *nif,
		FiscalYear:            *year,
		EndDate:               *endDate,
	}
	sf, _, err := parseStockBytes(raw, *from, hdr, *maxBytes)
	if err != nil {
		return &exitError{code: 2, err: err}
	}
	var out bytes.Buffer
	if target == "xml" {
		err = inventarios.WriteXML(&out, sf)
	} else {
		err = inventarios.WriteCSV(&out, sf)
	}
	if err != nil {
		var probs inventarios.Problems
		if errors.As(err, &probs) {
			return &exitError{code: 1, err: err}
		}
		return &exitError{code: 2, err: err}
	}
	_, err = os.Stdout.Write(out.Bytes())
	return err
}
