package inventarios_test

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/opengovpt/inventarios"
)

func ExampleWriteXML() {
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
				ProductDescription:   "Caderno A5",
				ProductNumberCode:    "5601234567890",
				ClosingStockQuantity: "12",
				UnitOfMeasure:        "UN",
				ClosingStockValue:    "42.00",
			},
		},
	}

	var buf bytes.Buffer
	if err := inventarios.WriteXML(&buf, sf); err != nil {
		panic(err)
	}
	parsed, err := inventarios.ReadXML(&buf)
	if err != nil {
		panic(err)
	}
	sum := inventarios.Summarize(parsed)
	fmt.Printf("valid=%v version=%s items=%d total=%s\n", sum.Valid, sum.FileVersion, sum.ItemCount, sum.TotalValue)
	// Output:
	// valid=true version=2_01 items=1 total=42.00
}

func ExampleReadCSV() {
	csvInput := strings.Join([]string{
		"ProductCategory;ProductCode;ProductDescription;ProductNumberCode;ClosingStockQuantity;UnitOfMeasure;ClosingStockValue",
		"M;PACK-01;Booster Pack;PACK-01;25;UN;112,50",
		"B;OLIV-01;Oliveiras em viveiro;OLIV-01;10;UN;350,00",
	}, "\r\n")

	sf, err := inventarios.ReadCSV(strings.NewReader(csvInput), inventarios.StockHeader{
		TaxRegistrationNumber: "599999993",
		FiscalYear:            2026,
		EndDate:               "2026-12-31",
	})
	if err != nil {
		panic(err)
	}
	sum := inventarios.Summarize(sf)
	fmt.Printf("version=%s items=%d total=%s\n", sum.FileVersion, sum.ItemCount, sum.TotalValue)
	// Output:
	// version=2_01 items=2 total=462.50
}
