# inventarios

A dependency-free Go library (`github.com/opengovpt/inventarios`) and local daemon/app (`inventariosd`) for Portugal's **Comunicação de Inventários** to the Autoridade Tributária e Aduaneira (AT):

- **Portaria n.º 2/2015** (`1_02`, `urn:StockFile:PT_1_02`) — quantity-only stock tables (categories `M`, `P`, `A`, `S`, `T`)
- **Portaria n.º 126/2019** (`2_01`, `urn:StockFile:PT_2_01`) — valued stock tables (`ClosingStockValue` mandatory, including category `B` biological assets); originally enacted for fiscal periods starting in 2019 and successively postponed by SEAF dispatches (most recently Despacho SEAF / Lei do OE 2026) to the **2026 fiscal period** (filing deadline **31 January 2027** for taxpayers required to keep *inventário permanente*)
- **Both XML and CSV formats** (`;` field separator, `,` decimal separator per Portaria Art. 5.º): XML supports UTF-8, Windows-1252, ISO-8859-1, and ISO-8859-15 declarations; CSV supports UTF-8 (with optional BOM) and Windows-1252; exact rational-arithmetic totals (`math/big.Rat`), and safe CSV ↔ XML conversion (refusing to silently drop `1_02` optional values or fields containing `;`/CR/LF when writing CSV)

All operations run locally and never contact AT or transmit data over the internet.

> **Independent project.** `inventarios` and `inventariosd` are open-source community tools with no affiliation with the Autoridade Tributária e Aduaneira (AT).

## On your own computer

If you do not want to install Go, download the prebuilt `inventariosd` binary from the [latest release](https://github.com/opengovpt/inventarios/releases/latest):

| Computer | File |
|---|---|
| Windows (64-bit) | `inventariosd-windows-amd64.exe` |
| macOS (Apple Silicon) | `inventariosd-macos-arm64.tar.gz` |
| macOS (Intel) | `inventariosd-macos-amd64.tar.gz` |
| Linux (64-bit) | `inventariosd-linux-amd64.tar.gz` |

Double-click or run `inventariosd` (no arguments) to open the local Portuguese browser page (`http://127.0.0.1:8080/`). Drop any AT inventory XML or CSV file to validate every row against `Stock_1_2.xsd` / `Stock_2_01.xsd` rules, inspect category and unit totals, convert CSV ↔ XML, and connect Claude Desktop, Claude Code, or Codex over MCP with zero configuration.

On the first run, macOS Gatekeeper or Windows SmartScreen may ask you to confirm opening an unsigned community program. Verify the file hash against `SHA256SUMS` from the release before running.

## Go library

```bash
go get github.com/opengovpt/inventarios@latest
```

```go
sf := &inventarios.StockFile{
    Header: inventarios.StockHeader{
        FileVersion:           inventarios.Version201,
        TaxRegistrationNumber: "599999993",
        FiscalYear:            2026,
        EndDate:               "2026-12-31",
    },
    Stocks: []inventarios.Stock{
        {
            ProductCategory:      inventarios.CategoryMercadorias,
            ProductCode:          "SKU-001",
            ProductDescription:   "T-shirt algodão orgânico",
            ProductNumberCode:    "5601234567890",
            ClosingStockQuantity: "42",
            UnitOfMeasure:        "UN",
            ClosingStockValue:    "315.00",
        },
    },
}

if probs := inventarios.Check(sf); len(probs) > 0 {
    log.Fatal(probs)
}
var buf bytes.Buffer
if err := inventarios.WriteXML(&buf, sf); err != nil {
    log.Fatal(err)
}
```

## CLI, HTTP API, and MCP (`inventariosd`)

```bash
go install github.com/opengovpt/inventarios/inventariosd@latest
```

- `inventariosd` / `inventariosd app` — open the local browser page and publish `app.json` for local MCP clients
- `inventariosd check <file.xml|file.csv|->` — validate and print JSON summary (exit `0` valid, `1` validation problems, `2` error)
- `inventariosd convert --to xml --nif 599999993 --year 2026 --end-date 2026-12-31 stock.csv` — convert CSV ↔ XML
- `INVENTARIOSD_TOKEN="$(openssl rand -hex 24)" inventariosd serve` — serve the OpenAPI 3.1 HTTP API and `/mcp` endpoint
- `inventariosd mcp` — stdio MCP relay (auto-discovers a running `inventariosd app`)
- `inventariosd openapi [--3.0]` — print the OpenAPI specification

## XSD conformance testing

`TestTheSchema` validates generated `1_02`, `2_01`, and `NoStock=true` XML files directly against AT's official `Stock_1_2.xsd` and `Stock_2_01.xsd` schemas with `xmllint`:

```bash
INVENTARIOS_XSD_102=/path/to/Stock_1_2.xsd \
INVENTARIOS_XSD_201=/path/to/Stock_2_01.xsd \
GOWORK=off go test -v -run TestTheSchema .
```

## License

Apache License 2.0. See [LICENSE](LICENSE).
