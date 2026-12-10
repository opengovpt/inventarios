package inventarios_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/opengovpt/inventarios"
)

func sampleValued() *inventarios.StockFile {
	return &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version201,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2026,
			EndDate:               "2026-12-31",
		},
		Stocks: []inventarios.Stock{
			{
				ProductCategory:      inventarios.CategoryMercadorias,
				ProductCode:          "P001",
				ProductDescription:   "Azeite Virgem Extra & Companhia",
				ProductNumberCode:    "5601234567890",
				ClosingStockQuantity: "10.5",
				UnitOfMeasure:        "L",
				ClosingStockValue:    "94.50",
			},
			{
				ProductCategory:      inventarios.CategoryAtivosBiologicos,
				ProductCode:          "B001",
				ProductDescription:   "Videiras jovens",
				ProductNumberCode:    "B001",
				ClosingStockQuantity: "20",
				UnitOfMeasure:        "UN",
				ClosingStockValue:    "400.00",
			},
		},
	}
}

func TestValidateNIF(t *testing.T) {
	for _, valid := range []string{"599999993", "501442600", "123456789", "999999990"} {
		if !inventarios.ValidateNIF(valid) {
			t.Errorf("ValidateNIF(%q) = false, want true", valid)
		}
	}
	for _, bad := range []string{"", "12345678", "1234567890", "000000000", "599999994", "401234567", "abcdefghi"} {
		if inventarios.ValidateNIF(bad) {
			t.Errorf("ValidateNIF(%q) = true, want false", bad)
		}
	}
}

func TestXMLAndCSVRoundTripAndCharsets(t *testing.T) {
	sf := sampleValued()
	var xmlBuf bytes.Buffer
	if err := inventarios.WriteXML(&xmlBuf, sf); err != nil {
		t.Fatalf("WriteXML: %v", err)
	}
	got, err := inventarios.ReadXML(bytes.NewReader(xmlBuf.Bytes()))
	if err != nil {
		t.Fatalf("ReadXML: %v", err)
	}
	if len(got.Stocks) != 2 || got.Stocks[0].ProductDescription != "Azeite Virgem Extra & Companhia" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}

	// UTF-8 BOM accepted cleanly.
	bomXML := append([]byte{0xEF, 0xBB, 0xBF}, xmlBuf.Bytes()...)
	if _, err := inventarios.ReadXML(bytes.NewReader(bomXML)); err != nil {
		t.Fatalf("ReadXML with UTF-8 BOM: %v", err)
	}

	// Windows-1252 XML with Portuguese accents + € symbol preserved faithfully.
	win1252 := []byte("<?xml version=\"1.0\" encoding=\"Windows-1252\"?>\n" +
		"<StockFile xmlns=\"urn:StockFile:PT_2_01\">\n" +
		"<StockHeader><FileVersion>2_01</FileVersion><TaxRegistrationNumber>599999993</TaxRegistrationNumber>" +
		"<FiscalYear>2026</FiscalYear><EndDate>2026-12-31</EndDate><NoStock>false</NoStock></StockHeader>\n" +
		"<Stock><ProductCategory>M</ProductCategory><ProductCode>C1</ProductCode>" +
		"<ProductDescription>Ca\xe7arola 10\x80</ProductDescription><ProductNumberCode>C1</ProductNumberCode>" +
		"<ClosingStockQuantity>2</ClosingStockQuantity><UnitOfMeasure>UN</UnitOfMeasure>" +
		"<ClosingStockValue>20.00</ClosingStockValue></Stock>\n</StockFile>\n")
	wgot, err := inventarios.ReadXML(bytes.NewReader(win1252))
	if err != nil {
		t.Fatalf("ReadXML Windows-1252: %v", err)
	}
	if wgot.Stocks[0].ProductDescription != "Caçarola 10€" {
		t.Fatalf("Windows-1252 description = %q, want %q", wgot.Stocks[0].ProductDescription, "Caçarola 10€")
	}

	// CSV round-trip (semicolon fields, comma decimals).
	var csvBuf bytes.Buffer
	if err := inventarios.WriteCSV(&csvBuf, sf); err != nil {
		t.Fatalf("WriteCSV: %v", err)
	}
	if !strings.Contains(csvBuf.String(), "10,5;L;94,50") {
		t.Fatalf("expected comma decimals in CSV, got:\n%s", csvBuf.String())
	}
	csvParsed, err := inventarios.ReadCSV(&csvBuf, inventarios.StockHeader{
		TaxRegistrationNumber: "599999993",
		FiscalYear:            2026,
		EndDate:               "2026-12-31",
	})
	if err != nil {
		t.Fatalf("ReadCSV: %v", err)
	}
	sum := inventarios.Summarize(csvParsed)
	if !sum.Valid || sum.TotalValue != "494.50" || sum.ItemCount != 2 || len(sum.ByCategory) != 2 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}

func TestValidationAndSecurityDefenses(t *testing.T) {
	// 1. Version 1_02 rejects category B, accepts missing ClosingStockValue, rejects 3 decimal places on optional value.
	sf102 := &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version102,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2025,
			EndDate:               "2025-12-31",
		},
		Stocks: []inventarios.Stock{{
			ProductCategory:      inventarios.CategoryAtivosBiologicos,
			ProductCode:          "B1",
			ProductDescription:   "Bio",
			ProductNumberCode:    "B1",
			ClosingStockQuantity: "1",
			UnitOfMeasure:        "UN",
			ClosingStockValue:    "10.123",
		}},
	}
	probs := inventarios.Check(sf102)
	if len(probs) != 2 {
		t.Fatalf("expected 2 problems on 1_02 (category B + 3 decimals), got %v", probs)
	}

	// 2. Version 2_01 requires ClosingStockValue and rejects duplicate ProductCode & negative quantities.
	sf201 := sampleValued()
	sf201.Stocks[0].ClosingStockValue = ""
	sf201.Stocks[1].ProductCode = sf201.Stocks[0].ProductCode
	sf201.Stocks[1].ClosingStockQuantity = "-1"
	probs = inventarios.Check(sf201)
	if len(probs) != 3 {
		t.Fatalf("expected 3 problems on 2_01, got %v", probs)
	}

	// 3. NoStock consistency.
	noStock := &inventarios.StockFile{
		Header: inventarios.StockHeader{
			FileVersion:           inventarios.Version201,
			TaxRegistrationNumber: "599999993",
			FiscalYear:            2026,
			EndDate:               "2026-12-31",
			NoStock:               true,
		},
	}
	if p := inventarios.Check(noStock); len(p) != 0 {
		t.Fatalf("valid NoStock=true failed: %v", p)
	}
	var out bytes.Buffer
	if err := inventarios.WriteCSV(&out, noStock); err == nil {
		t.Fatal("WriteCSV should refuse NoStock=true")
	}

	// 4. XXE / DOCTYPE rejected, invalid UTF-8 rejected, ErrTooLarge enforced.
	xxe := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><StockFile xmlns="urn:StockFile:PT_2_01"/>`
	if _, err := inventarios.ReadXML(strings.NewReader(xxe)); !errors.Is(err, inventarios.ErrMalformedXML) {
		t.Fatalf("expected ErrMalformedXML for DOCTYPE/XXE, got %v", err)
	}
	if _, err := inventarios.ReadXML(bytes.NewReader([]byte{0xFF, 0xFE})); !errors.Is(err, inventarios.ErrMalformedXML) {
		t.Fatalf("expected ErrMalformedXML for invalid UTF-8, got %v", err)
	}
	if _, err := inventarios.ReadXMLMax(strings.NewReader("<StockFile/>"), 5); !errors.Is(err, inventarios.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}

	// 5. CSV dot decimal rejected with clear Portaria error; semicolon in field refused by WriteCSV.
	badCSV := "ProductCategory;ProductCode;ProductDescription;ProductNumberCode;ClosingStockQuantity;UnitOfMeasure;ClosingStockValue\nM;P1;Item;P1;1.5;UN;10,00\n"
	if _, err := inventarios.ReadCSV(strings.NewReader(badCSV), inventarios.StockHeader{}); !errors.Is(err, inventarios.ErrMalformedCSV) {
		t.Fatalf("expected ErrMalformedCSV for dot decimal in CSV, got %v", err)
	}
	sfSemi := sampleValued()
	sfSemi.Stocks[0].ProductDescription = "Bad;Desc"
	if err := inventarios.WriteCSV(&out, sfSemi); err == nil {
		t.Fatal("WriteCSV should refuse semicolon inside ProductDescription")
	}
}
