// Package inventarios reads, validates, summarizes, builds, and converts Portugal's
// AT Comunicação de Inventários files under Portaria n.º 2/2015 (v1_02, quantities)
// and Portaria n.º 126/2019 (v2_01, valued stocks), in both XML and CSV formats.
//
// All operations run locally with zero external dependencies and never contact AT.
package inventarios

import (
	"errors"
	"fmt"
	"strings"
)

const (
	// Version102 is the non-valued inventory schema (Portaria n.º 2/2015, Stock_1_2.xsd).
	Version102 = "1_02"
	// Version201 is the valued inventory schema (Portaria n.º 126/2019, Stock_2_01.xsd).
	Version201 = "2_01"

	// Namespace102 is the XML namespace for StockFile version 1_02.
	Namespace102 = "urn:StockFile:PT_1_02"
	// Namespace201 is the XML namespace for StockFile version 2_01.
	Namespace201 = "urn:StockFile:PT_2_01"

	// DefaultMaxBytes caps ReadXML and ReadCSV input sizes at 64 MiB.
	DefaultMaxBytes int64 = 64 << 20

	// DefaultMaxProblems caps the number of Problem entries returned by Check
	// so pathological files cannot amplify memory usage.
	DefaultMaxProblems = 1000
)

// ProductCategory values defined in Portaria n.º 2/2015 and Portaria n.º 126/2019.
const (
	CategoryMercadorias      = "M" // Mercadorias
	CategoryMateriasPrimas   = "P" // Matérias-primas, subsidiárias e de consumo
	CategoryProdutosAcabados = "A" // Produtos acabados e intermédios
	CategorySubprodutos      = "S" // Subprodutos, desperdícios e refugos
	CategoryProdutosEmCurso  = "T" // Produtos e trabalhos em curso
	CategoryAtivosBiologicos = "B" // Ativos biológicos (v2_01 only, Portaria n.º 126/2019)
)

// CategoryInfo describes an official AT ProductCategory code.
type CategoryInfo struct {
	Code       string `json:"code"`
	Portuguese string `json:"portuguese"`
	English    string `json:"english"`
	ValuedOnly bool   `json:"valuedOnly,omitempty"`
}

// Categories lists all official ProductCategory codes in statutory order.
var Categories = []CategoryInfo{
	{Code: CategoryMercadorias, Portuguese: "Mercadorias", English: "Goods for resale"},
	{Code: CategoryMateriasPrimas, Portuguese: "Matérias-primas, subsidiárias e de consumo", English: "Raw materials, consumables and supplies"},
	{Code: CategoryProdutosAcabados, Portuguese: "Produtos acabados e intermédios", English: "Finished and intermediate goods"},
	{Code: CategorySubprodutos, Portuguese: "Subprodutos, desperdícios e refugos", English: "By-products, waste and scrap"},
	{Code: CategoryProdutosEmCurso, Portuguese: "Produtos e trabalhos em curso", English: "Work in progress"},
	{Code: CategoryAtivosBiologicos, Portuguese: "Ativos biológicos", English: "Biological assets", ValuedOnly: true},
}

// LookupCategory returns metadata for a ProductCategory code.
func LookupCategory(code string) (CategoryInfo, bool) {
	for _, c := range Categories {
		if c.Code == code {
			return c, true
		}
	}
	return CategoryInfo{}, false
}

// StockFile represents an AT Comunicação de Inventários file (StockHeader + Stock lines).
type StockFile struct {
	Header StockHeader `json:"header"`
	Stocks []Stock     `json:"stocks"`
}

// StockHeader holds the taxpayer and fiscal period metadata (XML StockHeader).
type StockHeader struct {
	FileVersion           string `json:"fileVersion"`
	TaxRegistrationNumber string `json:"taxRegistrationNumber"`
	FiscalYear            int    `json:"fiscalYear"`
	EndDate               string `json:"endDate"`
	NoStock               bool   `json:"noStock"`
}

// Stock represents a single product line in the AT inventory table.
type Stock struct {
	ProductCategory      string `json:"productCategory"`
	ProductCode          string `json:"productCode"`
	ProductDescription   string `json:"productDescription"`
	ProductNumberCode    string `json:"productNumberCode"`
	ClosingStockQuantity string `json:"closingStockQuantity"`
	UnitOfMeasure        string `json:"unitOfMeasure"`
	ClosingStockValue    string `json:"closingStockValue,omitempty"`
}

// Problem describes a single statutory or schema violation at a field path.
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (p Problem) Error() string {
	if p.Field == "" {
		return p.Message
	}
	return p.Field + ": " + p.Message
}

// Problems is a collection of validation problems.
type Problems []Problem

func (ps Problems) Error() string {
	if len(ps) == 0 {
		return ""
	}
	if len(ps) == 1 {
		return ps[0].Error()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d validation problems: ", len(ps))
	for i, p := range ps {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(p.Error())
		if i >= 4 && len(ps) > 5 {
			fmt.Fprintf(&b, "; ... and %d more", len(ps)-i-1)
			break
		}
	}
	return b.String()
}

// Summary holds exact rational-arithmetic aggregates over a StockFile.
type Summary struct {
	Valid                 bool              `json:"valid"`
	FileVersion           string            `json:"fileVersion"`
	TaxRegistrationNumber string            `json:"taxRegistrationNumber,omitempty"`
	FiscalYear            int               `json:"fiscalYear,omitempty"`
	EndDate               string            `json:"endDate,omitempty"`
	NoStock               bool              `json:"noStock"`
	ItemCount             int               `json:"itemCount"`
	ValuedItemCount       int               `json:"valuedItemCount"`
	TotalValue            string            `json:"totalValue,omitempty"`
	ByCategory            []CategorySummary `json:"byCategory"`
	ByUnit                []UnitSummary     `json:"byUnit"`
}

// CategorySummary aggregates items and closing stock value for one ProductCategory.
type CategorySummary struct {
	Category    string `json:"category"`
	Description string `json:"description"`
	ItemCount   int    `json:"itemCount"`
	TotalValue  string `json:"totalValue,omitempty"`
}

// UnitSummary aggregates item count, exact total quantity, and value for one UnitOfMeasure.
type UnitSummary struct {
	UnitOfMeasure string `json:"unitOfMeasure"`
	ItemCount     int    `json:"itemCount"`
	TotalQuantity string `json:"totalQuantity"`
	TotalValue    string `json:"totalValue,omitempty"`
}

var (
	// ErrTooLarge is returned when input exceeds the configured byte cap.
	ErrTooLarge = errors.New("inventarios: input exceeds maximum allowed size")
	// ErrMalformedXML is returned when XML input cannot be parsed or violates safety checks.
	ErrMalformedXML = errors.New("inventarios: malformed XML")
	// ErrMalformedCSV is returned when CSV input violates Portaria n.º 2/2015 / 126/2019 structure.
	ErrMalformedCSV = errors.New("inventarios: malformed CSV")
)
