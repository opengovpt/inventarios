package inventarios_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/opengovpt/inventarios"
)

// TestTheSchema validates generated 1_02, 2_01, and NoStock=true XML files against AT's
// official Stock_1_2.xsd and Stock_2_01.xsd schemas using xmllint when env vars are set.
func TestTheSchema(t *testing.T) {
	xsd102 := os.Getenv("INVENTARIOS_XSD_102")
	xsd201 := os.Getenv("INVENTARIOS_XSD_201")
	if xsd102 == "" && xsd201 == "" {
		t.Skip("set INVENTARIOS_XSD_102 and/or INVENTARIOS_XSD_201 to run xmllint conformance checks")
	}
	if _, err := exec.LookPath("xmllint"); err != nil {
		t.Fatalf("xmllint not found: %v", err)
	}

	validate := func(name, xsd string, sf *inventarios.StockFile) {
		t.Helper()
		var buf bytes.Buffer
		if err := inventarios.WriteXML(&buf, sf); err != nil {
			t.Fatalf("%s WriteXML: %v", name, err)
		}
		tmp := filepath.Join(t.TempDir(), name+".xml")
		if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("xmllint", "--noout", "--schema", xsd, tmp).CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed xmllint against %s: %v\n%s\nXML:\n%s", name, xsd, err, out, buf.String())
		}
	}

	if xsd102 != "" {
		validate("v1_02_items", xsd102, &inventarios.StockFile{
			Header: inventarios.StockHeader{
				FileVersion:           inventarios.Version102,
				TaxRegistrationNumber: "599999993",
				FiscalYear:            2025,
				EndDate:               "2025-12-31",
			},
			Stocks: []inventarios.Stock{
				{
					ProductCategory:      inventarios.CategoryMercadorias,
					ProductCode:          "M001",
					ProductDescription:   "Produto de exemplo",
					ProductNumberCode:    "5601234567890",
					ClosingStockQuantity: "10.50",
					UnitOfMeasure:        "UN",
				},
			},
		})
		validate("v1_02_nostock", xsd102, &inventarios.StockFile{
			Header: inventarios.StockHeader{
				FileVersion:           inventarios.Version102,
				TaxRegistrationNumber: "599999993",
				FiscalYear:            2025,
				EndDate:               "2025-12-31",
				NoStock:               true,
			},
		})
	}

	if xsd201 != "" {
		validate("v2_01_valued", xsd201, sampleValued())
		validate("v2_01_nostock", xsd201, &inventarios.StockFile{
			Header: inventarios.StockHeader{
				FileVersion:           inventarios.Version201,
				TaxRegistrationNumber: "599999993",
				FiscalYear:            2026,
				EndDate:               "2026-12-31",
				NoStock:               true,
			},
		})
	}
}
